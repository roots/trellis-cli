// Package overlay implements the Layer 1a Filesystem Overlay and Path-Derived
// Rules specification (docs/spec/02-overlay.md, overlay/v1).
package overlay

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/roots/trellis-cli/v2/internal/core/manifest"
)

// Standard notifications shared by overlay/v1 and Host Builder modules.
var (
	AptUpdate       = manifest.RunCommand("apt-get", "update")
	DaemonReload    = manifest.RunCommand("systemctl", "daemon-reload")
	SysctlApply     = manifest.RunCommand("sysctl", "--system")
	SSHReload       = manifest.ReloadUnit("ssh.service", "sshd", "-t")
	JournaldRestart = manifest.RestartUnit("systemd-journald.service")
	Enabled         = manifest.Ptr(true)
)

var (
	installSectionRe    = regexp.MustCompile(`(?m)^\s*\[Install\]\s*$`)
	envFileRe           = regexp.MustCompile(`(?m)^\s*EnvironmentFile=-?(/\S+)\s*$`)
	unitSuffixes        = []string{".service", ".timer", ".socket", ".path", ".target", ".mount", ".slice"}
	restartableSuffixes = []string{".service", ".timer", ".socket", ".path"}
)

// File is a resolved overlay entry (overlay/v1 Section 2.2).
type File struct {
	Dest       string // clean absolute host path
	Source     string // display/diagnostic source path
	Data       []byte
	Executable bool
	Sensitive  bool
}

// RuleResult describes the manifest behavior implied by a file's path and
// contents (overlay/v1 Section 4).
type RuleResult struct {
	Matched     bool
	Phase       manifest.Phase
	Mode        manifest.Mode
	Group       string
	Notify      []manifest.Notify
	Validate    []string
	DefinesUnit string
	EmitUnit    *manifest.Resource
	Packages    []string
	Skip        bool
}

// PathRule evaluates (dest, data). Returning Matched=false falls through to
// subsequent rules.
type PathRule func(dest string, data []byte) (RuleResult, error)

// Compiler compiles resolved overlay files into core/v1 manifest resources.
type Compiler struct {
	Namespace      string
	DeniedPrefixes []string
	ExtraRules     []PathRule
}

// NewCompiler returns an overlay/v1 Compiler for namespace ns.
func NewCompiler(ns string) *Compiler {
	denied := []string{
		"/proc/", "/sys/", "/dev/", "/run/", "/tmp/", "/boot/",
	}
	if ns != "" {
		denied = append(denied, "/var/lib/"+ns+"/", "/usr/local/lib/"+ns+"/")
	}
	return &Compiler{
		Namespace:      ns,
		DeniedPrefixes: denied,
	}
}

// DenyPrefix appends an additional denied prefix (for example "/srv/apps/").
func (c *Compiler) DenyPrefix(prefix string) {
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if !slices.Contains(c.DeniedPrefixes, prefix) {
		c.DeniedPrefixes = append(c.DeniedPrefixes, prefix)
	}
}

// AddPathRule appends a higher-layer path rule evaluated after the core OS
// table and before the default fallback rule.
func (c *Compiler) AddPathRule(r PathRule) {
	if r != nil {
		c.ExtraRules = append(c.ExtraRules, r)
	}
}

// Compile validates and adds files to m (and reports extra packages via
// addPkg). Call after built-in modules and higher-layer resources have been
// added so ownership conflicts are caught accurately.
func (c *Compiler) Compile(m *manifest.Manifest, files []File, addPkg func(...string), extraOwned func(*manifest.Resource) []string) []error {
	var errs []error
	sorted := slices.Clone(files)
	slices.SortFunc(sorted, func(a, b File) int { return strings.Compare(a.Dest, b.Dest) })

	started := map[string]string{} // emitted unit -> UTF-8 unit file text

	for _, f := range sorted {
		src := f.Source
		if src == "" {
			src = f.Dest
		}
		fail := func(err error) { errs = append(errs, fmt.Errorf("%s: %w", src, err)) }

		if !path.IsAbs(f.Dest) || path.Clean(f.Dest) != f.Dest {
			fail(fmt.Errorf("invalid host path %q", f.Dest))
			continue
		}
		if denied := c.deniedPrefix(f.Dest); denied != "" {
			fail(fmt.Errorf("%s cannot be managed via overlay files", denied))
			continue
		}
		if conflict := existingOwner(m, f.Dest, extraOwned); conflict != "" {
			fail(fmt.Errorf("%s is already managed by %s", f.Dest, conflict))
			continue
		}

		rule, err := c.matchRule(f.Dest, f.Data)
		if err != nil {
			fail(err)
			continue
		}
		if rule.Skip {
			continue
		}

		mode, group := resolveModeGroup(rule, f.Executable, f.Sensitive)
		phase := rule.Phase
		if phase == "" {
			phase = manifest.PhaseFiles
		}
		var res manifest.Resource
		if utf8.Valid(f.Data) {
			res = manifest.NewFile(f.Dest, string(f.Data), mode.FS(), "root", group, rule.Notify...).InPhase(phase)
		} else {
			res = manifest.NewBinaryFile(f.Dest, f.Data, mode.FS(), "root", group, rule.Notify...).InPhase(phase)
		}
		if f.Sensitive {
			res = res.AsSensitive()
		}
		if len(rule.Validate) > 0 {
			res = res.WithValidate(rule.Validate...)
		}
		if rule.DefinesUnit != "" {
			res = res.DefiningUnit(rule.DefinesUnit)
		}
		if addPkg != nil && len(rule.Packages) > 0 {
			addPkg(rule.Packages...)
		}
		if err := m.Add(res); err != nil {
			fail(err)
			continue
		}
		if rule.EmitUnit != nil && m.Get(rule.EmitUnit.ID()) == nil {
			if err := m.Add(*rule.EmitUnit); err != nil {
				fail(err)
				continue
			}
			started[rule.EmitUnit.Name] = string(f.Data)
		}
	}

	// Section 5.9: EnvironmentFile= dependency pass across emitted units and
	// all managed systemd unit files in m.
	for _, unit := range slices.Sorted(maps.Keys(started)) {
		wireEnvRefs(m, unit, started[unit])
	}
	WireEnvironmentFiles(m)
	return errs
}

