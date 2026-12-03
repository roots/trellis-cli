package remote_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/remote"
)

type limactl map[string]string // command → stdout

func (l limactl) Run(_ context.Context, argv []string, _ io.Reader, stdout, _ io.Writer) error {
	cmd := strings.Join(argv[:3], " ")
	out, ok := l[cmd]
	if !ok && strings.HasPrefix(cmd, "limactl shell") {
		return io.ErrUnexpectedEOF // a test that mustn't shell into the VM
	}
	_, _ = io.WriteString(stdout, out)
	return nil
}

// The VM's user comes from the ssh.config Lima writes for it, without a
// round trip into the VM.
func TestLimaUserFromSSHConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dev")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "Host lima-dev\n  IdentityFile \"/x/_config/user\"\n  User scott\n  Hostname 127.0.0.1\n  Port 60022\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh.config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	vm, err := remote.Lima(context.Background(), limactl{"limactl list dev": "Running 60022 " + dir + "\n"}, "dev")
	if err != nil || vm.User != "scott" || vm.Port != 60022 {
		t.Fatalf("vm = %+v, %v", vm, err)
	}
}

func TestLima(t *testing.T) {
	x := limactl{
		"limactl list dev":  "Running 60022 /Users/me/.lima/dev\n",
		"limactl shell dev": "me\n",
	}
	vm, err := remote.Lima(context.Background(), x, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if vm.Port != 60022 || vm.User != "me" || vm.Key != "/Users/me/.lima/_config/user" {
		t.Errorf("vm = %+v", vm)
	}
	if _, err := remote.Lima(context.Background(), limactl{"limactl list dev": "Stopped 0 /x/dev\n"}, "dev"); err == nil || !strings.Contains(err.Error(), "the Lima VM dev is stopped") {
		t.Errorf("stopped VM: %v", err)
	}
	if _, err := remote.Lima(context.Background(), limactl{}, "nope"); err == nil || !strings.Contains(err.Error(), "no Lima VM") {
		t.Errorf("missing VM: %v", err)
	}
}
