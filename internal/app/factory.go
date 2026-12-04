package app

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/roots/trellis-cli/v2/internal/compile"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/devca"
	"github.com/roots/trellis-cli/v2/internal/devvm"
	"github.com/roots/trellis-cli/v2/internal/github"
	"github.com/roots/trellis-cli/v2/internal/knownhosts"
	"github.com/roots/trellis-cli/v2/internal/lock"
	"github.com/roots/trellis-cli/v2/internal/probe"
	"github.com/roots/trellis-cli/v2/internal/project"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/secrets"
)

// Factory builds what commands need. It's the one place side effects come
// from, so tests replace them here.
type Factory struct {
	IO      *IOStreams
	Version string
	// Dir is where to look for the project (-C), default the working
	// directory.
	Dir string
	// Yes answers confirmations (--yes); JSON prints results as JSON.
	Yes, JSON bool
	// Conn overrides how servers are reached (hidden flags, for VMs).
	Conn Connection

	Getenv func(string) string
	Now    func() time.Time
	// Exec runs local processes (ssh, limactl).
	Exec remote.Exec
	// FindAgent returns the agent binary for a server architecture.
	FindAgent func(arch string) (remote.Binary, error)
	// HostsFile is /etc/hosts.
	HostsFile string
	// GOOS is the operating system trellis runs on.
	GOOS string
	// GitHub downloads releases (trellis new starts from Bedrock's).
	GitHub github.Client
	// GH is the GitHub CLI, logged in as you (trellis ci github).
	GH github.CLI
	// KeyFetcher fetches GitHub users' keys (access add, new).
	KeyFetcher github.KeyFetcher
	// Tools resolves what trellis.lock pins: Composer and wp-cli.
	Tools lock.ToolResolver
	// CATrust makes this machine trust the development CA (nil: macOS's
	// System keychain).
	CATrust devca.Truster
	// Net looks at sites from this machine (status), and Roots are the CAs
	// it trusts (nil: the system's).
	Net   probe.Net
	Roots *x509.CertPool

	project *project.Project
	// limaVMs are VMs this run already looked up (trellis up), so its
	// sessions don't ask limactl again.
	limaVMs map[string]remote.LimaVM
	// sshKey is the file holding $TRELLIS_SSH_KEY, sshKeyID a short hash
	// of the key, and cleanup removes the file.
	sshKey, sshKeyID string
	cleanup          []func()
}

// Close removes what the run left behind: the file holding
// $TRELLIS_SSH_KEY.
func (f *Factory) Close() {
	for _, c := range f.cleanup {
		c()
	}
	f.cleanup = nil
}

// KnowLimaVM records how to reach the Lima VM name, for this run's
// sessions.
func (f *Factory) KnowLimaVM(name string, vm remote.LimaVM) {
	if f.limaVMs == nil {
		f.limaVMs = map[string]remote.LimaVM{}
	}
	f.limaVMs[name] = vm
}

// Connection overrides how servers are reached.
type Connection struct {
	Host       string   // an address instead of the environment's host
	Lima       string   // a local Lima VM by name
	User       string   // the SSH user
	SSHOptions []string // extra ssh -o options
}

// New is the Factory for a real run.
func New(version string) *Factory {
	return &Factory{
		IO:      System(),
		Version: version,
		Getenv:  os.Getenv,
		Now:     time.Now,
		Exec:    remote.OSExec{},
		FindAgent: func(arch string) (remote.Binary, error) {
			return remote.FindBinary("", arch)
		},
		HostsFile:  "/etc/hosts",
		GOOS:       runtime.GOOS,
		GitHub:     github.Client{UserAgent: "trellis-cli/" + version},
		GH:         github.GH{Exec: remote.OSExec{}},
		KeyFetcher: github.HTTPKeyFetcher{},
		Tools:      lock.HTTPToolResolver{},
		Net:        probe.System{UserAgent: "trellis-cli/" + version},
	}
}

