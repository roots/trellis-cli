package ops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/compile"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/devca"
	"github.com/roots/trellis-cli/v2/internal/devvm"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stacks"
	"github.com/roots/trellis-cli/v2/internal/ui"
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

// UpProgress shows what up's own steps can't: the apply, which the CLI
// shows as it shows trellis apply.
type UpProgress struct {
	// Applying is called before up applies trellis.yml to the VM. What it
	// returns is told each of the apply's events, then how it ended.
	Applying func(t *Target) (event func(engine.Event), end func(error))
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
	if inst == nil || !inst.Running() || !inst.MountsMatch(vm) {
		if inst, err = startVM(ctx, f, lima, vm, inst, res); err != nil {
			return nil, err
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
			st := f.IO.UI.Start("Hosts", fmt.Sprintf("pointing %s at the VM in %s (sudo may ask for your password)", res.Hosts[0], f.HostsFile))
			if _, err := hosts.Set(ctx, vm.Name, res.IP, res.Hosts); err != nil {
				st.Fail("couldn't change " + f.HostsFile)
				return nil, err
			}
			st.Done(hostList(res.Hosts) + " → " + res.IP)
		}
	}

	if err := trustCA(ctx, f, opts, res); err != nil {
		return nil, err
	}

	targets, err := Plan(ctx, f, []string{config.DevelopmentEnv})
	if err != nil {
		return nil, err
	}
	if t := targets[0]; !t.Plan.Empty() {
		event, end := progress.Applying(t)
		applied, err := Apply(ctx, f, targets, ApplyProgress{
			Step:  func(format string, args ...any) { fmt.Fprintf(f.IO.UI.Stderr(), format+"\n", args...) },
			Event: func(_ *Target, e engine.Event) { event(e) },
		})
		end(err)
		if err != nil {
			return nil, err
		}
		res.Applied = &applied[0]
	}
	// Then what the sites need before they run from your files.
	for i, s := range e.Sites {
		ran, err := devSetup(ctx, f, targets[0], vm.Name, s, vm.Mounts[i])
		if err != nil {
			return nil, err
		}
		if ran {
			res.SetUp = append(res.SetUp, s.Name)
		}
	}
	return res, nil
}

// startVM creates the VM (inst is nil), or restarts it with the sites'
// directories when they changed, or starts it, as one step that shows
// what Lima is doing.
func startVM(ctx context.Context, f *app.Factory, lima devvm.Lima, vm devvm.VM, inst *devvm.Instance, res *UpResult) (*devvm.Instance, error) {
	what := "starting " + vm.Name
	switch {
	case inst == nil:
		what = "creating " + vm.Name + " (the first time takes a few minutes)"
	case !inst.MountsMatch(vm) && inst.Running():
		what = "restarting " + vm.Name + " with the sites' new directories"
	}
	st := f.IO.UI.Start("VM", what)
	lima.Progress = func(msg string) {
		st.Detail(msg)
		if p := devvm.Phase(msg); p != "" {
			st.Update(p)
		}
	}
	fail := func(err error) (*devvm.Instance, error) {
		st.Fail(strings.TrimSuffix(what, " (the first time takes a few minutes)") + " failed")
		return nil, err
	}
	switch {
	case inst == nil:
		if err := lima.Create(ctx, vm); err != nil {
			return fail(err)
		}
		res.Created = true
	case !inst.MountsMatch(vm):
		if inst.Running() {
			if err := lima.Stop(ctx, vm.Name); err != nil {
				return fail(err)
			}
		}
		if err := lima.SetMounts(ctx, vm); err != nil {
			return fail(err)
		}
	}
	if err := lima.Start(ctx, vm.Name); err != nil {
		return fail(err)
	}
	res.Started = true
	inst, err := lima.Get(ctx, vm.Name)
	if err != nil {
		return fail(err)
	}
	if inst == nil {
		return fail(fmt.Errorf("%s isn't there after starting it", vm.Name))
	}
	st.Done(vm.Name + " " + f.IO.UI.ErrTheme.Dim(f.IO.UI.ErrTheme.Dot()+" "+OSName(vm.OS)))
	return inst, nil
}

// OSName is an OS as people write it: ubuntu-24.04 is Ubuntu 24.04.
func OSName(os string) string {
	name, version, _ := strings.Cut(os, "-")
	if name == "" {
		return os
	}
	return strings.ToUpper(name[:1]) + name[1:] + " " + version
}

// hostList names the domains up points at the VM: the first two, and how
// many more.
func hostList(hosts []string) string {
	if len(hosts) <= 2 {
		return strings.Join(hosts, ", ")
	}
	return fmt.Sprintf("%s, %s and %d more", hosts[0], hosts[1], len(hosts)-2)
}

