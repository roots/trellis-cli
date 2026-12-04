// Package remotetest fakes SSH for tests: commands go to an in-process
// agent and a fake host, so the real client, protocol and agent run without
// a network or VM.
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

	"github.com/roots/trellis-cli/v2/internal/agent"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/remote"
)

// New is a FakeSSH for h that lets users log in.
func New(h *hosttest.Fake, users ...string) *FakeSSH {
	f := &FakeSSH{Host: h, Users: map[string]bool{}, Installed: map[string]bool{}}
	for _, u := range users {
		f.Users[u] = true
	}
	return f
}

// FakeSSH simulates `ssh user@host -- <remote>` by dispatching on the
// remote command, running the agent in-process against a fake host. This
// exercises the real client, protocol and agent without a network or VM.
type FakeSSH struct {
	mu        sync.Mutex
	Host      *hosttest.Fake
	Hosts     map[string]*hosttest.Fake // by address; falls back to host
	Users     map[string]bool           // users allowed to log in
	Installed map[string]bool
	Uploads   int
	Calls     []string
	// passwordSudo makes sudo ask non-root users for a password (which
	// Trellis never sends), so sudo -n fails.
	PasswordSudo bool
	// unknownHostKey fails every login as ssh does under
	// StrictHostKeyChecking=yes without a known_hosts entry.
	UnknownHostKey bool
	AgentUsers     []string // who each agent run ran as
	// HostKeys are the server's public host keys (default: one ed25519
	// key).
	HostKeys []string
	// LoginAs makes root's logins print who to log in as instead, as cloud
	// images that keep root out do.
	LoginAs string
}

// HostKey is the fake server's default host key.
const HostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEwZhI0EmGr2wBd8Ad6nh4EbBYfGv8Unl0/bcy4oWJ6Z root@server"

var (
	agentPathRe    = regexp.MustCompile(`(/usr/local/lib/trellis|/home/web/\.local/lib/trellis)/agent-[0-9a-f]+`)
	artifactPathRe = regexp.MustCompile(`/home/web/\.cache/trellis/[0-9a-f]+\.tar\.gz`)
)

func (f *FakeSSH) Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if i := slices.Index(argv, "-O"); i >= 0 { // ssh -O exit: close a shared connection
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
	// Run as web: from root, or through sudo -u.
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
	case strings.HasPrefix(cmd, "uname -m; "): // the connect probe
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
			if f := strings.Fields(string(b)); len(f) > 1 && f[0] == "MemTotal:" {
				memory = f[1]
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
		return agent.Serve(ctx, h, nil, stdin, stdout)
	}
	return errors.New("unexpected command " + cmd)
}

// Binary is a stand-in agent binary (the agent runs in-process).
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