// WireEnvironmentFiles scans every managed restartable systemd unit file in m
// (/etc/systemd/system/<unit>, excluding template units containing "@.") for
// EnvironmentFile= directives and attaches a restart notification for that
// unit onto any matching managed file resource in m.
func WireEnvironmentFiles(m *manifest.Manifest) {
	type unitFile struct {
		unit    string
		content string
	}
	var units []unitFile
	for i := range m.Resources {
		r := &m.Resources[i]
		if r.Kind != manifest.KindFile || r.File == nil || r.File.Absent || r.File.Content == "" {
			continue
		}
		dir, name := path.Split(r.File.Path)
		if dir != "/etc/systemd/system/" || strings.Contains(name, "@.") || !hasSuffix(name, restartableSuffixes) {
			continue
		}
		units = append(units, unitFile{unit: name, content: r.File.Content})
	}
	slices.SortFunc(units, func(a, b unitFile) int { return strings.Compare(a.unit, b.unit) })
	for _, u := range units {
		wireEnvRefs(m, u.unit, u.content)
	}
}

func wireEnvRefs(m *manifest.Manifest, unit, content string) {
	for _, match := range envFileRe.FindAllStringSubmatch(content, -1) {
		target := m.Get(manifest.ID{Kind: manifest.KindFile, Name: match[1]})
		if target == nil {
			continue
		}
		restart := manifest.RestartUnit(unit)
		if !slices.ContainsFunc(target.Notify, func(n manifest.Notify) bool { return n.Key() == restart.Key() }) {
			target.Notify = append(target.Notify, restart)
		}
	}
}

func (c *Compiler) deniedPrefix(dest string) string {
	for _, p := range c.DeniedPrefixes {
		if strings.HasPrefix(dest, p) {
			return p
		}
	}
	return ""
}

func (c *Compiler) matchRule(dest string, data []byte) (RuleResult, error) {
	if r, err := coreOSRule(dest, data); err != nil || r.Matched {
		return r, err
	}
	for _, fn := range c.ExtraRules {
		if r, err := fn(dest, data); err != nil || r.Matched {
			return r, err
		}
	}
	return RuleResult{Matched: true, Phase: manifest.PhaseFiles}, nil
}

