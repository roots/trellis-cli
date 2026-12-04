// Package remote runs the agent on a node over SSH.
//
// All SSH invocations share one multiplexed connection (ControlMaster), so
// a run costs one TCP+auth handshake. The agent (a separate, small binary
// embedded in trellis-cli) is uploaded compressed to a content-addressed
// path once and reused until it changes.
package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/agent"
	"github.com/roots/trellis-cli/v2/internal/agentbin"
)

// Exec runs a local process. It is the seam tests replace.
type Exec interface {
	Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error
}

// OSExec runs processes with os/exec.
type OSExec struct{}

func (OSExec) Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if _, file := stdin.(*os.File); file || stdin == nil {
		cmd.Stdin = stdin
	} else {
		// Not cmd.Stdin: Wait waits for what's read from it, which may
		// still be waiting (for an answer, for a database) when ssh ends.
		w, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		go func() {
			_, _ = io.Copy(w, stdin)
			_ = w.Close()
		}()
	}
	// An ssh that shares a connection (ControlMaster) hands its output to
	// the shared connection's process, which keeps it open after ssh is
	// stopped (Ctrl-C): don't wait for that output for long.
	cmd.WaitDelay = time.Second
	return cmd.Run()
}

// Target is a resolved SSH destination.
type Target struct {
	Host string
	Port int
	User string
	// RunAs runs commands as this user instead of root (deploys run as
	// web): directly when logged in as it, otherwise through sudo -u.
	RunAs string
	// node is what Connect's probe learned, so the steps after it don't
	// each need a round trip.
	node *node
}

// node is what one round trip learns about a server.
type node struct {
	arch   string          // uname -m
	access string          // how the user gets root: root, nopasswd or password
	os     string          // <ID>-<VERSION_ID> from /etc/os-release (ubuntu-24.04)
	memory uint64          // MemTotal, in bytes
	agents map[string]bool // installed agent paths
}

// OS is the server's operating system as /etc/os-release names it
// (<ID>-<VERSION_ID>: ubuntu-24.04), once connected.
func (t Target) OS() string {
	if t.node == nil {
		return ""
	}
	return t.node.os
}

// Memory is the server's total memory in bytes, once connected.
func (t Target) Memory() uint64 {
	if t.node == nil {
		return 0
	}
	return t.node.memory
}

// Agent directories: the one apply installs into (root-owned), and web's
// own for deploys from a trellis-cli whose agent isn't installed yet.
const (
	systemAgentDir = "/usr/local/lib/trellis"
	webAgentDir    = "/home/web/.local/lib/trellis"
)

// probeScript reports, one per line: the architecture, how the login user
// gets root, the OS, total memory in kB, and the installed agents. It
// always succeeds once logged in.
const probeScript = `uname -m; ` +
	`if [ "$(id -u)" = 0 ]; then echo root; elif sudo -n true 2>/dev/null; then echo nopasswd; else echo password; fi; ` +
	`(. /etc/os-release && echo "$ID-$VERSION_ID") 2>/dev/null || echo unknown; ` +
	`m=0; while read -r k v _; do [ "$k" = MemTotal: ] && m=$v; done </proc/meminfo; echo "$m"; ` +
	`for f in ` + systemAgentDir + `/agent-* ` + webAgentDir + `/agent-*; do [ -x "$f" ] && echo "$f"; done; true`

// loginAs is how cloud images that keep root out say who to log in as
// instead: root's authorized_keys runs a command printing it.
var loginAs = regexp.MustCompile(`Please login as the user "([^"]+)"`)

func (s *SSH) probe(ctx context.Context, t Target) (*node, error) {
	if t.node != nil {
		return t.node, nil
	}
	out, err := s.output(ctx, t, probeScript)
	if m := loginAs.FindStringSubmatch(out); m != nil {
		return nil, &LoginError{Host: t.Host, User: t.User, As: m[1], Err: fmt.Errorf("the server says to log in as %s", m[1])}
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
		n.agents[p] = true
	}
	return n, nil
}

func (t Target) String() string { return t.User + "@" + t.Host }

// SSH builds and runs ssh commands.
type SSH struct {
	Exec    Exec
	Options []string // extra -o options
	// ControlPath is where shared connections' sockets go (default
	// ~/.ssh/trellis-%C).
	ControlPath string
	// Own gives each command a connection of its own instead of the
	// shared one: for commands that run until stopped (logs -f), whose
	// end a shared connection doesn't reliably pass on to the server.
	Own bool
}

// OwnConnection is s, with a connection of its own per command.
func (s *SSH) OwnConnection() *SSH {
	c := *s
	c.Own = true
	return &c
}

func NewSSH() *SSH { return &SSH{Exec: OSExec{}} }

