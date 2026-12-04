package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/compile"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/devca"
	"github.com/roots/trellis-cli/v2/internal/devvm"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

// UpResult is what up reports.
type UpResult struct {
	VM string `json:"vm"`
	// Created and Started say what up did to the VM.
	Created bool   `json:"created"`
	Started bool   `json:"started"`
	IP      string `json:"ip"`
	// Hosts are the domains pointed at the VM in /etc/hosts.
	Hosts []string `json:"hosts,omitempty"`
	// Applied is set when trellis.yml had changes for the VM.
	Applied *Applied `json:"applied,omitempty"`
	// CA is this machine's development CA certificate, which signs the
	// sites' certificates; TrustedCA is set when up made the system trust
	// it.
	CA        string `json:"ca"`
	TrustedCA bool   `json:"trusted_ca,omitempty"`
	// Mail is development's mail catcher (Mailpit), when it has one.
	Mail string `json:"mail,omitempty"`
	// SetUp are the sites set up in the VM (WordPress: composer install).
	SetUp []string  `json:"set_up,omitempty"`
	Sites []SiteURL `json:"sites"`
}

// SiteURL is a site and where it's served.
type SiteURL struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// UpOptions changes what up does.
type UpOptions struct {
	// NoHosts leaves /etc/hosts alone; NoTrust leaves the system's trusted
	// certificates alone (the development CA is still made and used).
	NoHosts, NoTrust bool
}

// UpProgress reports up's steps as they happen.
type UpProgress struct {
	Step  func(format string, args ...any)
	Event func(engine.Event)
}

// development resolves the project's development environment.
func development(f *app.Factory) (*config.Environment, string, error) {
	p, err := f.Project()
	if err != nil {
		return nil, "", err
	}
	e, err := p.Config.Resolve(config.DevelopmentEnv)
	if err != nil {
		return nil, "", err
	}
	if e.Host != "" {
		return nil, "", app.Errorf("development has a host (%s), so it isn't a local VM", e.Host).
			WithHint("remove environments.development.host to develop in a VM with trellis up")
	}
	return e, p.Root, nil
}

// Up starts the development VM (creating it the first time) with every
// site's files mounted, points the sites' domains at it, and applies
// trellis.yml to it when anything changed.
func Up(ctx context.Context, f *app.Factory, opts UpOptions, progress UpProgress) (*UpResult, error) {
	if f.GOOS != "darwin" {
		return nil, app.Errorf("trellis up runs a Lima VM with Apple's virtualization, so it needs macOS for now")
	}
	e, root, err := development(f)
	if err != nil {
		return nil, err
	}
	vm := devvm.Desired(f.DevVM(e), e, root)
	for _, m := range vm.Mounts {
		if fi, err := os.Stat(m.Location); err != nil || !fi.IsDir() {
			return nil, app.Errorf("%s isn't a directory", m.Location).WithHint("each site's source must be its files on this machine (relative to trellis.yml)")
		}
	}
	lima := f.Lima()
	res := &UpResult{VM: vm.Name}
	inst, err := lima.Get(ctx, vm.Name)
	if err != nil {
		return nil, err
	}
	switch {
	case inst == nil:
		progress.Step("Creating the development VM %s (the first time takes a few minutes)…", vm.Name)
		if err := lima.Create(ctx, vm); err != nil {
			return nil, err
		}
		res.Created = true
	case !inst.MountsMatch(vm):
		if inst.Running() {
			progress.Step("The sites' directories changed: restarting %s with them…", vm.Name)
			if err := lima.Stop(ctx, vm.Name); err != nil {
				return nil, err
			}
		}
		if err := lima.SetMounts(ctx, vm); err != nil {
			return nil, err
		}
	}
	if inst == nil || !inst.Running() || !inst.MountsMatch(vm) {
		if !res.Created {
			progress.Step("Starting %s…", vm.Name)
		}
		if err := lima.Start(ctx, vm.Name); err != nil {
			return nil, err
		}
		res.Started = true
		if inst, err = lima.Get(ctx, vm.Name); err != nil {
			return nil, err
		}
		if inst == nil {
			return nil, fmt.Errorf("%s isn't there after starting it", vm.Name)
		}
	}
	if res.IP, err = lima.IP(ctx, inst); err != nil {
		return nil, err
	}
	// The plan below connects to the VM: it needn't look it up again.
	if v, err := remote.LimaAt(ctx, f.Exec, inst.Name, inst.Status, inst.SSHLocalPort, inst.Dir); err == nil {
		f.KnowLimaVM(inst.Name, v)
	}

	for _, s := range e.Sites {
		res.Hosts = append(res.Hosts, s.Domains()...)
		res.Sites = append(res.Sites, SiteURL{Name: s.Name, URL: stack.Scheme(s) + "://" + s.Domain})
	}
	if domain := compile.MailpitDomain(e); domain != "" {
		res.Hosts = append(res.Hosts, domain)
		res.Mail = "https://" + domain
	}
	if !opts.NoHosts {
		hosts := f.Hosts()
		has, err := hosts.Has(vm.Name, res.IP, res.Hosts)
		if err != nil {
			return nil, err
		}
		if !has {
			progress.Step("Pointing %s at %s in %s (sudo may ask for your password)…", strings.Join(res.Hosts, ", "), res.IP, f.HostsFile)
			if _, err := hosts.Set(ctx, vm.Name, res.IP, res.Hosts); err != nil {
				return nil, err
			}
		}
	}

	if err := trustCA(ctx, f, opts, res, progress); err != nil {
		return nil, err
	}

	targets, err := Plan(ctx, f, []string{config.DevelopmentEnv})
	if err != nil {
		return nil, err
	}
	if t := targets[0]; !t.Plan.Empty() {
		progress.Step("Applying trellis.yml to %s (%d changes)…", vm.Name, t.Changes())
		applied, err := Apply(ctx, f, targets, ApplyProgress{Step: progress.Step, Event: func(_ *Target, e engine.Event) { progress.Event(e) }})
		if err != nil {
			return nil, err
		}
		res.Applied = &applied[0]
	}
	// Then what the sites need before they run from your files.
	for i, s := range e.Sites {
		ran, err := devSetup(ctx, f, targets[0], vm.Name, s, vm.Mounts[i], progress)
		if err != nil {
			return nil, err
		}
		if ran {
			res.SetUp = append(res.SetUp, s.Name)
		}
	}
	return res, nil
}

