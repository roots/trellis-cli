// Package manifest implements the core/v1 Manifest Intermediate
// Representation (docs/spec/01-core.md).
//
// A Manifest is the complete, offline-compiled desired state of one host.
// It contains five core OS primitives (package, file, download, unit, exec)
// and an extension resource envelope (<namespace>/<type>) handled by
// compiled-in Providers.
package manifest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// SpecVersion is the core/v1 specification identifier.
const SpecVersion = "core/v1"

// Kind identifies a resource type: one of the five core primitives or a
// namespaced extension kind (<namespace>/<type>).
type Kind string

const (
	KindPackage  Kind = "package"
	KindFile     Kind = "file"
	KindDownload Kind = "download"
	KindUnit     Kind = "unit"
	KindExec     Kind = "exec"
)

var (
	extKindRe = regexp.MustCompile(`^[a-z][a-z0-9_-]*/[a-z][a-z0-9_-]*$`)
	modeRe    = regexp.MustCompile(`^[0-7]{4}$`)
)

// IsCore reports whether k is one of the five core OS primitives.
func (k Kind) IsCore() bool {
	switch k {
	case KindPackage, KindFile, KindDownload, KindUnit, KindExec:
		return true
	}
	return false
}

// IsExtension reports whether k is a valid <namespace>/<type> extension kind.
func (k Kind) IsExtension() bool { return extKindRe.MatchString(string(k)) }

// Namespace returns the provider namespace for an extension kind, or "" for
// core kinds.
func (k Kind) Namespace() string {
	ns, _, ok := strings.Cut(string(k), "/")
	if !ok {
		return ""
	}
	return ns
}

// Phase orders resources during apply. Within a phase resources are sorted
// by ID in UTF-8 byte order.
type Phase string

const (
	PhaseRepos    Phase = "repos"
	PhasePackages Phase = "packages"
	PhaseIdentity Phase = "identity"
	PhaseFiles    Phase = "files"
	PhaseServices Phase = "services"
	PhasePost     Phase = "post"
)

var phaseOrder = []Phase{
	PhaseRepos,
	PhasePackages,
	PhaseIdentity,
	PhaseFiles,
	PhaseServices,
	PhasePost,
}

// Phases returns all six phases in apply order.
func Phases() []Phase { return slices.Clone(phaseOrder) }

// Index returns the 0-based apply order index of p, or -1 if invalid.
func (p Phase) Index() int { return slices.Index(phaseOrder, p) }

// Valid reports whether p is a valid core/v1 phase.
func (p Phase) Valid() bool { return p.Index() >= 0 }

// Mode is a 4-digit octal permission string (for example "0644").
type Mode string

// ModeFromFS formats a Go file permission into a 4-digit octal string.
func ModeFromFS(m fs.FileMode) Mode { return Mode(fmt.Sprintf("%04o", m.Perm())) }

// Valid reports whether m matches ^[0-7]{4}$.
func (m Mode) Valid() bool { return modeRe.MatchString(string(m)) }

// FS parses m into an fs.FileMode.
func (m Mode) FS() fs.FileMode {
	v, err := strconv.ParseUint(string(m), 8, 32)
	if err != nil {
		return 0
	}
	return fs.FileMode(v)
}

// ID uniquely identifies a resource within a manifest (<kind>:<name>).
type ID struct {
	Kind Kind
	Name string
}

func (id ID) String() string { return string(id.Kind) + ":" + id.Name }

// ParseID parses "<kind>:<name>".
func ParseID(s string) (ID, error) {
	kind, name, ok := strings.Cut(s, ":")
	if !ok || kind == "" || name == "" {
		return ID{}, fmt.Errorf("invalid resource id %q", s)
	}
	return ID{Kind: Kind(kind), Name: name}, nil
}

// UnitAction is what a unit notification does.
type UnitAction string

const (
	Reload  UnitAction = "reload"
	Restart UnitAction = "restart"
)

// Notify describes a side effect triggered when a resource changes.
// Exactly one of Command or Unit is set.
type Notify struct {
	Command []string   `json:"command,omitempty"`
	Unit    string     `json:"unit,omitempty"`
	Action  UnitAction `json:"action,omitempty"`
	Check   []string   `json:"check,omitempty"`
}

