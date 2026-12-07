// Package remotetest fakes SSH for Layer 3 tests by running the real
// core/v1 agent Server (wired with Trellis's providers and extension modes)
// in-process against a trellistest.Fake host.
package remotetest

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/content"
	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/state"
	"github.com/roots/trellis-cli/v2/internal/overlay/modules"
	"github.com/roots/trellis-cli/v2/internal/providers/acme"
	"github.com/roots/trellis-cli/v2/internal/providers/mariadb"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/trellistest"
)

func New(h *trellistest.Fake, users ...string) *FakeSSH {
	f := &FakeSSH{Host: h, Users: map[string]bool{}, Installed: map[string]bool{}}
	for _, u := range users {
		f.Users[u] = true
	}
	return f
}

type FakeSSH struct {
	mu             sync.Mutex
	Host           *trellistest.Fake
	Hosts          map[string]*trellistest.Fake
	Users          map[string]bool
	Installed      map[string]bool
	Uploads        int
	Calls          []string
	PasswordSudo   bool
	UnknownHostKey bool
	AgentUsers     []string
	HostKeys       []string
	LoginAs        string
}

const HostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEwZhI0EmGr2wBd8Ad6nh4EbBYfGv8Unl0/bcy4oWJ6Z root@server"

var (
	agentPathRe    = regexp.MustCompile(`(/usr/local/lib/trellis|/home/web/\.local/lib/trellis)/agent-[0-9a-f]+`)
	artifactPathRe = regexp.MustCompile(`/home/web/\.cache/trellis/[0-9a-f]+\.tar\.gz`)
)

func newAgentServer() *agent.Server {
	paths := state.MustPaths("trellis")
	reg := engine.NewRegistry(acme.NewProvider(), mariadb.NewProvider())
	return agent.NewServer(paths, reg,
		agent.WithMode(modules.UpgradeMode()),
		agent.WithMode(modules.RebootMode()),
		agent.WithMode(release.DeployMode()),
		agent.WithMode(release.RollbackMode()),
		agent.WithStatusProbe(release.StatusProbe("/srv/www")),
		agent.WithMode(content.ExportMode()),
		agent.WithMode(content.ImportMode()),
		agent.WithMode(content.UndoMode()),
		agent.WithLocker(func(agent.LockSpec) (func(), error) { return func() {}, nil }),
	)
}

func (f *FakeSSH) Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if i := slices.Index(argv, "-O"); i >= 0 {
		f.mu.Lock()
		f.Calls = append(f.Calls, argv[len(argv)-1]+" -O "+argv[i+1])
		f.mu.Unlock()
		return nil
	}
	dest, cmd := argv[len(argv)-3], argv[len(argv)-1]
	user, addr, _ := strings.Cut(dest, "@")
	f.mu.Lock()
	f.Calls = append(f.Calls, dest+" "+cmd)
	h := f.Host
	if hh, ok := f.Hosts[addr]; ok {
		h = hh
	}
	f.mu.Unlock()
	if f.UnknownHostKey {
		_, _ = io.WriteString(stderr, "No ED25519 host key is known for "+addr+" and you have requested strict checking.\nHost key verification failed.")
		return errors.New("exit status 255")
	}
	if !f.Users[user] {
		_, _ = io.WriteString(stderr, "Permission denied (publickey).")
		return errors.New("exit status 255")
	}
	root, web := user == "root", user == "web"
	if c, ok := strings.CutPrefix(cmd, "runuser -u web -- "); ok && root {
		cmd, root, web = c, false, true
	}
	for _, p := range []string{"sudo -n -u web ", "sudo -n "} {
		c, ok := strings.CutPrefix(cmd, p)
		if !ok || web {
			continue
		}
		if !root && f.PasswordSudo {
			_, _ = io.WriteString(stderr, "sudo: a password is required")
			return errors.New("exit status 1")
		}
		if p == "sudo -n " {
			cmd, root = c, true
		} else {
			cmd, root, web = c, false, true
		}
		break
	}
	switch {
	case cmd == "true":
		return nil
	case strings.HasPrefix(cmd, "for f in /etc/ssh/ssh_host_"):
		keys := f.HostKeys
		if keys == nil {
			keys = []string{HostKey}
		}
		_, _ = io.WriteString(stdout, strings.Join(keys, "\n")+"\n")
		return nil
	case strings.HasPrefix(cmd, "uname -m; "):
		access := "root"
		if !root {
			access = "nopasswd"
			if f.PasswordSudo || web {
				access = "password"
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.LoginAs != "" && root {
			_, _ = io.WriteString(stdout, "Please login as the user \""+f.LoginAs+"\" rather than the user \"root\".\n\n")
			return errors.New("exit status 142")
		}
		osName, memory := "unknown", "0"
		if b, err := h.ReadFile("/etc/os-release"); err == nil {
			osName = engine.OSRelease(b)
		}
		if b, err := h.ReadFile("/proc/meminfo"); err == nil {
			if fl := strings.Fields(string(b)); len(fl) > 1 && fl[0] == "MemTotal:" {
				memory = fl[1]
			}
		}
		_, _ = io.WriteString(stdout, "x86_64\n"+access+"\n"+osName+"\n"+memory+"\n")
		for p := range f.Installed {
			if a, ok := strings.CutPrefix(p, addr); ok && agentPathRe.MatchString(a) {
				_, _ = io.WriteString(stdout, a+"\n")
			}
		}
		return nil
	case strings.HasPrefix(cmd, "cat /proc/sys/kernel/random/boot_id; "):
		b, err := h.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil {
			return err
		}
		_, _ = io.WriteString(stdout, strings.TrimSpace(string(b))+"\nrunning\n")
		return nil
	case strings.HasPrefix(cmd, "test -f "):
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.Installed[addr+strings.Trim(strings.TrimPrefix(cmd, "test -f "), "'")] {
			return nil
		}
		return errors.New("exit status 1")
	case strings.Contains(cmd, ".upload-XXXXXX"):
		if !web {
			return errors.New("artifacts are uploaded as web")
		}
		_, _ = io.Copy(io.Discard, stdin)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.Uploads++
		f.Installed[addr+artifactPathRe.FindString(cmd)] = true
		return nil
	case strings.HasPrefix(cmd, "test -x "):
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.Installed[addr+strings.TrimPrefix(cmd, "test -x ")] {
			return nil
		}
		return errors.New("exit status 1")
	case strings.Contains(cmd, "install -D -m 0755"):
		if !root && (!web || !strings.Contains(cmd, "/home/web/")) {
			return errors.New("install needs root")
		}
		_, _ = io.Copy(io.Discard, stdin)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.Uploads++
		f.Installed[addr+agentPathRe.FindString(cmd)] = true
		return nil
	case agentPathRe.MatchString(cmd):
		if !root && !web {
			return errors.New("agent must run as root or web")
		}
		f.mu.Lock()
		f.AgentUsers = append(f.AgentUsers, map[bool]string{true: "web", false: "root"}[web])
		f.mu.Unlock()
		return newAgentServer().Serve(ctx, h, stdin, stdout)
	}
	return errors.New("unexpected command " + cmd)
}

func Binary(t testing.TB) remote.Binary {
	t.Helper()
	p := filepath.Join(t.TempDir(), "trellis-agent-linux-amd64")
	if err := os.WriteFile(p, []byte("agent binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := remote.FindBinary(p, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	return b
}
