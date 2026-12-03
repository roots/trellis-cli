package sshkey

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/roots/trellis-cli/v2/internal/access"
)

func newKey(t *testing.T, comment string) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(p))) + " " + comment
}

// fakeSSH answers ssh -G and ssh-add -L.
type fakeSSH struct {
	config string // ssh -G output ("" fails, as an unparsable config does)
	agent  string // ssh-add -L output
	argv   [][]string
}

func (f *fakeSSH) Run(_ context.Context, argv []string, _ io.Reader, stdout, _ io.Writer) error {
	f.argv = append(f.argv, argv)
	switch {
	case argv[0] == "ssh" && argv[1] == "-G":
		if f.config == "" {
			return errors.New("bad config")
		}
		_, err := io.WriteString(stdout, f.config)
		return err
	case argv[len(argv)-2] == "ssh-add":
		if f.agent == "" {
			return errors.New("exit status 1")
		}
		_, err := io.WriteString(stdout, f.agent)
		return err
	}
	return fmt.Errorf("unexpected %v", argv)
}

func TestFindMergesFilesAndAgent(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := newKey(t, "me@laptop")
	other := newKey(t, "1Password: Work")
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519.pub"), []byte(mine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	x := &fakeSSH{
		config: "user me\nidentityfile ~/.ssh/id_rsa\nidentityfile ~/.ssh/id_ed25519\nidentityagent \"~/Library/Group Containers/agent.sock\"\n",
		// The agent has the file's key too: it's listed once.
		agent: access.Blob(mine) + " me@laptop\n" + other + "\n",
	}
	keys := Find(context.Background(), x, home)
	if len(keys) != 2 {
		t.Fatalf("keys = %+v", keys)
	}
	if k := keys[0]; k.File != filepath.Join(home, ".ssh", "id_ed25519") || !k.Agent || k.Comment != "me@laptop" || k.Type != "ssh-ed25519" || !strings.HasPrefix(k.Fingerprint, "SHA256:") {
		t.Errorf("file key = %+v", k)
	}
	if k := keys[1]; k.File != "" || !k.Agent || k.Line != other {
		t.Errorf("agent key = %+v", k)
	}
	// The agent ssh -G names, with ~ expanded and the quotes dropped.
	last := x.argv[len(x.argv)-1]
	if want := "SSH_AUTH_SOCK=" + filepath.Join(home, "Library/Group Containers/agent.sock"); last[0] != "env" || last[1] != want {
		t.Errorf("ssh-add ran as %q", last)
	}
}

func TestFindWithoutConfigOrAgent(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	k := newKey(t, "")
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_rsa.pub"), []byte(k), 0o644); err != nil {
		t.Fatal(err)
	}
	keys := Find(context.Background(), &fakeSSH{}, home)
	if len(keys) != 1 || keys[0].File != filepath.Join(home, ".ssh", "id_rsa") || keys[0].Agent {
		t.Fatalf("keys = %+v", keys)
	}
}

func TestIdentityAgentNone(t *testing.T) {
	x := &fakeSSH{config: "identityagent none\n", agent: newKey(t, "x")}
	if keys := Find(context.Background(), x, t.TempDir()); len(keys) != 0 {
		t.Errorf("keys = %+v", keys)
	}
	if len(x.argv) != 1 {
		t.Errorf("ran %q", x.argv)
	}
}

func TestParse(t *testing.T) {
	line := newKey(t, "a comment with spaces")
	k, err := Parse(line)
	if err != nil {
		t.Fatal(err)
	}
	if k.Line != line || k.Comment != "a comment with spaces" {
		t.Errorf("%+v", k)
	}
	if _, err := Parse("ssh-ed25519 nope"); err == nil {
		t.Error("parsed a bad key")
	}
}
