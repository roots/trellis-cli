// Package remote invokes a core/v1 agent binary over SSH or local exec.
// It is app-agnostic and parameterized by a state.Paths namespace.
package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// Exec executes a local process (test seam).
type Exec interface {
	Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error
}

// OSExec runs local commands via os/exec.
type OSExec struct{}

func (OSExec) Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if _, file := stdin.(*os.File); file || stdin == nil {
		cmd.Stdin = stdin
	} else {
		w, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		go func() {
			_, _ = io.Copy(w, stdin)
			_ = w.Close()
		}()
	}
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

// Target is a resolved SSH destination.
type Target struct {
	Host  string
	Port  int
	User  string
	RunAs string // if set, run agent as this unprivileged user
	node  *node
}

type node struct {
	arch   string
	access string
	os     string
	memory uint64
	agents map[string]bool
}

func (t Target) OS() string {
	if t.node == nil {
		return ""
	}
	return t.node.os
}

func (t Target) Memory() uint64 {
	if t.node == nil {
		return 0
	}
	return t.node.memory
}

func (t Target) String() string { return t.User + "@" + t.Host }

// Binary is a content-addressed Linux agent executable.
type Binary struct {
	SHA256  string
	Source  string
	Gzipped bool
	Data    []byte
}

// SSH invokes a core/v1 agent on remote hosts over multiplexed SSH.
type SSH struct {
	Paths       state.Paths
	Exec        Exec
	Options     []string
	ControlPath string
	Own         bool
	// UnprivilegedAgentDir is an optional fallback directory for unprivileged
	// RunAs users (for example "/home/app/.local/lib/<ns>").
	UnprivilegedAgentDir string
}

// NewSSH returns an SSH client for paths.
func NewSSH(paths state.Paths) *SSH {
	return &SSH{Paths: paths, Exec: OSExec{}}
}

// OwnConnection returns a copy using a dedicated SSH connection.
func (s *SSH) OwnConnection() *SSH {
	c := *s
	c.Own = true
	return &c
}

func (s *SSH) controlPath() string {
	if s.ControlPath != "" {
		return s.ControlPath
	}
	return "~/.ssh/" + s.Paths.Namespace + "-%C"
}

func (s *SSH) probeScript() string {
	globs := s.Paths.AgentDir + "/agent-*"
	if s.UnprivilegedAgentDir != "" {
		globs += " " + s.UnprivilegedAgentDir + "/agent-*"
	}
	return `uname -m; ` +
		`if [ "$(id -u)" = 0 ]; then echo root; elif sudo -n true 2>/dev/null; then echo nopasswd; else echo password; fi; ` +
		`(. /etc/os-release && echo "$ID-$VERSION_ID") 2>/dev/null || echo unknown; ` +
		`m=0; while read -r k v _; do [ "$k" = MemTotal: ] && m=$v; done </proc/meminfo; echo "$m"; ` +
		`for f in ` + globs + `; do [ -x "$f" ] && echo "$f"; done; true`
}

var loginAsRe = regexp.MustCompile(`Please login as the user "([^"]+)"`)

// LoginError describes a failed SSH login with an optional suggested user.
type LoginError struct {
	Host, User, As string
	Err            error
}

func (e *LoginError) Error() string {
	return fmt.Sprintf("cannot log in to %s as %s: %v", e.Host, e.User, e.Err)
}

func (e *LoginError) Unwrap() error { return e.Err }