// trustCA makes this machine's development CA, the first time, and has the
// system trust it, once: development's certificates are signed by it.
func trustCA(ctx context.Context, f *app.Factory, opts UpOptions, res *UpResult, progress UpProgress) error {
	host, _ := os.Hostname()
	ca, created, err := devca.Ensure(f.CADir(), f.Getenv("USER")+"@"+host, f.Now())
	if err != nil {
		return fmt.Errorf("the development CA: %w", err)
	}
	res.CA = ca.CertPath()
	if created {
		progress.Step("Created this machine's development CA (%s): it signs every project's development certificates.", ca.CertPath())
	}
	t := f.Truster()
	if opts.NoTrust || t.Trusted(ca) {
		return nil
	}
	progress.Step("Trusting the development CA in the System keychain, so browsers trust https:// in development (sudo may ask for your password)…")
	if err := t.Trust(ctx, ca); err != nil {
		return err
	}
	res.TrustedCA = true
	if !t.Trusted(ca) {
		f.Warn("the System keychain has the development CA, but certificates it signs still aren't trusted; see %s", ca.CertPath())
	}
	return nil
}

// devSetup runs what the site's type needs before it runs from your files
// (WordPress: composer install) when it hasn't been done: in the VM, as
// web, in the site's mount, so it gets the server's tools and versions.
func devSetup(ctx context.Context, f *app.Factory, t *Target, vm string, s config.Site, mount devvm.Mount, progress UpProgress) (bool, error) {
	d, ok := stacks.Get(s.Type).(stack.Developer)
	if !ok {
		return false, nil
	}
	missing, argv := d.DevSetup(s)
	if _, err := os.Stat(filepath.Join(mount.Location, missing)); !errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	command := strings.Join(argv, " ")
	progress.Step("%s has no %s: running %s in %s…", s.Name, missing, command, vm)
	target := t.server.Target
	target.RunAs = "web"
	if err := t.session.SSH.Interactive(ctx, target, mount.MountPoint, argv, false, nil, f.IO.ErrOut, f.IO.ErrOut); err != nil {
		return false, app.Errorf("%s: %s failed in the VM: %v", s.Name, command, err).
			WithHint("fix it and run `trellis up` again, or run it yourself: trellis exec development %s -- %s", s.Name, command)
	}
	return true, nil
}

// DownResult is what down reports.
type DownResult struct {
	VM      string `json:"vm"`
	Existed bool   `json:"existed"`
	Stopped bool   `json:"stopped"`
	Deleted bool   `json:"deleted"`
}

// DevVM is the development VM's name, and the VM (nil when there's none).
func DevVM(ctx context.Context, f *app.Factory) (string, *devvm.Instance, error) {
	e, _, err := development(f)
	if err != nil {
		return "", nil, err
	}
	name := f.DevVM(e)
	inst, err := f.Lima().Get(ctx, name)
	return name, inst, err
}

// Down stops the development VM, and with del deletes it and its
// /etc/hosts entries.
func Down(ctx context.Context, f *app.Factory, name string, inst *devvm.Instance, del bool) (*DownResult, error) {
	res := &DownResult{VM: name, Existed: inst != nil}
	if inst == nil {
		return res, nil
	}
	lima := f.Lima()
	if inst.Running() {
		if err := lima.Stop(ctx, name); err != nil {
			return nil, err
		}
		res.Stopped = true
	}
	if !del {
		return res, nil
	}
	if err := lima.Delete(ctx, name); err != nil {
		return nil, err
	}
	res.Deleted = true
	if _, err := f.Hosts().Remove(ctx, name); err != nil {
		return res, err
	}
	return res, nil
}
