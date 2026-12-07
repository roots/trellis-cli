// Package compile is Layer 3's Trellis compiler: a thin WordPress-first
// adapter over Layer 0 (core/manifest), Layer 1 (overlay, builder, modules),
// Layer 2 (apps/layout, apps/capability), and optional providers (acme,
// mariadb).
package compile

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/lock"
	hostbuilder "github.com/roots/trellis-cli/v2/internal/overlay/builder"
	"github.com/roots/trellis-cli/v2/internal/providers/acme"
	"github.com/roots/trellis-cli/v2/internal/providers/mariadb"
	"github.com/roots/trellis-cli/v2/internal/secrets"
	"github.com/roots/trellis-cli/v2/internal/templates"
)

// Providers returns the core/v1 provider registry used by Trellis manifests.
func Providers() *engine.Registry {
	return engine.NewRegistry(acme.NewProvider(), mariadb.NewProvider())
}

// Input is everything compilation depends on.
type Input struct {
	Env          *config.Environment
	Lock         *lock.Lock
	Secrets      secrets.Store
	Project      fs.FS
	Environments []string
	Version      string
	DevCerts     map[string]Cert
}

// Cert is a certificate (with any intermediates) and its private key, PEM.
type Cert struct{ Cert, Key string }

// DevCertDomains returns the names a development site's certificate covers.
func DevCertDomains(s config.Site) []string {
	d := s.Domains()
	if s.Multisite.Mode == "subdomains" {
		d = append(d, "*."+s.Domain)
	}
	return d
}

// Compile compiles an environment into a finalized core/v1 Manifest.
func Compile(in Input) (*manifest.Manifest, error) {
	if in.Lock == nil {
		in.Lock = lock.New()
	}
	if in.Secrets == nil {
		in.Secrets = secrets.Map{}
	}
	plat, ok := config.LookupOS(in.Env.Server.OS)
	if !ok {
		return nil, fmt.Errorf("unsupported os %q", in.Env.Server.OS)
	}
	if in.Lock.AptSnapshot != "" && plat.Distro != "ubuntu" {
		return nil, fmt.Errorf("trellis.lock: apt_snapshot uses snapshot.ubuntu.com, which doesn't serve %s", in.Env.Server.OS)
	}

	var overrides fs.FS
	if in.Project != nil {
		if sub, err := fs.Sub(in.Project, "server/ejected"); err == nil {
			overrides = sub
		}
	}
	tpl := templates.NewSet(overrides)
	ejectWarnings := checkEjected(tpl, in.Lock)

	hb := hostbuilder.New(in.Env.ServerName(), in.Env.Server.OS, "trellis", in.Lock.Packages)
	hb.Header = "# Managed by Trellis."

	b := &builder{
		hb:       hb,
		in:       in,
		env:      in.Env,
		tpl:      tpl,
		codename: plat.Codename,
		distro:   plat.Distro,
	}
	for _, w := range ejectWarnings {
		b.Warnf("%s", w)
	}
	b.compile()
	if len(b.errs) > 0 {
		return nil, fmt.Errorf("  %w", indent(errors.Join(b.errs...)))
	}
	reg := Providers()
	m, err := b.hb.Finalize(reg.OwnedPathsFn())
	if err != nil {
		return nil, fmt.Errorf("  %w", indent(err))
	}
	if err := reg.ValidateManifest(m); err != nil {
		return nil, fmt.Errorf("  %w", indent(err))
	}
	return m, nil
}

func indent(err error) error {
	return errors.New(strings.ReplaceAll(err.Error(), "\n", "\n  "))
}

// builder adapts Layer 1 Host Builder and Layer 2 capabilities for trellis.yml.
type builder struct {
	hb       *hostbuilder.Builder
	in       Input
	env      *config.Environment
	tpl      *templates.Set
	codename string
	distro   string
	errs     []error
}

func (b *builder) compile() {
	b.base()
	b.web()
	b.sites()
	b.externalDatabases()
	if b.env.LocalDB() {
		b.db()
	}
	b.autoUpdates()
	b.hb.FlushShared()
	b.serverFiles()
	b.commands()
}

func (b *builder) Env() *config.Environment { return b.env }
func (b *builder) Errorf(format string, args ...any) {
	b.errs = append(b.errs, fmt.Errorf(format, args...))
}
func (b *builder) Warnf(format string, args ...any) { b.hb.Warnf(format, args...) }
func (b *builder) Add(rs ...manifest.Resource)      { b.hb.Add(rs...) }
func (b *builder) Pkg(names ...string)              { b.hb.Pkg(names...) }
func (b *builder) Repo(r hostbuilder.AptRepo)       { b.hb.Repo(r) }
func (b *builder) WebSudo(commands ...string)       { b.hb.AllowSudo("web", commands...) }

func (b *builder) Render(name string, data any) string {
	s, err := b.tpl.Render(name, data)
	if err != nil {
		b.errs = append(b.errs, err)
	}
	return s
}

func (b *builder) Secret(v, where string) string {
	s, err := secrets.Resolve(b.in.Secrets, v)
	if err != nil {
		b.Errorf("%s: %v", where, err)
	}
	return s
}

func (b *builder) Required(path ...string) string {
	v, ok := b.in.Secrets.Lookup(path...)
	if !ok {
		b.Errorf("secret %s is missing (run `trellis secrets init %s`)", strings.Join(path, "."), b.env.Name)
	}
	return v
}

func checkEjected(tpl *templates.Set, l *lock.Lock) []string {
	var warnings []string
	for _, name := range templates.Names() {
		if !tpl.Ejected(name) {
			continue
		}
		cur, _ := templates.SHA256(name)
		e, ok := l.Ejected[name]
		switch {
		case !ok:
			warnings = append(warnings, fmt.Sprintf("template %s is ejected but not recorded in trellis.lock; upstream changes can't be detected", name))
		case e.SHA256 != cur:
			warnings = append(warnings, fmt.Sprintf("template %s changed upstream since you ejected it (from %s); compare with `trellis eject --show %s`", name, e.Base, name))
		}
	}
	return warnings
}
