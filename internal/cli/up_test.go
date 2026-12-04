package cli_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/roots/trellis-cli/v2/internal/devca"
	"github.com/roots/trellis-cli/v2/internal/remote/remotetest"
)

// machine fakes this machine's tools for up and down: limactl (one VM
// world), sudo cp (for /etc/hosts) and ssh (into the VM, a fake server).
type machine struct {
	ssh   *remotetest.FakeSSH
	vms   map[string]*fakeVM
	calls []string
	sudos int
	// composer is each composer install run in a VM, as its command;
	// composerFails makes it fail.
	composer      []string
	composerFails bool
}

type fakeVM struct {
	running bool
	mounts  []map[string]any
}

func (m *machine) Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	switch argv[0] {
	case "ssh":
		if cmd := argv[len(argv)-1]; strings.Contains(cmd, "'composer' 'install'") {
			return m.composerInstall(cmd)
		}
		return m.ssh.Run(ctx, argv, stdin, stdout, stderr)
	case "sudo":
		if len(argv) == 4 && argv[1] == "cp" {
			m.sudos++
			b, err := os.ReadFile(argv[2])
			if err != nil {
				return err
			}
			return os.WriteFile(argv[3], b, 0o644)
		}
	case "limactl":
		return m.limactl(argv[1:], stdin, stdout)
	}
	return errors.New("unexpected command " + strings.Join(argv, " "))
}

// composerInstall runs composer install in a VM: it installs into the
// mount's directory on this machine.
func (m *machine) composerInstall(cmd string) error {
	m.composer = append(m.composer, cmd)
	if m.composerFails {
		return errors.New("exit status 2")
	}
	dir, _, _ := strings.Cut(strings.TrimPrefix(cmd, "cd '"), "'")
	for _, vm := range m.vms {
		for _, mt := range vm.mounts {
			if mt["mountPoint"] == dir {
				loc := mt["location"].(string)
				if err := os.MkdirAll(filepath.Join(loc, "vendor"), 0o755); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(loc, "vendor", "autoload.php"), nil, 0o644)
			}
		}
	}
	return errors.New("composer: no composer.json in " + dir)
}

func (m *machine) limactl(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "--log-format=json" {
		args = args[1:]
		fmt.Fprintf(stdout, `{"level":"info","msg":"Starting the instance %q with VM driver \"vz\"","time":"2026-12-02T18:36:06-05:00"}`+"\n", args[len(args)-1])
	}
	call := strings.Join(args, " ")
	m.calls = append(m.calls, "limactl "+call)
	name := args[len(args)-1]
	vm := m.vms[name]
	switch {
	case call == "list --json":
		for n, v := range m.vms {
			status := "Stopped"
			if v.running {
				status = "Running"
			}
			b, _ := json.Marshal(map[string]any{"name": n, "status": status, "dir": "/lima/" + n, "sshLocalPort": 60022,
				"network": []map[string]string{{"macAddress": "52:55:55:00:00:01", "interface": "lima0"}},
				"config":  map[string]any{"mounts": v.mounts}})
			fmt.Fprintf(stdout, "%s\n", b)
		}
		return nil
	case strings.HasPrefix(call, "create "):
		name = strings.TrimPrefix(args[2], "--name=")
		cfg, _ := io.ReadAll(stdin)
		var c struct {
			Mounts []map[string]any `yaml:"mounts"`
		}
		_ = yamlUnmarshal(cfg, &c)
		m.vms[name] = &fakeVM{mounts: c.Mounts}
		return nil
	case strings.HasPrefix(call, "start "):
		vm.running = true
		return nil
	case strings.HasPrefix(call, "stop "):
		vm.running = false
		return nil
	case strings.HasPrefix(call, "delete "):
		delete(m.vms, name)
		return nil
	case strings.HasPrefix(call, "list ") && strings.Contains(call, "--format"):
		name = args[1]
		if v := m.vms[name]; v != nil && v.running {
			fmt.Fprintf(stdout, "Running 60022 /lima/%s\n", name)
		}
		return nil
	case strings.HasPrefix(call, "shell ") && strings.HasSuffix(call, "whoami"):
		fmt.Fprintln(stdout, "lima")
		return nil
	case strings.HasSuffix(call, "ip -o link show; echo ---; ip route show"):
		fmt.Fprint(stdout, "2: lima0: <BROADCAST> link/ether 52:55:55:00:00:01\n---\ndefault via 192.168.105.1 dev lima0 proto dhcp src 192.168.105.4 metric 100\n")
		return nil
	}
	return errors.New("unexpected limactl " + call)
}

