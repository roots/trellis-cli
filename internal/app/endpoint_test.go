package app_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/roots/trellis-cli/v2/internal/app"
)

type noExec struct{}

func (noExec) Run(context.Context, []string, io.Reader, io.Writer, io.Writer) error { return nil }

func TestEndpointSSHOptions(t *testing.T) {
	t.Setenv("TRELLIS_CONFIG_DIR", t.TempDir())
	dir := filepath.Join(t.TempDir(), "trellis")
	if err := os.CopyFS(dir, os.DirFS("../testdata/projects/minimal")); err != nil {
		t.Fatal(err)
	}
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	block, _ := ssh.MarshalPrivateKey(priv, "ci")
	env := map[string]string{"CI": "true", "TRELLIS_SSH_KEY": string(pem.EncodeToMemory(block))}
	io, _, _, _ := app.Test()
	f := &app.Factory{IO: io, Dir: dir, Getenv: func(k string) string { return env[k] }, Exec: noExec{}}
	e := func() *app.Endpoint {
		t.Helper()
		p, err := f.Project()
		if err != nil {
			t.Fatal(err)
		}
		pe, err := p.Config.Resolve("production")
		if err != nil {
			t.Fatal(err)
		}
		ep, err := f.Endpoint(context.Background(), pe, app.Deployer)
		if err != nil {
			t.Fatal(err)
		}
		return ep
	}

	ep := e()
	if slices.ContainsFunc(ep.SSH.Options, func(o string) bool { return strings.HasPrefix(o, "GlobalKnownHostsFile") }) {
		t.Errorf("known hosts without a known_hosts file: %v", ep.SSH.Options)
	}
	i := slices.IndexFunc(ep.SSH.Options, func(o string) bool { return strings.HasPrefix(o, "IdentityFile=") })
	if i < 0 || !slices.Contains(ep.SSH.Options, "IdentitiesOnly=yes") || !slices.Contains(ep.SSH.Options, "StrictHostKeyChecking=yes") {
		t.Fatalf("options %v", ep.SSH.Options)
	}
	key := strings.Trim(strings.TrimPrefix(ep.SSH.Options[i], "IdentityFile="), `"`)
	if fi, err := os.Stat(key); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	if !strings.HasPrefix(ep.SSH.ControlPath, "~/.ssh/trellis-") || ep.SSH.ControlPath == "~/.ssh/trellis-%C" {
		t.Errorf("a key's connections share yours: %s", ep.SSH.ControlPath)
	}

	// The project's known_hosts, once there is one; the same key file.
	if err := os.WriteFile(filepath.Join(dir, "known_hosts"), []byte("h ssh-ed25519 AAAA\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ep = e()
	want := `GlobalKnownHostsFile="` + filepath.Join(dir, "known_hosts") + `" /etc/ssh/ssh_known_hosts /etc/ssh/ssh_known_hosts2`
	if !slices.Contains(ep.SSH.Options, want) || !slices.Contains(ep.SSH.Options, `IdentityFile="`+key+`"`) {
		t.Errorf("options %v", ep.SSH.Options)
	}

	f.Close()
	if _, err := os.Stat(key); !os.IsNotExist(err) {
		t.Errorf("Close left the key: %v", err)
	}
}