// Key identifies a notification for deduplication.
func (n Notify) Key() string {
	if n.Unit != "" {
		return "unit:" + n.Unit
	}
	return "cmd:" + strings.Join(n.Command, "\x00")
}

// Resource is a core/v1 resource envelope. On the wire, the kind-specific
// fields are serialized under "spec".
type Resource struct {
	Kind      Kind
	Name      string
	Phase     Phase
	Group     string
	Sensitive []string
	Notify    []Notify

	// Exactly one of the following is populated, matching Kind.
	Package  *Package
	File     *File
	Download *Download
	Unit     *Unit
	Exec     *Exec
	Ext      json.RawMessage
}

// ID returns the resource's unique identifier.
func (r *Resource) ID() ID { return ID{Kind: r.Kind, Name: r.Name} }

// IsSensitive reports whether r carries redacted secret material.
func (r *Resource) IsSensitive() bool {
	if len(r.Sensitive) > 0 {
		return true
	}
	switch r.Kind {
	case KindFile:
		return r.File != nil && r.File.Sensitive
	case KindExec:
		return r.Exec != nil && len(r.Exec.Env) > 0
	}
	return false
}

// DecodeSpec unmarshals an extension resource's spec JSON into dst.
func (r *Resource) DecodeSpec(dst any) error {
	if !r.Kind.IsExtension() {
		return fmt.Errorf("%s is not an extension resource", r.ID())
	}
	return json.Unmarshal(r.Ext, dst)
}

type resourceWire struct {
	Kind      Kind            `json:"kind"`
	Name      string          `json:"name"`
	Phase     Phase           `json:"phase"`
	Group     string          `json:"group,omitempty"`
	Spec      json.RawMessage `json:"spec"`
	Sensitive []string        `json:"sensitive,omitempty"`
	Notify    []Notify        `json:"notify,omitempty"`
}

