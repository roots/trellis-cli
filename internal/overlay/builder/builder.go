// Package builder implements the Layer 1a composable Host Builder contract
// (docs/spec/02-overlay.md Section 6). Opt-in OS modules and higher layers
// emit core/v1 resources through one Builder so shared files (sysusers,
// tmpfiles, sudoers, nftables ports, apt origins) stay single-owner.
package builder

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay"
)

// AptRepo describes a third-party APT repository with an offline-verified
// inlined signing key (delivered as a core/v1 file resource in phase repos).
type AptRepo struct {
	Name       string // deb822 sources file: <ns>-<Name>.sources
	URI        string
	Suite      string
	Components string
	KeyFile    string // installed under /etc/apt/keyrings/<KeyFile>
	KeyData    []byte // inlined ASCII-armored (.asc) or binary (.gpg) keyring
	Origin     string // Origin in Release file for unattended-upgrades
}

// PortRule is a firewall port allowance merged into nftables.
type PortRule struct {
	Proto   string   // "tcp" or "udp"
	Ports   string   // "80", "443", or "60000-61000"
	Sources []string // empty means open to any source
}

// Builder coordinates Layer 0 manifest assembly across modules and overlays.
type Builder struct {
	Namespace string
	OS        string
	Header    string // comment header, e.g. "# Managed by <ns>."
	Overlay   *overlay.Compiler

	m        *manifest.Manifest
	pinned   map[string]string
	pkgs     map[string]bool
	origins  []string
	sysusers []string
	tmpfiles []string
	ports    []PortRule
	sudo     map[string][]string // user -> exact sudoers rules
	errs     []error
	flushed  bool
}

// New creates a Host Builder for node, osName, and state namespace ns.
func New(node, osName, ns string, pinnedPackages map[string]string) *Builder {
	m := manifest.New(node)
	m.OS = osName
	return &Builder{
		Namespace: ns,
		OS:        osName,
		Header:    "# Managed by " + ns + ".",
		Overlay:   overlay.NewCompiler(ns),
		m:         m,
		pinned:    pinnedPackages,
		pkgs:      map[string]bool{},
		sudo:      map[string][]string{},
	}
}

// Manifest returns the underlying core/v1 manifest being built.
func (b *Builder) Manifest() *manifest.Manifest { return b.m }

// Errorf records a compilation error.
func (b *Builder) Errorf(format string, args ...any) {
	b.errs = append(b.errs, fmt.Errorf(format, args...))
}

// Warnf records a compiler warning propagated into plans.
func (b *Builder) Warnf(format string, args ...any) {
	b.m.Warnings = append(b.m.Warnings, fmt.Sprintf(format, args...))
}

// Add appends resources to the manifest, recording ownership or validation errors.
func (b *Builder) Add(rs ...manifest.Resource) {
	if err := b.m.Add(rs...); err != nil {
		b.errs = append(b.errs, err)
	}
}

// Pkg adds deduplicated apt packages, applying version pins when present.
func (b *Builder) Pkg(names ...string) {
	for _, n := range names {
		if n == "" || b.pkgs[n] {
			continue
		}
		b.pkgs[n] = true
		ver := ""
		if b.pinned != nil {
			ver = b.pinned[n]
		}
		b.Add(manifest.NewPackage(n, ver))
	}
}

// Repo adds a deb822 APT repository and its inlined signing key in phase repos.
func (b *Builder) Repo(r AptRepo) {
	if r.Origin != "" && !slices.Contains(b.origins, r.Origin) {
		b.origins = append(b.origins, r.Origin)
	}
	keyringPath := "/etc/apt/keyrings/" + r.KeyFile
	var keyRes manifest.Resource
	if utf8.Valid(r.KeyData) {
		keyRes = manifest.NewRootFile(keyringPath, string(r.KeyData), 0o644, overlay.AptUpdate).InPhase(manifest.PhaseRepos)
	} else {
		keyRes = manifest.NewBinaryFile(keyringPath, r.KeyData, 0o644, "root", "root", overlay.AptUpdate).InPhase(manifest.PhaseRepos)
	}
	sources := fmt.Sprintf("%s\nTypes: deb\nURIs: %s\nSuites: %s\nComponents: %s\nSigned-By: %s\n",
		b.Header, r.URI, r.Suite, r.Components, keyringPath)
	srcRes := manifest.NewRootFile("/etc/apt/sources.list.d/"+b.Namespace+"-"+r.Name+".sources", sources, 0o644, overlay.AptUpdate).InPhase(manifest.PhaseRepos)
	b.Add(keyRes, srcRes)
}

// Origins returns the APT origins registered through Repo.
func (b *Builder) Origins() []string { return slices.Clone(b.origins) }

// PinnedPackages returns sorted package names pinned in the lockfile.
func (b *Builder) PinnedPackages() []string {
	if len(b.pinned) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(b.pinned))
}

// Sysuser appends lines to /etc/sysusers.d/<ns>.conf.
func (b *Builder) Sysuser(lines ...string) { b.sysusers = append(b.sysusers, lines...) }