// trustCA makes this machine's development CA, the first time, and has the
// system trust it, once: development's certificates are signed by it.
func trustCA(ctx context.Context, f *app.Factory, opts UpOptions, res *UpResult) error {
	host, _ := os.Hostname()
	ca, created, err := devca.Ensure(f.CADir(), f.Getenv("USER")+"@"+host, f.Now())
	if err != nil {
		return fmt.Errorf("the development CA: %w", err)
	}
	res.CA = ca.CertPath()
	t := f.Truster()
	if opts.NoTrust || t.Trusted(ca) {
		if created {
			f.IO.UI.Start("HTTPS", "").Done("made this machine's development CA, which signs development's certificates")
		}
		return nil
	}
	st := f.IO.UI.Start("HTTPS", "trusting this machine's development CA (sudo may ask for your password)")
	if err := t.Trust(ctx, ca); err != nil {
		st.Fail("the System keychain didn't take the development CA")
		return err
	}
	res.TrustedCA = true
	if !t.Trusted(ca) {
		st.Warn("the development CA is in the System keychain, but isn't trusted yet")
		f.Warn("certificates the development CA signs still aren't trusted; see %s", ca.CertPath())
		return nil
	}
	st.Done("browsers trust https:// in development")
	return nil
}

// devSetup runs what the site's type needs before it runs from your files
// (WordPress: composer install) when it hasn't been done: in the VM, as
// web, in the site's mount, so it gets the server's tools and versions.
func devSetup(ctx context.Context, f *app.Factory, t *Target, vm string, s config.Site, mount devvm.Mount) (bool, error) {
	d, ok := stacks.Get(s.Type).(stack.Developer)
	if !ok {
		return false, nil
	}
	missing, argv := d.DevSetup(s)
	if _, err := os.Stat(filepath.Join(mount.Location, missing)); !errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	command := strings.Join(argv, " ")
	label := strings.ToUpper(argv[0][:1]) + argv[0][1:]
	st := f.IO.UI.Start(label, fmt.Sprintf("%s for %s, in the VM", command, s.Name))
	target := t.server.Target
	target.RunAs = "web"
	out := &setupOutput{step: st, what: command}
	// The mount belongs to your user, so git (which Composer runs to
	// tell versions) refuses it unless it's marked safe.
	run := append([]string{"env", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=" + mount.MountPoint}, argv...)
	err := t.session.SSH.Interactive(ctx, target, mount.MountPoint, run, false, nil, out, out)
	out.flush()
	if err != nil {
		st.Fail(command+" failed", out.last...)
		return false, app.Errorf("%s: %s failed in the VM: %v", s.Name, command, err).
			WithHint("fix it and run `trellis up` again, or run it yourself: trellis exec development %s -- %s", s.Name, command)
	}
	st.Done(out.summary())
	return true, nil
}

// setupOutput follows a site's setup command (composer install): each line
// is a detail of its step, packages are counted as they're installed, and
// the last lines are kept for a failure.
type setupOutput struct {
	step       *ui.Step
	what       string
	buf        []byte
	last       []string
	total, got int
}

var composerOps = regexp.MustCompile(`Package operations: (\d+) install`)

func (o *setupOutput) Write(p []byte) (int, error) {
	o.buf = append(o.buf, p...)
	for {
		i := bytes.IndexAny(o.buf, "\r\n")
		if i < 0 {
			return len(p), nil
		}
		o.line(string(o.buf[:i]))
		o.buf = o.buf[i+1:]
	}
}

func (o *setupOutput) flush() {
	if len(o.buf) > 0 {
		o.line(string(o.buf))
		o.buf = nil
	}
}

func (o *setupOutput) line(l string) {
	l = strings.TrimRight(ui.Strip(l), " ")
	if strings.TrimSpace(l) == "" {
		return
	}
	o.step.Detail(l)
	if o.last = append(o.last, l); len(o.last) > 8 {
		o.last = o.last[1:]
	}
	if m := composerOps.FindStringSubmatch(l); m != nil {
		o.total, _ = strconv.Atoi(m[1])
	}
	if strings.HasPrefix(strings.TrimSpace(l), "- Installing ") {
		o.got++
		if o.total > 0 {
			o.step.Update(fmt.Sprintf("installing packages · %d of %d", min(o.got, o.total), o.total))
		}
	}
}

// summary says what the command did.
func (o *setupOutput) summary() string {
	if o.total > 0 {
		return fmt.Sprintf("%d packages installed", o.total)
	}
	return "ran " + o.what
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