// MarshalJSON encodes r in the core/v1 resource envelope format.
func (r Resource) MarshalJSON() ([]byte, error) {
	var spec json.RawMessage
	var err error
	switch r.Kind {
	case KindPackage:
		spec, err = json.Marshal(r.Package)
	case KindFile:
		spec, err = json.Marshal(r.File)
	case KindDownload:
		spec, err = json.Marshal(r.Download)
	case KindUnit:
		spec, err = json.Marshal(r.Unit)
	case KindExec:
		spec, err = json.Marshal(r.Exec)
	default:
		if len(r.Ext) == 0 {
			spec = json.RawMessage("{}")
		} else {
			spec = r.Ext
		}
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(resourceWire{
		Kind:      r.Kind,
		Name:      r.Name,
		Phase:     r.Phase,
		Group:     r.Group,
		Spec:      spec,
		Sensitive: r.Sensitive,
		Notify:    r.Notify,
	})
}

// UnmarshalJSON decodes a core/v1 resource envelope into r.
func (r *Resource) UnmarshalJSON(data []byte) error {
	var w resourceWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*r = Resource{
		Kind:      w.Kind,
		Name:      w.Name,
		Phase:     w.Phase,
		Group:     w.Group,
		Sensitive: w.Sensitive,
		Notify:    w.Notify,
	}
	if len(w.Spec) == 0 || string(w.Spec) == "null" {
		return fmt.Errorf("%s: missing spec", r.ID())
	}
	switch w.Kind {
	case KindPackage:
		var s Package
		if err := json.Unmarshal(w.Spec, &s); err != nil {
			return fmt.Errorf("%s: %w", r.ID(), err)
		}
		r.Package = &s
	case KindFile:
		var s File
		if err := json.Unmarshal(w.Spec, &s); err != nil {
			return fmt.Errorf("%s: %w", r.ID(), err)
		}
		r.File = &s
	case KindDownload:
		var s Download
		if err := json.Unmarshal(w.Spec, &s); err != nil {
			return fmt.Errorf("%s: %w", r.ID(), err)
		}
		r.Download = &s
	case KindUnit:
		var s Unit
		if err := json.Unmarshal(w.Spec, &s); err != nil {
			return fmt.Errorf("%s: %w", r.ID(), err)
		}
		r.Unit = &s
	case KindExec:
		var s Exec
		if err := json.Unmarshal(w.Spec, &s); err != nil {
			return fmt.Errorf("%s: %w", r.ID(), err)
		}
		r.Exec = &s
	default:
		r.Ext = slices.Clone(w.Spec)
	}
	return nil
}

// Package is an apt package.
type Package struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// File is a whole regular file owned by one resource.
type File struct {
	Path          string   `json:"path"`
	Content       string   `json:"content,omitempty"`
	ContentBase64 string   `json:"content_base64,omitempty"`
	Mode          Mode     `json:"mode,omitempty"`
	Owner         string   `json:"owner,omitempty"`
	Group         string   `json:"group,omitempty"`
	Absent        bool     `json:"absent,omitempty"`
	Sensitive     bool     `json:"sensitive,omitempty"`
	Validate      []string `json:"validate,omitempty"`
	DefinesUnit   string   `json:"defines_unit,omitempty"`
}

// Bytes returns the decoded desired bytes of f.
func (f *File) Bytes() ([]byte, error) {
	if f.ContentBase64 != "" {
		return base64.StdEncoding.DecodeString(f.ContentBase64)
	}
	return []byte(f.Content), nil
}

// SHA256 returns the lowercase hex SHA-256 of f's desired bytes.
func (f *File) SHA256() (string, error) {
	b, err := f.Bytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Download fetches a remote file on the host.
type Download struct {
	Path   string            `json:"path"`
	Mode   Mode              `json:"mode"`
	URL    string            `json:"url,omitempty"`
	SHA256 string            `json:"sha256,omitempty"`
	Member string            `json:"member,omitempty"`
	Arch   map[string]Source `json:"arch,omitempty"`
}

// Source is a per-architecture download URL and SHA-256 pin.
type Source struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256,omitempty"`
}

// Unit is the desired state of a systemd unit.
type Unit struct {
	Unit    string `json:"unit"`
	Enabled *bool  `json:"enabled,omitempty"`
	Active  bool   `json:"active"`
}

// Exec runs Command when its command, inputs, or redacted env change.
type Exec struct {
	Command []string          `json:"command"`
	Inputs  string            `json:"inputs"`
	Env     map[string]string `json:"env,omitempty"`
}

// Requires lists extension capabilities required to plan or apply a manifest.
type Requires struct {
	Providers []string `json:"providers,omitempty"`
}

// Manifest is the desired state of a single host (core/v1).
type Manifest struct {
	Spec      string     `json:"spec"`
	Node      string     `json:"node"`
	OS        string     `json:"os,omitempty"`
	Requires  *Requires  `json:"requires,omitempty"`
	Resources []Resource `json:"resources"`
	Warnings  []string   `json:"warnings,omitempty"`

	index map[ID]int
}

// New returns an empty core/v1 manifest for node.
func New(node string) *Manifest {
	return &Manifest{
		Spec:      SpecVersion,
		Node:      node,
		Resources: []Resource{},
		index:     map[ID]int{},
	}
}

// Add appends resources after validating them and checking ID uniqueness.
func (m *Manifest) Add(rs ...Resource) error {
	if m.index == nil {
		m.reindex()
	}
	for _, r := range rs {
		if err := r.Validate(); err != nil {
			return err
		}
		id := r.ID()
		if _, ok := m.index[id]; ok {
			return fmt.Errorf("ownership conflict: %s is declared more than once", id)
		}
		m.index[id] = len(m.Resources)
		m.Resources = append(m.Resources, r)
	}
	return nil
}

// Get returns the resource with id, or nil.
func (m *Manifest) Get(id ID) *Resource {
	if m.index == nil {
		m.reindex()
	}
	i, ok := m.index[id]
	if !ok {
		return nil
	}
	return &m.Resources[i]
}

// RequiredProviders returns the sorted, deduplicated provider namespaces
// required by m (combining m.Requires.Providers and all extension resources).
func (m *Manifest) RequiredProviders() []string {
	var out []string
	if m.Requires != nil {
		out = append(out, m.Requires.Providers...)
	}
	for i := range m.Resources {
		if ns := m.Resources[i].Kind.Namespace(); ns != "" {
			out = append(out, ns)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (m *Manifest) reindex() {
	m.index = make(map[ID]int, len(m.Resources))
	for i := range m.Resources {
		m.index[m.Resources[i].ID()] = i
	}
}

// Finalize puts m into canonical core/v1 order: resources sorted by
// (phase_index, id), warnings and required providers sorted and deduplicated.
func (m *Manifest) Finalize() {
	if m.Spec == "" {
		m.Spec = SpecVersion
	}
	if m.Resources == nil {
		m.Resources = []Resource{}
	}
	slices.SortFunc(m.Resources, func(a, b Resource) int {
		if ai, bi := a.Phase.Index(), b.Phase.Index(); ai != bi {
			return ai - bi
		}
		return strings.Compare(a.ID().String(), b.ID().String())
	})
	slices.Sort(m.Warnings)
	m.Warnings = slices.Compact(m.Warnings)
	if provs := m.RequiredProviders(); len(provs) > 0 {
		m.Requires = &Requires{Providers: provs}
	} else {
		m.Requires = nil
	}
	m.reindex()
}

// ForArch resolves every Download with Arch sources for canonical arch
// ("amd64" or "arm64").
func (m *Manifest) ForArch(arch string) error {
	for i := range m.Resources {
		d := m.Resources[i].Download
		if d == nil || len(d.Arch) == 0 {
			continue
		}
		src, ok := d.Arch[arch]
		if !ok {
			return fmt.Errorf("%s has no download for %s hosts", d.Path, arch)
		}
		d.URL, d.SHA256, d.Arch = src.URL, src.SHA256, nil
	}
	return nil
}

// Validate checks m against all core/v1 structural and ownership invariants.
// extraPaths, if non-nil, returns owned filesystem paths for extension
// resources so cross-kind path collisions are caught too.
func (m *Manifest) Validate(extraPaths ...func(*Resource) []string) error {
	if m.Spec != SpecVersion {
		return fmt.Errorf("unsupported manifest spec %q (want %q)", m.Spec, SpecVersion)
	}
	if m.Node == "" {
		return fmt.Errorf("manifest node must not be empty")
	}
	seenID := make(map[ID]bool, len(m.Resources))
	seenPath := make(map[string]ID, len(m.Resources))
	claim := func(p string, id ID) error {
		if other, ok := seenPath[p]; ok {
			return fmt.Errorf("path ownership conflict: %s is owned by both %s and %s", p, other, id)
		}
		seenPath[p] = id
		return nil
	}
	for i := range m.Resources {
		r := &m.Resources[i]
		if err := r.Validate(); err != nil {
			return err
		}
		id := r.ID()
		if seenID[id] {
			return fmt.Errorf("ownership conflict: %s is declared more than once", id)
		}
		seenID[id] = true
		switch r.Kind {
		case KindFile:
			if !r.File.Absent {
				if err := claim(r.File.Path, id); err != nil {
					return err
				}
			}
		case KindDownload:
			if err := claim(r.Download.Path, id); err != nil {
				return err
			}
		default:
			for _, fn := range extraPaths {
				if fn == nil {
					continue
				}
				for _, p := range fn(r) {
					if err := claim(p, id); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// Validate checks a single resource against core/v1 rules.
func (r *Resource) Validate() error {
	if r.Name == "" {
		return fmt.Errorf("%s: resource name must not be empty", r.Kind)
	}
	if !r.Phase.Valid() {
		return fmt.Errorf("%s: invalid phase %q", r.ID(), r.Phase)
	}
	set := 0
	for _, ok := range []bool{
		r.Package != nil, r.File != nil, r.Download != nil,
		r.Unit != nil, r.Exec != nil, len(r.Ext) > 0,
	} {
		if ok {
			set++
		}
	}
	if set != 1 {
		return fmt.Errorf("%s: resource must set exactly one spec, has %d", r.ID(), set)
	}
	switch {
	case r.Kind == KindPackage:
		if r.Package == nil || r.Package.Name == "" || r.Package.Name != r.Name {
			return fmt.Errorf("%s: package spec.name must match resource name", r.ID())
		}
	case r.Kind == KindFile:
		f := r.File
		if f == nil || f.Path == "" || f.Path != r.Name || !path.IsAbs(f.Path) || path.Clean(f.Path) != f.Path {
			return fmt.Errorf("%s: file spec.path must be a clean absolute path matching resource name", r.ID())
		}
		if f.Content != "" && f.ContentBase64 != "" {
			return fmt.Errorf("%s: file cannot set both content and content_base64", r.ID())
		}
		if f.ContentBase64 != "" && !IsRedacted(f.ContentBase64) {
			if _, err := base64.StdEncoding.DecodeString(f.ContentBase64); err != nil {
				return fmt.Errorf("%s: invalid content_base64: %w", r.ID(), err)
			}
		}
		if !f.Absent {
			if !f.Mode.Valid() {
				return fmt.Errorf("%s: invalid octal mode %q", r.ID(), f.Mode)
			}
			if f.Owner == "" || f.Group == "" {
				return fmt.Errorf("%s: file owner and group are required", r.ID())
			}
		}
	case r.Kind == KindDownload:
		d := r.Download
		if d == nil || d.Path == "" || d.Path != r.Name || !path.IsAbs(d.Path) || path.Clean(d.Path) != d.Path {
			return fmt.Errorf("%s: download spec.path must be a clean absolute path matching resource name", r.ID())
		}
		if !d.Mode.Valid() {
			return fmt.Errorf("%s: invalid octal mode %q", r.ID(), d.Mode)
		}
		hasURL := d.URL != ""
		hasArch := len(d.Arch) > 0
		if hasURL == hasArch {
			return fmt.Errorf("%s: download must set exactly one of url or arch", r.ID())
		}
		for arch, src := range d.Arch {
			if arch != "amd64" && arch != "arm64" {
				return fmt.Errorf("%s: unsupported arch %q (want amd64 or arm64)", r.ID(), arch)
			}
			if src.URL == "" {
				return fmt.Errorf("%s: arch %s missing url", r.ID(), arch)
			}
		}
	case r.Kind == KindUnit:
		if r.Unit == nil || r.Unit.Unit == "" || r.Unit.Unit != r.Name {
			return fmt.Errorf("%s: unit spec.unit must match resource name", r.ID())
		}
	case r.Kind == KindExec:
		if r.Exec == nil || len(r.Exec.Command) == 0 {
			return fmt.Errorf("%s: exec spec.command must not be empty", r.ID())
		}
	case r.Kind.IsExtension():
		if len(r.Ext) == 0 {
			return fmt.Errorf("%s: extension resource missing spec", r.ID())
		}
		var obj map[string]any
		if err := json.Unmarshal(r.Ext, &obj); err != nil || obj == nil {
			return fmt.Errorf("%s: extension spec must be a JSON object", r.ID())
		}
	default:
		return fmt.Errorf("%s: invalid resource kind %q", r.ID(), r.Kind)
	}
	for _, ptr := range r.Sensitive {
		if !strings.HasPrefix(ptr, "/") {
			return fmt.Errorf("%s: sensitive pointer %q must start with '/'", r.ID(), ptr)
		}
	}
	for _, n := range r.Notify {
		if (n.Unit == "") == (len(n.Command) == 0) {
			return fmt.Errorf("%s: notify must set exactly one of unit or command", r.ID())
		}
		if n.Unit != "" && n.Action != Reload && n.Action != Restart {
			return fmt.Errorf("%s: notify %s has invalid action %q", r.ID(), n.Unit, n.Action)
		}
	}
	return nil
}

// Marshal encodes m as JSON.
func (m *Manifest) Marshal() ([]byte, error) { return json.Marshal(m) }

// Unmarshal decodes and validates a core/v1 manifest.
func Unmarshal(b []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	m.reindex()
	return &m, nil
}
