// Package state defines core/v1 host state paths, observed snapshots, and
// generation records (docs/spec/01-core.md Section 10).
package state

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/roots/trellis-cli/v2/internal/core/manifest"
)

// RebootRequiredPath is the Debian/Ubuntu marker for pending kernel reboots.
const RebootRequiredPath = "/var/run/reboot-required"

var namespaceRe = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// Paths holds all host filesystem paths for a core/v1 namespace <ns>.
type Paths struct {
	Namespace           string
	Dir                 string // /var/lib/<ns>
	CurrentPath         string // /var/lib/<ns>/current.json
	GenerationsDir      string // /var/lib/<ns>/generations
	LocksDir            string // /var/lib/<ns>/locks
	ApplyLockPath       string // /var/lib/<ns>/locks/apply.lock
	UpgradableCachePath string // /var/lib/<ns>/upgradable.json
	RunDir              string // /run/<ns>
	PolicyLogPath       string // /run/<ns>/policy-rc.d.log
	AgentDir            string // /usr/local/lib/<ns>
}

// NewPaths validates ns and returns its core/v1 host paths.
func NewPaths(ns string) (Paths, error) {
	if !namespaceRe.MatchString(ns) {
		return Paths{}, fmt.Errorf("invalid namespace %q (must match ^[a-z][a-z0-9_-]*$)", ns)
	}
	dir := "/var/lib/" + ns
	runDir := "/run/" + ns
	return Paths{
		Namespace:           ns,
		Dir:                 dir,
		CurrentPath:         dir + "/current.json",
		GenerationsDir:      dir + "/generations",
		LocksDir:            dir + "/locks",
		ApplyLockPath:       dir + "/locks/apply.lock",
		UpgradableCachePath: dir + "/upgradable.json",
		RunDir:              runDir,
		PolicyLogPath:       runDir + "/policy-rc.d.log",
		AgentDir:            "/usr/local/lib/" + ns,
	}, nil
}

// MustPaths is NewPaths that panics on an invalid namespace.
func MustPaths(ns string) Paths {
	p, err := NewPaths(ns)
	if err != nil {
		panic(err)
	}
	return p
}

// GenerationPath returns the archive path for generation n.
func (p Paths) GenerationPath(n int) string {
	return fmt.Sprintf("%s/%06d.json", p.GenerationsDir, n)
}

// SecondaryLockPath returns /var/lib/<ns>/locks/<name>.lock.
func (p Paths) SecondaryLockPath(name string) string {
	return p.LocksDir + "/" + name + ".lock"
}

// FileInfo is the observed state of a filesystem path.
type FileInfo struct {
	Exists bool          `json:"exists"`
	IsDir  bool          `json:"is_dir,omitempty"`
	Mode   manifest.Mode `json:"mode,omitempty"`
	Owner  string        `json:"owner,omitempty"`
	Group  string        `json:"group,omitempty"`
	SHA256 string        `json:"sha256,omitempty"`
	// Content is optionally populated for small non-sensitive UTF-8 text
	// files so the planner can attach unified diffs. Never serialized.
	Content []byte `json:"-"`
}

// Unit is the observed state of a systemd unit.
type Unit struct {
	LoadState     string `json:"load_state"`
	ActiveState   string `json:"active_state"`
	UnitFileState string `json:"unit_file_state"`
}

func (u Unit) Active() bool { return u.ActiveState == "active" || u.ActiveState == "reloading" }
func (u Unit) Enabled() bool {
	return u.UnitFileState == "enabled" || u.UnitFileState == "enabled-runtime"
}

// Observed is a read-only snapshot of live host state for pure planning.
type Observed struct {
	Files          map[string]FileInfo            `json:"files"`
	Packages       map[string]string              `json:"packages"`
	Units          map[string]Unit                `json:"units"`
	Providers      map[string]map[manifest.ID]any `json:"providers,omitempty"`
	Previous       *Generation                    `json:"previous,omitempty"`
	RebootRequired bool                           `json:"reboot_required,omitempty"`
	Upgradable     []string                       `json:"upgradable,omitempty"`
}

// NewObserved returns an initialized empty snapshot.
func NewObserved() *Observed {
	return &Observed{
		Files:     map[string]FileInfo{},
		Packages:  map[string]string{},
		Units:     map[string]Unit{},
		Providers: map[string]map[manifest.ID]any{},
	}
}

// Generation records one apply run on disk (redacted).
type Generation struct {
	Number   int                 `json:"number"`
	Time     time.Time           `json:"time"`
	Failed   bool                `json:"failed,omitempty"`
	Manifest *manifest.Manifest  `json:"manifest"`
	Pending  []manifest.Resource `json:"pending,omitempty"`
}

// Applied returns the trusted record of id, or nil.
func (g *Generation) Applied(id manifest.ID) *manifest.Resource {
	if g == nil || g.Manifest == nil {
		return nil
	}
	return g.Manifest.Get(id)
}

// Owned returns every resource previously created (applied or pending), keyed
// by ID.
func (g *Generation) Owned() map[manifest.ID]manifest.Resource {
	out := map[manifest.ID]manifest.Resource{}
	if g == nil {
		return out
	}
	for _, r := range g.Pending {
		out[r.ID()] = r
	}
	if g.Manifest != nil {
		for _, r := range g.Manifest.Resources {
			out[r.ID()] = r
		}
	}
	return out
}

func (g *Generation) Marshal() ([]byte, error) { return json.Marshal(g) }

// UnmarshalGeneration decodes a persisted generation JSON record.
func UnmarshalGeneration(b []byte) (*Generation, error) {
	var g Generation
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, fmt.Errorf("decode generation: %w", err)
	}
	if g.Manifest == nil {
		g.Manifest = manifest.New("")
	}
	return &g, nil
}