// coreOSRule implements the normative Debian/Ubuntu and systemd path-rule
// table (docs/spec/02-overlay.md Section 5).
func coreOSRule(dest string, data []byte) (RuleResult, error) {
	dir, name := path.Split(dest)
	r := RuleResult{Phase: manifest.PhaseFiles}

	switch {
	case dir == "/etc/apt/keyrings/" || dir == "/usr/share/keyrings/" ||
		dir == "/etc/apt/trusted.gpg.d/" || dir == "/etc/apt/sources.list.d/" ||
		dir == "/etc/apt/preferences.d/" || dir == "/etc/apt/apt.conf.d/":
		r.Matched, r.Phase, r.Notify = true, manifest.PhaseRepos, []manifest.Notify{AptUpdate}

	case dir == "/etc/ssh/sshd_config.d/":
		r.Matched, r.Notify = true, []manifest.Notify{SSHReload}

	case dir == "/etc/sudoers.d/":
		r.Matched = true
		if strings.Contains(name, ".") || strings.HasSuffix(name, "~") {
			return r, errors.New("sudo ignores files in /etc/sudoers.d/ whose names contain '.' or end in '~'")
		}
		r.Mode = "0440"
		r.Validate = []string{"visudo", "-cf", "%s"}

	case dir == "/etc/sysctl.d/":
		r.Matched, r.Notify = true, []manifest.Notify{SysctlApply}

	case dir == "/etc/systemd/journald.conf.d/":
		r.Matched, r.Notify = true, []manifest.Notify{JournaldRestart}

	case dir == "/etc/systemd/timesyncd.conf.d/":
		r.Matched, r.Notify = true, []manifest.Notify{manifest.RestartUnit("systemd-timesyncd.service")}

	case dir == "/etc/systemd/resolved.conf.d/":
		r.Matched, r.Notify = true, []manifest.Notify{manifest.RestartUnit("systemd-resolved.service")}

	case strings.HasPrefix(dest, "/etc/systemd/system/") &&
		strings.HasSuffix(path.Dir(dest), ".d") &&
		path.Dir(path.Dir(dest)) == "/etc/systemd/system":
		r.Matched = true
		unit := strings.TrimSuffix(path.Base(path.Dir(dest)), ".d")
		r.Notify = []manifest.Notify{DaemonReload}
		if !strings.Contains(unit, "@.") {
			r.Notify = append(r.Notify, manifest.RestartUnit(unit))
		}

	case dir == "/etc/systemd/system/" && hasSuffix(name, unitSuffixes):
		r.Matched = true
		r.Notify = []manifest.Notify{DaemonReload}
		if !strings.Contains(name, "@.") {
			if hasSuffix(name, restartableSuffixes) {
				r.DefinesUnit = name
				r.Notify = append(r.Notify, manifest.RestartUnit(name))
			}
			if utf8.Valid(data) && installSectionRe.Match(data) {
				u := manifest.NewUnit(name, Enabled, true)
				r.EmitUnit = &u
			}
		}

	case dir == "/usr/local/bin/" || dir == "/usr/local/sbin/":
		r.Matched, r.Mode = true, "0755"
	}
	return r, nil
}

func resolveModeGroup(r RuleResult, executable, sensitive bool) (manifest.Mode, string) {
	if r.Mode != "" {
		group := "root"
		if sensitive && r.Group != "" {
			group = r.Group
		}
		return r.Mode, group
	}
	if sensitive {
		if r.Group != "" {
			return "0640", r.Group
		}
		return "0600", "root"
	}
	if executable {
		return "0755", "root"
	}
	return "0644", "root"
}

func existingOwner(m *manifest.Manifest, dest string, extraOwned func(*manifest.Resource) []string) string {
	for _, k := range []manifest.Kind{manifest.KindFile, manifest.KindDownload} {
		if r := m.Get(manifest.ID{Kind: k, Name: dest}); r != nil {
			return r.ID().String()
		}
	}
	if extraOwned != nil {
		for i := range m.Resources {
			if slices.Contains(extraOwned(&m.Resources[i]), dest) {
				return m.Resources[i].ID().String()
			}
		}
	}
	return ""
}

func hasSuffix(s string, suffixes []string) bool {
	return slices.ContainsFunc(suffixes, func(x string) bool { return strings.HasSuffix(s, x) })
}

// CollectLayers walks ordered directory roots in fsys (lowest to highest
// precedence), ignoring dotfiles, rejecting same-layer destination collisions,
// and invoking resolve to map each source path to a File tuple (for example
// stripping ".tmpl" and rendering templates).
func CollectLayers(fsys fs.FS, roots []string, resolve func(dest, src string, raw []byte, executable bool) (File, bool, error)) ([]File, []error) {
	if fsys == nil {
		return nil, nil
	}
	merged := map[string]File{}
	var errs []error
	for _, root := range roots {
		layerSeen := map[string]string{}
		err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && p == root {
				return fs.SkipAll
			}
			if err != nil {
				return err
			}
			if strings.HasPrefix(d.Name(), ".") && p != root {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			rel := strings.TrimPrefix(p, root+"/")
			dest := "/" + rel
			raw, err := fs.ReadFile(fsys, p)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p, err))
				return nil
			}
			info, err := fs.Stat(fsys, p)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p, err))
				return nil
			}
			execBit := info.Mode()&0o111 != 0
			f := File{Dest: dest, Source: p, Data: raw, Executable: execBit}
			if resolve != nil {
				var keep bool
				f, keep, err = resolve(dest, p, raw, execBit)
				if err != nil {
					errs = append(errs, err)
					return nil
				}
				if !keep {
					return nil
				}
			}
			if prev, dup := layerSeen[f.Dest]; dup {
				errs = append(errs, fmt.Errorf("%s and %s both target %s", prev, p, f.Dest))
				return nil
			}
			layerSeen[f.Dest] = p
			merged[f.Dest] = f
			return nil
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", root, err))
		}
	}
	out := make([]File, 0, len(merged))
	for _, dest := range slices.Sorted(maps.Keys(merged)) {
		out = append(out, merged[dest])
	}
	return out, errs
}