// Lima runs limactl.
func (f *Factory) Lima() devvm.Lima { return devvm.Lima{Exec: f.Exec} }

// Hosts edits /etc/hosts (through sudo, which may ask for a password).
func (f *Factory) Hosts() devvm.Hosts {
	return devvm.Hosts{Path: f.HostsFile, Exec: sudoExec{f.Exec, f.IO}, In: f.IO.In, Out: f.IO.ErrOut}
}

// sudoExec runs processes through sudo, which may wait for a password.
type sudoExec struct {
	remote.Exec
	io *IOStreams
}

func (e sudoExec) Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	defer e.io.Status.Blocked(needsAuth, "sudo may ask for your password")()
	defer e.io.UI.Pause()()
	return e.Exec.Run(ctx, argv, stdin, stdout, stderr)
}

// ServerLabel names e's server for people: the address Trellis connects
// to, or development's VM by its name.
func (f *Factory) ServerLabel(e *config.Environment) string {
	switch {
	case f.Conn.Host != "":
		return f.Conn.Host
	case f.Conn.Lima != "":
		return f.Conn.Lima
	case e.Host != "":
		return e.Host
	}
	return f.DevVM(e)
}

// DevVM is development's VM: --lima, or the project's own (trellis up).
func (f *Factory) DevVM(e *config.Environment) string {
	if f.Conn.Lima != "" {
		return f.Conn.Lima
	}
	return devvm.Name(e)
}

// CI reports whether this runs in CI (CI=true, as GitHub Actions sets).
func (f *Factory) CI() bool { return f.Getenv("CI") == "true" }

// Project opens the project that holds Dir: the nearest trellis.yml, or
// trellis/trellis.yml, from Dir up.
func (f *Factory) Project() (*project.Project, error) {
	if f.project != nil {
		return f.project, nil
	}
	dir := f.Dir
	if dir == "" {
		dir = "."
	}
	p, err := project.Open(dir)
	if err != nil {
		if errors.Is(err, config.ErrNotFound) {
			if root := findAnsibleProject(dir); root != "" {
				return nil, &Error{Message: root + " is a Trellis project that uses Ansible, which this trellis doesn't support",
					Hint: "use trellis-cli 1.x for it, or migrate it to trellis.yml (https://roots.io/trellis/docs/)", Err: err}
			}
			return nil, &Error{Message: err.Error(), Hint: "run trellis in a site with a trellis/ directory (or -C <dir>), start one with `trellis new <name>`, or run `trellis init` in a Bedrock site", Err: err}
		}
		return nil, err
	}
	p.DevCerts = f.devCerts
	f.project = p
	return p, nil
}

// CADir is where this machine's development CA lives.
func (f *Factory) CADir() string { return filepath.Join(ConfigDir(), "ca") }

// Truster trusts the development CA on this machine.
func (f *Factory) Truster() devca.Truster {
	if f.CATrust != nil {
		return f.CATrust
	}
	return devca.Keychain{Exec: sudoExec{f.Exec, f.IO}, In: f.IO.In, Out: f.IO.ErrOut, Now: f.Now}
}

// devCerts signs development's self-signed sites' certificates with the
// development CA, once there is one (trellis up makes it).
func (f *Factory) devCerts(e *config.Environment) (map[string]compile.Cert, error) {
	ca, err := devca.Load(f.CADir())
	if ca == nil || err != nil {
		return nil, err
	}
	certs := map[string]compile.Cert{}
	for _, s := range e.Sites {
		if s.HTTPS.Mode != config.HTTPSSelfSigned {
			continue
		}
		c, k, err := ca.Issue(compile.DevCertDomains(s), f.Now())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		certs[s.Name] = compile.Cert{Cert: c, Key: k}
	}
	if domain := compile.MailpitDomain(e); domain != "" {
		c, k, err := ca.Issue([]string{domain}, f.Now())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", domain, err)
		}
		certs[compile.MailpitCert] = compile.Cert{Cert: c, Key: k}
	}
	return certs, nil
}