// Argv returns the ssh argv to run remoteCmd on t.
func (s *SSH) Argv(t Target, remoteCmd string) []string {
	mux := []string{"-o", "ControlMaster=auto", "-o", "ControlPath=" + s.controlPath(), "-o", "ControlPersist=10m"}
	if s.Own {
		mux = []string{"-o", "ControlMaster=no", "-o", "ControlPath=none"}
	}
	argv := append([]string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10"}, mux...)
	argv = append(argv, "-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=3")
	for _, o := range s.Options {
		argv = append(argv, "-o", o)
	}
	if t.Port != 0 && t.Port != 22 {
		argv = append(argv, "-p", strconv.Itoa(t.Port))
	}
	return append(argv, t.User+"@"+t.Host, "--", remoteCmd)
}

// Run executes remoteCmd on t.
func (s *SSH) Run(ctx context.Context, t Target, remoteCmd string, stdin io.Reader, stdout io.Writer) error {
	var stderr bytes.Buffer
	if err := s.Exec.Run(ctx, s.Argv(t, remoteCmd), stdin, stdout, &stderr); err != nil {
		return fmt.Errorf("ssh %s: %w: %s", t, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (s *SSH) output(ctx context.Context, t Target, remoteCmd string) (string, error) {
	var out bytes.Buffer
	err := s.Run(ctx, t, remoteCmd, nil, &out)
	return strings.TrimSpace(out.String()), err
}

func (s *SSH) probe(ctx context.Context, t Target) (*node, error) {
	if t.node != nil {
		return t.node, nil
	}
	out, err := s.output(ctx, t, s.probeScript())
	if m := loginAsRe.FindStringSubmatch(out); m != nil {
		return nil, &LoginError{Host: t.Host, User: t.User, As: m[1], Err: fmt.Errorf("server requires login as %s", m[1])}
	}
	if err != nil {
		return nil, err
	}
	lines := strings.Split(out, "\n")
	if len(lines) < 4 {
		return nil, fmt.Errorf("%s: unexpected probe output %q", t, out)
	}
	kb, _ := strconv.ParseUint(lines[3], 10, 64)
	n := &node{arch: lines[0], access: lines[1], os: lines[2], memory: kb << 10, agents: map[string]bool{}}
	for _, p := range lines[4:] {
		if p != "" {
			n.agents[p] = true
		}
	}
	return n, nil
}

// Connect logs into host as user and probes the node.
func (s *SSH) Connect(ctx context.Context, host string, port int, user string) (Target, error) {
	t := Target{Host: host, Port: port, User: user}
	n, err := s.probe(ctx, t)
	if err != nil {
		var le *LoginError
		if !errors.As(err, &le) {
			le = &LoginError{Host: host, User: user, Err: err}
		}
		return Target{}, le
	}
	t.node = n
	return t, nil
}

// Arch returns the canonical core/v1 architecture ("amd64" or "arm64").
func (s *SSH) Arch(ctx context.Context, t Target) (string, error) {
	n, err := s.probe(ctx, t)
	if err != nil {
		return "", err
	}
	switch n.arch {
	case "x86_64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	}
	return "", fmt.Errorf("%s: unsupported architecture %q", t, n.arch)
}

// RemotePath returns the content-addressed agent path under s.Paths.AgentDir.
func (s *SSH) RemotePath(b Binary) string {
	return s.Paths.AgentDir + "/agent-" + b.SHA256[:16]
}

func (s *SSH) agentPath(t Target, n *node, b Binary) string {
	p := s.RemotePath(b)
	if t.RunAs == "" || n.agents[p] || s.UnprivilegedAgentDir == "" {
		return p
	}
	return s.UnprivilegedAgentDir + "/agent-" + b.SHA256[:16]
}

// EnsureAgent uploads b to t unless the content-addressed path already exists.
func (s *SSH) EnsureAgent(ctx context.Context, t Target, b Binary) error {
	n, err := s.probe(ctx, t)
	if err != nil {
		return err
	}
	p := s.agentPath(t, n, b)
	if n.agents[p] {
		return nil
	}
	recv := "cat"
	if b.Gzipped {
		recv = "gzip -dc"
	}
	script := fmt.Sprintf(`set -e; t=$(mktemp); trap 'rm -f "$t"' EXIT; %s > "$t"; echo "%s  $t" | sha256sum -c --quiet; install -D -m 0755 "$t" %[3]s.$$; mv -f %[3]s.$$ %[3]s`,
		recv, b.SHA256, p)
	if err := s.Run(ctx, t, sudoPrefix(t)+"sh -c "+shellQuote(script), bytes.NewReader(b.Data), io.Discard); err != nil {
		return err
	}
	n.agents[p] = true
	return nil
}

// Call invokes the core/v1 agent with req and passes each NDJSON message to onMsg.
// An error message is returned as *agent.WireError.
func (s *SSH) Call(ctx context.Context, t Target, b Binary, req agent.Request, onMsg func(agent.Message)) error {
	return s.Stream(ctx, t, b, req, nil, nil, onMsg)
}

// Stream is Call with optional raw stdin payload after req and optional
// streaming callback invoked when the agent sends {"type":"data"}.
func (s *SSH) Stream(ctx context.Context, t Target, b Binary, req agent.Request, afterReq io.Reader, onData func(r *bufio.Reader) error, onMsg func(agent.Message)) error {
	n, err := s.probe(ctx, t)
	if err != nil {
		return err
	}
	reqBytes, err := json.Marshal(req)
	if err != nil {
		return err
	}
	reqBytes = append(reqBytes, '\n')
	var stdin io.Reader = bytes.NewReader(reqBytes)
	if afterReq != nil {
		stdin = io.MultiReader(stdin, afterReq)
	}

	pr, pw := io.Pipe()
	var wireErr error
	done := make(chan error, 1)
	go func() {
		br := bufio.NewReaderSize(pr, 64<<10)
		var readErr error
		for {
			line, err := br.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				var msg agent.Message
				if uerr := json.Unmarshal(line, &msg); uerr != nil {
					readErr = fmt.Errorf("decode agent message: %w", uerr)
					break
				}
				switch msg.Type {
				case "error":
					wireErr = &agent.WireError{Code: msg.Code, Message: msg.Error, Hint: msg.Hint}
				case "data":
					if onData != nil {
						if derr := onData(br); derr != nil {
							readErr = derr
							break
						}
					}
				default:
					if onMsg != nil {
						onMsg(msg)
					}
				}
				if readErr != nil {
					break
				}
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				readErr = err
				break
			}
		}
		_, _ = io.Copy(io.Discard, br)
		_ = pr.Close()
		done <- readErr
	}()

	runErr := s.Run(ctx, t, sudoPrefix(t)+shellQuote(s.agentPath(t, n, b)), stdin, pw)
	_ = pw.Close()
	readErr := <-done
	if wireErr != nil {
		return wireErr
	}
	if readErr != nil {
		return readErr
	}
	return runErr
}

// HostKeyChecking returns the SSH StrictHostKeyChecking option for CI vs
// interactive sessions.
func HostKeyChecking(ci bool) string {
	if ci {
		return "StrictHostKeyChecking=yes"
	}
	return "StrictHostKeyChecking=accept-new"
}

// CheckSudo verifies t's login user is root or has passwordless sudo.
func (s *SSH) CheckSudo(ctx context.Context, t Target) error {
	n, err := s.probe(ctx, t)
	if err != nil {
		return err
	}
	if n.access == "password" {
		return fmt.Errorf("%s: sudo needs a password; connect as root, or as a user with passwordless sudo", t)
	}
	return nil
}

const bootIDScript = `cat /proc/sys/kernel/random/boot_id; timeout 120 systemctl is-system-running --wait 2>/dev/null; true`

// BootID reads the current boot ID and waits up to 2 minutes for systemd to
// finish booting.
func (s *SSH) BootID(ctx context.Context, t Target) (id, sysState string, err error) {
	out, err := s.OwnConnection().output(ctx, t, bootIDScript)
	if err != nil {
		return "", "", err
	}
	id, sysState, _ = strings.Cut(out, "\n")
	return strings.TrimSpace(id), strings.TrimSpace(sysState), nil
}

const hostKeysScript = `for f in /etc/ssh/ssh_host_ed25519_key.pub /etc/ssh/ssh_host_ecdsa_key.pub /etc/ssh/ssh_host_rsa_key.pub; do [ -r "$f" ] && cat "$f"; done; true`

// HostKeys reads t's SSH host public keys.
func (s *SSH) HostKeys(ctx context.Context, t Target) ([]string, error) {
	out, err := s.output(ctx, t, hostKeysScript)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			keys = append(keys, l)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%s has no host keys in /etc/ssh", t)
	}
	return keys, nil
}

// CloseShared closes any shared ControlMaster connection to t.
func (s *SSH) CloseShared(ctx context.Context, t Target) {
	if s.Own {
		return
	}
	argv := []string{"ssh", "-o", "ControlPath=" + s.controlPath(), "-O", "exit"}
	if t.Port != 0 && t.Port != 22 {
		argv = append(argv, "-p", strconv.Itoa(t.Port))
	}
	_ = s.Exec.Run(ctx, append(argv, t.User+"@"+t.Host), nil, io.Discard, io.Discard)
}

// SudoPrefix returns the command prefix to run as root or t.RunAs.
func SudoPrefix(t Target) string { return sudoPrefix(t) }

// ShellQuote quotes s for POSIX /bin/sh.
func ShellQuote(s string) string { return shellQuote(s) }

func sudoPrefix(t Target) string {
	switch {
	case t.RunAs != "" && t.RunAs == t.User:
		return ""
	case t.RunAs != "" && t.User == "root":
		return "runuser -u " + t.RunAs + " -- "
	case t.User == "root":
		return ""
	}
	p := "sudo -n "
	if t.RunAs != "" {
		p += "-u " + t.RunAs + " "
	}
	return p
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'" }