// Tmpfile appends lines to /etc/tmpfiles.d/<ns>.conf.
func (b *Builder) Tmpfile(lines ...string) { b.tmpfiles = append(b.tmpfiles, lines...) }

// AllowPort registers a firewall port rule.
func (b *Builder) AllowPort(rule PortRule) { b.ports = append(b.ports, rule) }

// Ports returns all registered firewall port rules.
func (b *Builder) Ports() []PortRule { return slices.Clone(b.ports) }

// AllowSudo appends a raw sudoers rule for user (for example
// "admin ALL=(ALL) NOPASSWD:ALL" or specific NOPASSWD commands).
func (b *Builder) AllowSudo(user string, commands ...string) {
	for _, c := range commands {
		if !slices.Contains(b.sudo[user], c) {
			b.sudo[user] = append(b.sudo[user], c)
		}
	}
}

// AddPathRule registers a higher-layer overlay/v1 path rule.
func (b *Builder) AddPathRule(r overlay.PathRule) { b.Overlay.AddPathRule(r) }

// DenyPrefix registers a higher-layer denied prefix in the overlay compiler.
func (b *Builder) DenyPrefix(prefix string) { b.Overlay.DenyPrefix(prefix) }

// FlushShared emits coordinated sysusers, tmpfiles, and sudoers resources.
// Call before ApplyOverlay so overlay files see ownership of those paths.
func (b *Builder) FlushShared() {
	if b.flushed {
		return
	}
	b.flushed = true
	if len(b.sysusers) > 0 {
		path := "/etc/sysusers.d/" + b.Namespace + ".conf"
		content := b.Header + "\n" + strings.Join(b.sysusers, "\n") + "\n"
		b.Add(manifest.NewRootFile(path, content, 0o644, manifest.RunCommand("systemd-sysusers")).InPhase(manifest.PhaseIdentity))
	}
	if len(b.tmpfiles) > 0 {
		path := "/etc/tmpfiles.d/" + b.Namespace + ".conf"
		content := b.Header + "\n" + strings.Join(b.tmpfiles, "\n") + "\n"
		b.Add(manifest.NewRootFile(path, content, 0o644, manifest.RunCommand("systemd-tmpfiles", "--create", path)).InPhase(manifest.PhaseIdentity))
	}
	if len(b.sudo) > 0 {
		var lines []string
		lines = append(lines, b.Header)
		for _, user := range slices.Sorted(maps.Keys(b.sudo)) {
			cmds := b.sudo[user]
			if len(cmds) == 1 && strings.HasPrefix(cmds[0], user+" ") {
				lines = append(lines, cmds[0])
			} else {
				lines = append(lines, user+" ALL=(root) NOPASSWD: "+strings.Join(cmds, ", "))
			}
		}
		path := "/etc/sudoers.d/90-" + b.Namespace
		b.Add(manifest.NewRootFile(path, strings.Join(lines, "\n")+"\n", 0o440).WithValidate("visudo", "-cf", "%s"))
	}
}

// ApplyOverlay compiles resolved overlay files into the manifest.
func (b *Builder) ApplyOverlay(files []overlay.File, extraOwned func(*manifest.Resource) []string) {
	b.FlushShared()
	b.errs = append(b.errs, b.Overlay.Compile(b.m, files, b.Pkg, extraOwned)...)
}

// AddCommand adds a guarded root shell exec in phase post that re-runs when
// run, env, or any watched managed path changes.
func (b *Builder) AddCommand(name, run string, watchPaths []string, env map[string]string) {
	h := sha256.New()
	h.Write([]byte(run))
	for _, p := range watchPaths {
		h.Write([]byte{0})
		h.Write([]byte(p))
		matched := false
		for i := range b.m.Resources {
			r := &b.m.Resources[i]
			if r.Kind != manifest.KindFile && r.Kind != manifest.KindDownload {
				continue
			}
			if r.Name == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(r.Name, p)) {
				matched = true
				h.Write([]byte{0})
				h.Write([]byte(r.Digest()))
			}
		}
		if !matched {
			b.Errorf("command %s: watched path %q is not managed by this manifest", name, p)
		}
	}
	inputs := hex.EncodeToString(h.Sum(nil))[:16]
	ex := manifest.NewExec(name, []string{"/bin/sh", "-c", run}, inputs).WithEnv(env)
	b.Add(ex)
}

// Finalize flushes shared files, wires EnvironmentFile= restart notifications
// across all managed systemd units, validates, canonicalizes, and returns the
// manifest.
func (b *Builder) Finalize(extraOwned ...func(*manifest.Resource) []string) (*manifest.Manifest, error) {
	b.FlushShared()
	overlay.WireEnvironmentFiles(b.m)
	if len(b.errs) > 0 {
		return nil, errors.Join(b.errs...)
	}
	b.m.Finalize()
	if err := b.m.Validate(extraOwned...); err != nil {
		return nil, err
	}
	return b.m, nil
}
