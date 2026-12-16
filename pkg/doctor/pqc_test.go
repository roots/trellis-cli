package doctor

import (
	"crypto/rand"
	"crypto/rsa"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestSSHKeyExchange(t *testing.T) {
	cases := []struct {
		name      string
		offered   []string
		supported []string
		status    Status
		want      string
	}{
		{"ml-kem", []string{"curve25519-sha256", "mlkem768x25519-sha256"}, nil, StatusOK, "mlkem768x25519-sha256"},
		{"sntrup", []string{"sntrup761x25519-sha512@openssh.com"}, nil, StatusOK, "sntrup761x25519-sha512@openssh.com"},
		{"disabled", []string{"curve25519-sha256"}, []string{"sntrup761x25519-sha512"}, StatusWarn, "--tags sshd"},
		{"unsupported", []string{"curve25519-sha256"}, []string{"curve25519-sha256"}, StatusWarn, "newer Ubuntu"},
		{"unknown", nil, nil, StatusUnknown, "couldn't read"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := healthyFacts()
			f.SSHKex, f.SSHSupportedKex = tc.offered, tc.supported
			assertResult(t, findResult(t, evaluateWith(t, f, testVars, nil), "ssh-key-exchange"), tc.status, tc.want)
		})
	}
}

func TestSSHHostKey(t *testing.T) {
	cases := []struct {
		name      string
		offered   []string
		supported []string
		status    Status
		want      string
	}{
		{"offered", []string{"ssh-ed25519", "ssh-mldsa44-ed25519"}, nil, StatusOK, "ssh-mldsa44-ed25519"},
		{"supported", []string{"ssh-ed25519"}, []string{"ssh-mldsa44-ed25519"}, StatusWarn, "--tags sshd"},
		{"unsupported", []string{"ssh-ed25519"}, []string{"ssh-ed25519"}, StatusInfo, "OpenSSH 10.6p2 doesn't support"},
		{"unknown", nil, []string{"ssh-ed25519"}, StatusUnknown, "couldn't read"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := healthyFacts()
			f.SSHHostKeys, f.SSHSupportedKeys = tc.offered, tc.supported
			assertResult(t, findResult(t, evaluateWith(t, f, testVars, nil), "ssh-host-key"), tc.status, tc.want)
		})
	}
}

func assertResult(t *testing.T, r Result, status Status, want string) {
	t.Helper()
	if r.Status != status {
		t.Errorf("expected %s, got %s: %s", status, r.Status, r.Message)
	}
	if text := r.Message + "\n" + strings.Join(r.Details, "\n"); !strings.Contains(text, want) {
		t.Errorf("expected %q in:\n%s", want, text)
	}
}

func rsaPublicKey(t *testing.T, bits int) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(ssh.MarshalAuthorizedKey(pub))
}

func TestPublicKeys(t *testing.T) {
	const (
		ed25519 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl Trellis deploy\n"
		mldsa   = "ssh-mldsa44-ed25519 AAAA Trellis deploy\n"
	)

	cases := []struct {
		name   string
		files  map[string]string
		status Status
		want   string
	}{
		{"classical", map[string]string{"a.pub": ed25519}, StatusInfo, "a.pub: ssh-ed25519"},
		{"post-quantum", map[string]string{"a.pub": mldsa}, StatusOK, "1 post-quantum key"},
		{"mixed", map[string]string{"a.pub": mldsa + "\n# comment\n" + ed25519}, StatusInfo, "1 of 2 keys in public_keys are post-quantum"},
		{"rsa", map[string]string{"a.pub": rsaPublicKey(t, 3072)}, StatusInfo, "ssh-rsa (3072-bit)"},
		{"weak", map[string]string{"a.pub": ed25519, "b.pub": rsaPublicKey(t, 2048)}, StatusWarn, "b.pub: ssh-rsa (2048-bit) is weak"},
		{"dsa", map[string]string{"a.pub": "ssh-dss AAAA old\n"}, StatusWarn, "a.pub: ssh-dss is weak"},
		{"unknown", map[string]string{"a.pub": "nonsense\n"}, StatusUnknown, "a.pub: unknown key type"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}

			r, ok := PublicKeys(dir)
			if !ok {
				t.Fatal("expected a result")
			}
			assertResult(t, r, tc.status, tc.want)
		})
	}

	if _, ok := PublicKeys(t.TempDir()); ok {
		t.Error("expected no result without keys")
	}
}