// Argv returns the ssh command for running remote on t.
//
// Commands share one connection per server and user (ControlMaster), kept
// open for 10 minutes after the last one: a new connection costs a
// handshake, a quarter of a second to a local VM and more over the
// internet, and people run commands minutes apart. Keepalives drop a
// connection whose server went away (a hard reboot) within 30 seconds; ssh
// opens a new one when the old one is gone.
func (s *SSH) Argv(t Target, remote string) []string {
	control := s.ControlPath
	if control == "" {
		control = "~/.ssh/trellis-%C"
	}
	mux := []string{"-o", "ControlMaster=auto", "-o", "ControlPath=" + control, "-o", "ControlPersist=10m"}
	if s.Own {
		mux = []string{"-o", "ControlMaster=no", "-o", "ControlPath=none"}
	}
	argv := append([]string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10"}, mux...)
	argv = append(argv,
		"-o", "ServerAliveInterval=10",
		"-o", "ServerAliveCountMax=3",
	)
	for _, o := range s.Options {
		argv = append(argv, "-o", o)
	}
	if t.Port != 0 && t.Port != 22 {
		argv = append(argv, "-p", strconv.Itoa(t.Port))
	}
	return append(argv, t.User+"@"+t.Host, "--", remote)
}

// Run executes remote on t.
func (s *SSH) Run(ctx context.Context, t Target, remote string, stdin io.Reader, stdout io.Writer) error {
	var stderr bytes.Buffer
	if err := s.Exec.Run(ctx, s.Argv(t, remote), stdin, stdout, &stderr); err != nil {
		return fmt.Errorf("ssh %s: %w: %s", t, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (s *SSH) output(ctx context.Context, t Target, remote string) (string, error) {
	var out bytes.Buffer
	err := s.Run(ctx, t, remote, nil, &out)
	return strings.TrimSpace(out.String()), err
}

// HostKeyChecking is the ssh option for unknown host keys. A person's
// first connection to a new server trusts its key (and checks it from then
// on); CI starts with an empty known_hosts every run, so there an unknown
// key is refused.
func HostKeyChecking(ci bool) string {
	if ci {
		return "StrictHostKeyChecking=yes"
	}
	return "StrictHostKeyChecking=accept-new"
}

// LoginError is a login that failed, with what to try.
type LoginError struct {
	Host, User string
	// As is the user the server said to log in as instead, if it did.
	As  string
	Err error
}

func (e *LoginError) Error() string {
	return fmt.Sprintf("can't log in to %s as %s:\n%v", e.Host, e.User, e.Err)
}

func (e *LoginError) Unwrap() error { return e.Err }

// Hint is what to try.
func (e *LoginError) Hint() string {
	switch {
	case e.As != "":
		return fmt.Sprintf("this server's image logs in as %s, not %s: run this once with --user %s, and the apply gives root the keys in access.admins", e.As, e.User, e.As)
	case strings.Contains(e.Err.Error(), "Host key verification failed"):
		return "ssh doesn't know the server's host key, or it changed. CI trusts only the keys in trellis/known_hosts, which `trellis ci github` adds; check a changed key against the server before trusting it"
	case e.User == "root":
		return "root logs in with a key from access.admins; on a fresh server, the key you gave the provider. If the image logs in as another user (ubuntu on AWS), run this once with --user <that user>"
	}
	return "check that " + e.User + " can log in with one of your SSH keys"
}

// Connect logs in to host as user and probes the node.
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

// CloseShared ends the shared connection to t, if there is one: before
// a reboot, which would leave it waiting on a server that's gone.
func (s *SSH) CloseShared(ctx context.Context, t Target) {
	if s.Own {
		return
	}
	control := s.ControlPath
	if control == "" {
		control = "~/.ssh/trellis-%C"
	}
	argv := []string{"ssh", "-o", "ControlPath=" + control, "-O", "exit"}
	if t.Port != 0 && t.Port != 22 {
		argv = append(argv, "-p", strconv.Itoa(t.Port))
	}
	_ = s.Exec.Run(ctx, append(argv, t.User+"@"+t.Host), nil, io.Discard, io.Discard)
}

// bootIDScript prints the ID of the server's current boot, then, once
// it's booted, the system's state (running, or degraded when a unit
// failed). It waits at most 2 minutes for a boot to finish.
const bootIDScript = `cat /proc/sys/kernel/random/boot_id; timeout 120 systemctl is-system-running --wait 2>/dev/null; true`

// BootID is the ID of t's current boot, over a connection of its own.
func (s *SSH) BootID(ctx context.Context, t Target) (id, state string, err error) {
	out, err := s.OwnConnection().output(ctx, t, bootIDScript)
	if err != nil {
		return "", "", err
	}
	id, state, _ = strings.Cut(out, "\n")
	return strings.TrimSpace(id), strings.TrimSpace(state), nil
}

// hostKeysScript prints the server's public host keys, the ones its sshd
// offers.
const hostKeysScript = `for f in /etc/ssh/ssh_host_ed25519_key.pub /etc/ssh/ssh_host_ecdsa_key.pub /etc/ssh/ssh_host_rsa_key.pub; do [ -r "$f" ] && cat "$f"; done; true`

// HostKeys reads t's public host keys over a connection, whose key ssh
// has checked (or trusted the first time): so they're the server's own, not
// whatever answers a scan.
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

// Arch returns the node's GOARCH.
func (s *SSH) Arch(ctx context.Context, t Target) (string, error) {
	n, err := s.probe(ctx, t)
	if err != nil {
		return "", err
	}
	out := n.arch
	switch out {
	case "x86_64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	}
	return "", fmt.Errorf("%s: unsupported architecture %q", t, out)
}

// Binary is an agent executable for one architecture.
type Binary struct {
	SHA256 string // of the uncompressed executable; its content address
	Source string // where it came from, for messages
	// Gzipped reports whether Data is gzip-compressed; the node then
	// decompresses it while receiving it.
	Gzipped bool
	Data    []byte
}

// RemotePath is the content-addressed location on the node.
func (b Binary) RemotePath() string { return systemAgentDir + "/agent-" + b.SHA256[:16] }

// agentPath is where t runs b from: the installed agent when there is one
// (web can run it too), else, for a deploy, web's own copy.
func agentPath(t Target, n *node, b Binary) string {
	p := b.RemotePath()
	if t.RunAs == "" || n.agents[p] {
		return p
	}
	return webAgentDir + "/agent-" + b.SHA256[:16]
}

// FindBinary returns the linux agent for arch: an explicit path, then
// $TRELLIS_AGENT_DIR/trellis-agent-linux-<arch>, then the agent embedded in
// this trellis-cli.
func FindBinary(explicit, arch string) (Binary, error) {
	path := explicit
	if path == "" {
		if dir := os.Getenv("TRELLIS_AGENT_DIR"); dir != "" {
			path = filepath.Join(dir, agentbin.Name(arch))
		}
	}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return Binary{}, err
		}
		sum := sha256.Sum256(b)
		return Binary{SHA256: hex.EncodeToString(sum[:]), Source: path, Data: b}, nil
	}
	if a, ok := agentbin.Get(arch); ok {
		return Binary{SHA256: a.SHA256, Source: "embedded", Gzipped: true, Data: a.Gzip}, nil
	}
	return Binary{}, fmt.Errorf("this trellis has no embedded linux/%s agent; build them with\n  go generate ./internal/agentbin\nand rebuild trellis, or set TRELLIS_AGENT_DIR to a directory holding trellis-agent-linux-%s", arch, arch)
}

// CheckSudo makes sure t's user can get root: it is root, or has
// passwordless sudo.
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

// sudo is the prefix that runs a command as root, or as t.RunAs.
func sudo(t Target) string {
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

// EnsureAgent uploads b unless the node already has it.
func (s *SSH) EnsureAgent(ctx context.Context, t Target, b Binary) error {
	n, err := s.probe(ctx, t)
	if err != nil {
		return err
	}
	p := agentPath(t, n, b)
	if n.agents[p] {
		return nil
	}
	recv := "cat"
	if b.Gzipped {
		recv = "gzip -dc"
	}
	script := fmt.Sprintf(`set -e; t=$(mktemp); trap 'rm -f "$t"' EXIT; %s > "$t"; echo "%s  $t" | sha256sum -c --quiet; install -D -m 0755 "$t" %[3]s.$$; mv -f %[3]s.$$ %[3]s`,
		recv, b.SHA256, p)
	if err := s.Run(ctx, t, sudo(t)+"sh -c "+shellQuote(script), bytes.NewReader(b.Data), io.Discard); err != nil {
		return err
	}
	n.agents[p] = true
	return nil
}

// Call runs the agent with req and passes each streamed message to onMsg.
// A message of type "error" is returned as an error.
func (s *SSH) Call(ctx context.Context, t Target, b Binary, req agent.Request, onMsg func(agent.Message)) error {
	return s.Stream(ctx, t, b, req, nil, nil, onMsg)
}

// Stream is Call with a database: in, if set, is sent after the request,
// and what an export sends is written to out. Both are whole only if
// Stream returns no error.
func (s *SSH) Stream(ctx context.Context, t Target, b Binary, req agent.Request, in io.Reader, out io.Writer, onMsg func(agent.Message)) error {
	req.Protocol = agent.Protocol
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	n, err := s.probe(ctx, t)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stdin io.Reader = bytes.NewReader(append(body, '\n'))
	answered := make(chan struct{})
	if in != nil {
		// The connection stays open until the agent answers: closing it
		// (Ctrl-C) tells it to stop.
		stdin = io.MultiReader(stdin, agent.Chunks(in), waitFor(answered))
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	var agentErr error
	go func() {
		defer close(answered)
		r := bufio.NewReaderSize(pr, 64<<10)
		for {
			line, err := r.ReadBytes('\n')
			var m agent.Message
			// Stray output (e.g. motd) is tolerated.
			if json.Unmarshal(line, &m) == nil {
				if m.Type == "error" {
					agentErr = errors.New(m.Error)
				}
				if m.Type == "data" && out != nil {
					if _, err := io.Copy(out, &agent.ChunkReader{R: r}); err != nil {
						cancel() // nobody takes the rest
						_, _ = io.Copy(io.Discard, pr)
						done <- err
						return
					}
				} else {
					onMsg(m)
				}
			}
			if err == io.EOF {
				err = nil
				done <- err
				return
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()
	runErr := s.Run(ctx, t, sudo(t)+agentPath(t, n, b), stdin, pw)
	_ = pw.Close()
	readErr := <-done
	if agentErr != nil {
		return agentErr
	}
	if readErr != nil {
		return readErr
	}
	return runErr
}

// waitFor is a reader that ends, with nothing, when c closes.
type waitFor <-chan struct{}

func (c waitFor) Read([]byte) (int, error) {
	<-c
	return 0, io.EOF
}

// Upload copies data to path on t unless a file is already there. Paths are
// content-addressed (they contain data's sha256), so an existing file is
// the same file. The upload is verified and moved into place atomically.
func (s *SSH) Upload(ctx context.Context, t Target, data []byte, sha256hex, path string) error {
	if err := s.Run(ctx, t, sudo(t)+"test -f "+shellQuote(path), nil, io.Discard); err == nil {
		return nil
	}
	script := fmt.Sprintf(`set -e; d=$(dirname %[1]s); mkdir -p "$d"; f=$(mktemp "$d/.upload-XXXXXX"); trap 'rm -f "$f"' EXIT; cat > "$f"; echo "%[2]s  $f" | sha256sum -c --quiet; chmod 0644 "$f"; mv "$f" %[1]s`,
		shellQuote(path), sha256hex)
	return s.Run(ctx, t, sudo(t)+"sh -c "+shellQuote(script), bytes.NewReader(data), io.Discard)
}

// Forward holds a port forward from local (an address on this machine)
// to remote (an address, or a socket path, as t's server sees it) until
// ctx ends or ssh exits. It has a connection of its own, not the shared
// one: a forward a shared connection holds would outlive the command.
func (s *SSH) Forward(ctx context.Context, t Target, local, remote string, stderr io.Writer) error {
	argv := []string{"ssh", "-N",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ServerAliveInterval=10",
		"-o", "ServerAliveCountMax=3",
	}
	for _, o := range s.Options {
		argv = append(argv, "-o", o)
	}
	if t.Port != 0 && t.Port != 22 {
		argv = append(argv, "-p", strconv.Itoa(t.Port))
	}
	argv = append(argv, "-L", local+":"+remote, t.User+"@"+t.Host)
	return s.Exec.Run(ctx, argv, nil, io.Discard, stderr)
}

// Shell logs in to t for a person: a login shell, or argv when given, with
// a terminal (-t) when tty. Nothing is prefixed: argv says what to become
// (sudo -i, sudo -iu web).
func (s *SSH) Shell(ctx context.Context, t Target, argv []string, tty bool, stdin io.Reader, stdout, stderr io.Writer) error {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = shellQuote(a)
	}
	full := s.Argv(t, strings.Join(quoted, " "))
	if len(argv) == 0 {
		full = full[:len(full)-2] // no command: the user's login shell
	}
	if tty {
		i := slices.Index(full, t.User+"@"+t.Host)
		full = append(full[:i:i], append([]string{"-t"}, full[i:]...)...)
	}
	return s.Exec.Run(ctx, full, stdin, stdout, stderr)
}

// Interactive runs argv in dir on t, as t.RunAs (or root), with the given
// streams: a terminal (-t) when tty, for commands people use directly.
func (s *SSH) Interactive(ctx context.Context, t Target, dir string, argv []string, tty bool, stdin io.Reader, stdout, stderr io.Writer) error {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = shellQuote(a)
	}
	remote := "cd " + shellQuote(dir) + " && " + sudo(t) + strings.Join(quoted, " ")
	full := s.Argv(t, remote)
	if tty {
		// -t goes before the destination, which Argv puts last but two.
		i := len(full) - 3
		full = append(full[:i:i], append([]string{"-t"}, full[i:]...)...)
	}
	return s.Exec.Run(ctx, full, stdin, stdout, stderr)
}
