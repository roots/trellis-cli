// Package remote is Layer 3's Trellis SSH/session wrapper over
// internal/core/remote, adding embedded trellis-agent lookup, artifact upload,
// interactive shells, port forwarding, and Lima helpers.
package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/agentbin"
	"github.com/roots/trellis-cli/v2/internal/content"
	"github.com/roots/trellis-cli/v2/internal/core/agent"
	coreremote "github.com/roots/trellis-cli/v2/internal/core/remote"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

var trellisPaths = state.MustPaths("trellis")

const webAgentDir = "/home/web/.local/lib/trellis"

type (
	Exec   = coreremote.Exec
	OSExec = coreremote.OSExec
	Target = coreremote.Target
	Binary = coreremote.Binary
)

// RemotePath returns the content-addressed agent path under /usr/local/lib/trellis.
func RemotePath(b Binary) string { return trellisPaths.AgentDir + "/agent-" + b.SHA256[:16] }

// HostKeyChecking returns StrictHostKeyChecking for CI vs interactive runs.
func HostKeyChecking(ci bool) string { return coreremote.HostKeyChecking(ci) }

// LoginError wraps a failed SSH login with Trellis-specific hints.
type LoginError struct {
	Host, User string
	As         string
	Err        error
}

func (e *LoginError) Error() string {
	return fmt.Sprintf("can't log in to %s as %s:\n%v", e.Host, e.User, e.Err)
}

func (e *LoginError) Unwrap() error { return e.Err }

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

// FindBinary locates the linux trellis-agent binary for arch.
func FindBinary(explicit, arch string) (Binary, error) {
	p := explicit
	if p == "" {
		if dir := os.Getenv("TRELLIS_AGENT_DIR"); dir != "" {
			p = filepath.Join(dir, agentbin.Name(arch))
		}
	}
	if p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return Binary{}, err
		}
		sum := sha256.Sum256(b)
		return Binary{SHA256: hex.EncodeToString(sum[:]), Source: p, Data: b}, nil
	}
	if a, ok := agentbin.Get(arch); ok {
		return Binary{SHA256: a.SHA256, Source: "embedded", Gzipped: true, Data: a.Gzip}, nil
	}
	return Binary{}, fmt.Errorf("this trellis has no embedded linux/%s agent; build them with\n  go generate ./internal/agentbin\nand rebuild trellis, or set TRELLIS_AGENT_DIR to a directory holding trellis-agent-linux-%s", arch, arch)
}

// SSH wraps core/remote.SSH for the trellis namespace.
type SSH struct {
	Exec        Exec
	Options     []string
	ControlPath string
	Own         bool
}

func NewSSH() *SSH { return &SSH{Exec: OSExec{}} }

func (s *SSH) OwnConnection() *SSH {
	c := *s
	c.Own = true
	return &c
}

func (s *SSH) core() *coreremote.SSH {
	ex := s.Exec
	if ex == nil {
		ex = OSExec{}
	}
	return &coreremote.SSH{
		Paths:                trellisPaths,
		Exec:                 ex,
		Options:              s.Options,
		ControlPath:          s.ControlPath,
		Own:                  s.Own,
		UnprivilegedAgentDir: webAgentDir,
	}
}

func (s *SSH) Argv(t Target, remoteCmd string) []string { return s.core().Argv(t, remoteCmd) }

func (s *SSH) Run(ctx context.Context, t Target, remoteCmd string, stdin io.Reader, stdout io.Writer) error {
	return s.core().Run(ctx, t, remoteCmd, stdin, stdout)
}

func (s *SSH) Connect(ctx context.Context, host string, port int, user string) (Target, error) {
	t, err := s.core().Connect(ctx, host, port, user)
	if err != nil {
		var cle *coreremote.LoginError
		if errors.As(err, &cle) {
			return Target{}, &LoginError{Host: cle.Host, User: cle.User, As: cle.As, Err: cle.Err}
		}
		return Target{}, &LoginError{Host: host, User: user, Err: err}
	}
	return t, nil
}

func (s *SSH) CloseShared(ctx context.Context, t Target) { s.core().CloseShared(ctx, t) }

func (s *SSH) BootID(ctx context.Context, t Target) (string, string, error) {
	return s.core().BootID(ctx, t)
}