// findAnsibleProject looks from dir up for Ansible Trellis: group_vars/
// beside server.yml, in a directory itself or in its trellis/ next to
// site/ (Ansible Trellis's layout; a lone trellis/ checkout isn't a
// project).
func findAnsibleProject(dir string) string {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	ansible := func(d string) bool {
		return isDir(filepath.Join(d, "group_vars")) && isFile(filepath.Join(d, "server.yml"))
	}
	for {
		if ansible(dir) {
			return dir
		}
		if t := filepath.Join(dir, "trellis"); ansible(t) && isDir(filepath.Join(dir, "site")) {
			return t
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func isDir(p string) bool  { fi, err := os.Stat(p); return err == nil && fi.IsDir() }
func isFile(p string) bool { fi, err := os.Stat(p); return err == nil && !fi.IsDir() }

// Keys finds your keys for decrypting secrets on first use: $TRELLIS_AGE_KEY
// or $TRELLIS_AGE_KEY_FILE, your Trellis age key, then your SSH keys
// (asking for a passphrase only for a key that can decrypt the file).
func (f *Factory) Keys() secrets.Keys {
	return secrets.DefaultKeySources(ConfigDir(), f.IO.ReadSecret).Keys()
}

// Compile resolves and compiles an environment, decrypting its secrets.
func (f *Factory) Compile(env string) (*project.Compiled, error) {
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	c, err := p.Compile(env, f.Version, f.Keys())
	if err != nil {
		return nil, err
	}
	if c.PlaintextSecrets != "" {
		f.Warn("%s is not encrypted; run `trellis secrets rekey %s` before committing it", c.PlaintextSecrets, env)
	}
	return c, nil
}

// Warn prints a warning to stderr: "! ..." in color, "warning: ..."
// otherwise.
func (f *Factory) Warn(format string, args ...any) {
	t := f.IO.UI.ErrTheme
	msg := t.Inline(fmt.Sprintf(format, args...))
	if t.Color {
		fmt.Fprintf(f.IO.UI.Stderr(), "%s %s\n", t.Warn(), msg)
		return
	}
	fmt.Fprintf(f.IO.UI.Stderr(), "warning: %s\n", msg)
}

// Role is who a session logs in as.
type Role int

const (
	// Admin provisions: root (or the environment's user) with an
	// access.admins key.
	Admin Role = iota
	// Deployer deploys and rolls back: web, as admins and access.deploy can, and
	// reads no secrets.
	Deployer
)

// Endpoint is how to reach an environment's server.
type Endpoint struct {
	SSH    *remote.SSH
	Target remote.Target
	// VM reports that the server is a local Lima VM, whose user (Lima's
	// own, with passwordless sudo) stands in for root and admin.
	VM bool
}

// Endpoint resolves how to reach env's server as role, honouring Conn,
// without logging in: interactive commands (wp, ssh, exec) need nothing
// more. Development without a host is the VM trellis up runs.
func (f *Factory) Endpoint(ctx context.Context, env *config.Environment, role Role) (*Endpoint, error) {
	user, runAs := "root", ""
	if env.User != "" {
		user = env.User
	}
	if role == Deployer {
		user, runAs = "web", "web"
	}
	ssh := remote.NewSSH()
	ssh.Exec = f.Exec
	opts := []string{remote.HostKeyChecking(f.CI())}
	if p, err := f.Project(); err == nil {
		if path := filepath.Join(p.Root, knownhosts.FileName); isFile(path) && knownhosts.Option(path) != "" {
			opts = append(opts, knownhosts.Option(path))
		}
	}
	key, err := f.sshKeyFile()
	if err != nil {
		return nil, err
	}
	if key != "" {
		// Its own shared connections: not one your own key opened.
		opts = append(opts, `IdentityFile="`+key+`"`, "IdentitiesOnly=yes")
		ssh.ControlPath = "~/.ssh/trellis-" + f.sshKeyID + "-%C"
	}
	ssh.Options = append(opts, f.Conn.SSHOptions...)
	if _, real := f.Exec.(remote.OSExec); real {
		ensureSSHDir()
	}
	host, port := f.Conn.Host, 0
	lima := f.Conn.Lima
	if lima == "" && host == "" && env.Host == "" && env.Name == config.DevelopmentEnv {
		lima = f.DevVM(env) // the VM trellis up runs
	}
	if lima != "" {
		vm, known := f.limaVMs[lima]
		var err error
		if !known {
			vm, err = remote.Lima(ctx, ssh.Exec, lima)
		}
		if err != nil {
			if f.Conn.Lima == "" {
				return nil, &Error{Message: err.Error(), Hint: "start the development VM with `trellis up`", Err: err}
			}
			return nil, err
		}
		host, port, user = "127.0.0.1", vm.Port, vm.User
		ssh.Options = append(vm.Options(), f.Conn.SSHOptions...)
	}
	if f.Conn.User != "" {
		user = f.Conn.User
	}
	if host == "" {
		host = env.Host
	}
	if host == "" {
		return nil, Errorf("environment %s has no host", env.Name).WithHint("set environments.%s.host in trellis.yml", env.Name)
	}
	if port == 0 {
		port = env.Port
	}
	return &Endpoint{SSH: ssh, Target: remote.Target{Host: host, Port: port, User: user, RunAs: runAs}, VM: lima != ""}, nil
}

// sshKeyFile writes $TRELLIS_SSH_KEY, a private key (CI's deploy key, from a
// secret), to a file only you can read, once a run, and returns its path:
// "" without one. Close removes it.
func (f *Factory) sshKeyFile() (string, error) {
	key := strings.TrimSpace(f.Getenv("TRELLIS_SSH_KEY"))
	if key == "" || f.sshKey != "" {
		return f.sshKey, nil
	}
	if _, err := ssh.ParseRawPrivateKey([]byte(key)); err != nil {
		return "", &Error{Message: "TRELLIS_SSH_KEY isn't a private SSH key without a passphrase: " + err.Error(),
			Hint: "set it to the whole key file, from -----BEGIN to -----END (trellis ci github sets it in GitHub)", Err: err}
	}
	sum := sha256.Sum256([]byte(key))
	dir, err := os.MkdirTemp("", "trellis-key-")
	if err != nil {
		return "", err
	}
	f.cleanup = append(f.cleanup, func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "id")
	if err := os.WriteFile(path, []byte(key+"\n"), 0o600); err != nil {
		return "", err
	}
	f.sshKey, f.sshKeyID = path, hex.EncodeToString(sum[:4])
	return path, nil
}

// ensureSSHDir makes ~/.ssh, where ssh shares connections, when it's missing
// (a fresh CI runner): ssh fails without it.
func ensureSSHDir() {
	if home, err := os.UserHomeDir(); err == nil {
		_ = os.MkdirAll(filepath.Join(home, ".ssh"), 0o700)
	}
}

// Session connects to env's server as role, honouring Conn, and makes sure
// the agent is there.
func (f *Factory) Session(ctx context.Context, env *config.Environment, role Role) (*remote.Session, *remote.Server, error) {
	ep, err := f.Endpoint(ctx, env, role)
	if err != nil {
		return nil, nil, err
	}
	s := f.SessionAt(ep)
	srv, err := s.Connect(ctx, env)
	return s, srv, LoginHint(err)
}

// LoginHint gives a failed login its hint, printed on its own line.
func LoginHint(err error) error {
	var le *remote.LoginError
	if errors.As(err, &le) {
		return &Error{Message: le.Error(), Hint: le.Hint(), Err: le}
	}
	return err
}

// SessionAt is a session with the server at ep, not connected yet.
func (f *Factory) SessionAt(ep *Endpoint) *remote.Session {
	t := ep.Target
	return &remote.Session{SSH: ep.SSH, Host: t.Host, Port: t.Port, User: t.User, RunAs: t.RunAs, FindBinary: f.FindAgent}
}