func TestUpAndDown(t *testing.T) {
	e := newEnv(t, "minimal")
	site := filepath.Dir(e.dir)
	if err := os.WriteFile(filepath.Join(site, "composer.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	hosts := filepath.Join(t.TempDir(), "hosts")
	if err := os.WriteFile(hosts, []byte("127.0.0.1 localhost\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.ssh.Users["lima"] = true
	m := &machine{ssh: e.ssh, vms: map[string]*fakeVM{}}
	e.exec, e.hosts = m, hosts

	r := e.run("up")
	r.want(t, 0, "✓ VM          trellis-example.com · Ubuntu 24.04",
		"✓ Server      26 packages · 46 files",
		"✓ Composer    ran composer install --no-interaction",
		"✓ trellis-example.com is up at 192.168.105.4", "https://example.test")
	// up looked the VM up once: its plan didn't ask limactl again.
	for _, c := range m.calls {
		if strings.Contains(c, "--format") {
			t.Errorf("up's plan looked the VM up again: %s", c)
		}
	}
	// Composer runs after the apply (the VM has it then), in the VM, as web.
	if strings.Index(r.err, "Composer") < strings.Index(r.err, "Server") {
		t.Errorf("composer ran before the apply:\n%s", r.err)
	}
	// Git takes the mount, which is yours, as safe: Composer runs it.
	if len(m.composer) != 1 || !strings.HasPrefix(m.composer[0], "cd '/srv/www/example.com/current' && sudo -n -u web 'env' 'GIT_CONFIG_COUNT=1' 'GIT_CONFIG_KEY_0=safe.directory' 'GIT_CONFIG_VALUE_0=/srv/www/example.com/current' 'composer' 'install'") {
		t.Errorf("composer ran as %q", m.composer)
	}
	if _, err := os.Stat(filepath.Join(site, "vendor/autoload.php")); err != nil {
		t.Error("composer install didn't install into the site")
	}
	vm := m.vms["trellis-example.com"]
	if vm == nil || !vm.running || vm.mounts[0]["location"] != site || vm.mounts[0]["mountPoint"] != "/srv/www/example.com/current" {
		t.Fatalf("vm = %+v", vm)
	}
	b, _ := os.ReadFile(hosts)
	if !strings.Contains(string(b), "192.168.105.4 example.test mail.example.test\n") {
		t.Errorf("hosts:\n%s", b)
	}
	if e.host.Files["/srv/www/example.com/current/.env"] == nil {
		t.Error("development's .env isn't in the mounted site")
	}
	// Development's mail goes to Mailpit, at https://mail.example.test.
	if !strings.Contains(r.out, "https://mail.example.test   mail the sites send") {
		t.Errorf("up didn't say where mail goes:\n%s", r.out)
	}
	if u := e.host.Units["mailpit.service"]; u == nil || !u.Active || !u.Enabled {
		t.Errorf("mailpit.service = %+v", u)
	}
	if rc := e.host.Files["/etc/msmtprc"]; rc == nil || !strings.Contains(string(rc.Data), "port 1025") {
		t.Error("msmtp doesn't hand mail to Mailpit")
	}
	if bin := e.host.Files["/usr/local/bin/mailpit"]; bin == nil || !strings.Contains(string(bin.Data), "mailpit-linux-") {
		t.Error("mailpit wasn't taken out of its release archive")
	}
	// The development CA was made, trusted, and signed the site's
	// certificate.
	if !strings.Contains(r.err, "✓ HTTPS       browsers trust https:// in development") || len(e.trust.trusted) != 1 {
		t.Errorf("the CA wasn't trusted: %v\n%s", e.trust.trusted, r.err)
	}
	ca, err := devca.Load(filepath.Join(os.Getenv("TRELLIS_CONFIG_DIR"), "ca"))
	if err != nil || ca == nil {
		t.Fatalf("no development CA: %v", err)
	}
	crt := e.host.Files["/etc/nginx/ssl/example.com.crt"]
	if crt == nil {
		t.Fatal("no certificate for example.com")
	}
	block, _ := pem.Decode(crt.Data)
	leaf, err := x509.ParseCertificate(block.Bytes)
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "example.test", CurrentTime: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Errorf("example.com's certificate isn't the CA's: %v", err)
	}

	// Again: nothing to do, and no sudo.
	sudos := m.sudos
	r = e.run("up")
	r.want(t, 0, "is up at 192.168.105.4")
	if strings.Contains(r.out, "Applied") || m.sudos != sudos || len(m.composer) != 1 || r.err != "" {
		t.Errorf("a second up did something:\n%s%s", r.out, r.err)
	}
	// Development's commands reach the VM without --lima.
	e.run("plan", "development").want(t, 0, "development · trellis-example.com · generation 1 → 2", "no changes", "No changes")
	e.run("deploy", "development").want(t, 1, "development serves the sites from your files")

	e.run("down").want(t, 0, "Stopped trellis-example.com.")
	e.run("down").want(t, 0, "trellis-example.com isn't running.")
	e.run("down", "--delete").want(t, 3, "Delete the development VM trellis-example.com, with its database?")
	e.run("down", "--delete", "--yes").want(t, 0, "Deleted trellis-example.com.")
	if b, _ := os.ReadFile(hosts); string(b) != "127.0.0.1 localhost\n" {
		t.Errorf("hosts after delete:\n%s", b)
	}
	e.run("down").want(t, 0, "There's no development VM (trellis-example.com).")

	// When composer install fails, up says so, and the next up tries again.
	if err := os.RemoveAll(filepath.Join(site, "vendor")); err != nil {
		t.Fatal(err)
	}
	m.composerFails = true
	e.run("up").want(t, 1, "example.com: composer install --no-interaction failed in the VM",
		"trellis exec development example.com -- composer install --no-interaction")
	m.composerFails = false
	e.run("up").want(t, 0, "✓ Composer", "is up at")
}

func yamlUnmarshal(b []byte, v any) error { return yaml.Unmarshal(b, v) }