func (s *SSH) HostKeys(ctx context.Context, t Target) ([]string, error) {
	return s.core().HostKeys(ctx, t)
}

func (s *SSH) Arch(ctx context.Context, t Target) (string, error) { return s.core().Arch(ctx, t) }

func (s *SSH) CheckSudo(ctx context.Context, t Target) error { return s.core().CheckSudo(ctx, t) }

func (s *SSH) EnsureAgent(ctx context.Context, t Target, b Binary) error {
	return s.core().EnsureAgent(ctx, t, b)
}

func (s *SSH) Call(ctx context.Context, t Target, b Binary, req agent.Request, onMsg func(agent.Message)) error {
	req.Protocol = agent.Protocol
	return s.core().Call(ctx, t, b, req, onMsg)
}

// Stream runs a streaming content mode (export/import) using Layer 3's
// content chunk framing over core/remote.SSH.Stream.
func (s *SSH) Stream(ctx context.Context, t Target, b Binary, req agent.Request, in io.Reader, out io.Writer, onMsg func(agent.Message)) error {
	req.Protocol = agent.Protocol
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	answered := make(chan struct{})
	var afterReq io.Reader
	if in != nil {
		afterReq = io.MultiReader(content.Chunks(in), waitFor(answered))
	}
	var onData func(*bufio.Reader) error
	if out != nil {
		onData = func(r *bufio.Reader) error {
			if _, err := io.Copy(out, &content.ChunkReader{R: r}); err != nil {
				cancel()
				return err
			}
			return nil
		}
	}
	err := s.core().Stream(ctx, t, b, req, afterReq, onData, func(m agent.Message) {
		if m.Type == "result" {
			select {
			case <-answered:
			default:
				close(answered)
			}
		}
		if onMsg != nil {
			onMsg(m)
		}
	})
	select {
	case <-answered:
	default:
		close(answered)
	}
	return err
}

type waitFor <-chan struct{}

func (c waitFor) Read([]byte) (int, error) {
	<-c
	return 0, io.EOF
}

// Upload copies data to path on t unless a file already exists there.
func (s *SSH) Upload(ctx context.Context, t Target, data []byte, sha256hex, p string) error {
	if err := s.Run(ctx, t, coreremote.SudoPrefix(t)+"test -f "+coreremote.ShellQuote(p), nil, io.Discard); err == nil {
		return nil
	}
	script := fmt.Sprintf(`set -e; d=$(dirname %[1]s); mkdir -p "$d"; f=$(mktemp "$d/.upload-XXXXXX"); trap 'rm -f "$f"' EXIT; cat > "$f"; echo "%[2]s  $f" | sha256sum -c --quiet; chmod 0644 "$f"; mv "$f" %[1]s`,
		coreremote.ShellQuote(p), sha256hex)
	return s.Run(ctx, t, coreremote.SudoPrefix(t)+"sh -c "+coreremote.ShellQuote(script), bytes.NewReader(data), io.Discard)
}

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
	return s.core().Exec.Run(ctx, argv, nil, io.Discard, stderr)
}

func (s *SSH) Shell(ctx context.Context, t Target, argv []string, tty bool, stdin io.Reader, stdout, stderr io.Writer) error {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = coreremote.ShellQuote(a)
	}
	full := s.Argv(t, strings.Join(quoted, " "))
	if len(argv) == 0 {
		full = full[:len(full)-2]
	}
	if tty {
		i := slices.Index(full, t.User+"@"+t.Host)
		full = append(full[:i:i], append([]string{"-t"}, full[i:]...)...)
	}
	return s.core().Exec.Run(ctx, full, stdin, stdout, stderr)
}

func (s *SSH) Interactive(ctx context.Context, t Target, dir string, argv []string, tty bool, stdin io.Reader, stdout, stderr io.Writer) error {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = coreremote.ShellQuote(a)
	}
	remoteCmd := "cd " + coreremote.ShellQuote(dir) + " && " + coreremote.SudoPrefix(t) + strings.Join(quoted, " ")
	full := s.Argv(t, remoteCmd)
	if tty {
		i := len(full) - 3
		full = append(full[:i:i], append([]string{"-t"}, full[i:]...)...)
	}
	return s.core().Exec.Run(ctx, full, stdin, stdout, stderr)
}
