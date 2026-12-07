package manifest

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestCanonicalJSONOrderAndEscaping(t *testing.T) {
	// RFC 8785 Section 3.2.3 key ordering (UTF-16 code units) + no HTML escaping.
	in := []byte(`{"b":"a<b>c&d","a":1,"\u20ac":"euro","\ud83d\ude00":"grin"}`)
	got, err := CanonicalizeRaw(in)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":1,"b":"a<b>c&d","€":"euro","😀":"grin"}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	// Reject floats in hashed IR.
	if _, err := CanonicalizeRaw([]byte(`{"x":1.5}`)); err == nil {
		t.Fatal("expected error for floating-point number")
	}
}

func TestWireFormatAndRoundTrip(t *testing.T) {
	m := New("10.0.0.1")
	m.OS = "ubuntu-24.04"
	ext, err := NewExtension("mariadb/user", "app@localhost", PhasePost, map[string]any{
		"user":      "app",
		"host":      "localhost",
		"password":  "s3cr3t",
		"databases": []string{"app_prod"},
		"server":    map[string]any{"host": "db.internal", "password": "admin-pw"},
	}, []string{"/password", "/server/password"})
	if err != nil {
		t.Fatal(err)
	}
	ext = ext.InGroup("database")

	err = m.Add(
		NewPackage("nginx", "1.28.0"),
		NewRootFile("/etc/motd", "hello\n", 0o644),
		NewBinaryFile("/etc/apt/keyrings/test.gpg", []byte{0x99, 0x01, 0x02}, 0o644, "root", "root").InPhase(PhaseRepos),
		NewUnit("nginx.service", Ptr(true), true),
		NewExec("tz", []string{"timedatectl", "set-timezone", "UTC"}, "UTC").WithEnv(map[string]string{"TOKEN": "tok"}),
		ext,
	)
	if err != nil {
		t.Fatal(err)
	}
	m.Finalize()

	raw, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"mode":"0644"`) {
		t.Errorf("expected octal mode string in JSON: %s", raw)
	}
	if !strings.Contains(string(raw), `"phase":"repos"`) {
		t.Errorf("expected string phase in JSON: %s", raw)
	}
	if !strings.Contains(string(raw), `"providers":["mariadb"]`) {
		t.Errorf("expected derived required provider in JSON: %s", raw)
	}

	decoded, err := Unmarshal(raw)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Hash() != m.Hash() {
		t.Errorf("hash mismatch after round-trip: %s != %s", decoded.Hash(), m.Hash())
	}
}

func TestRedactionIdempotentAndPreservesDigest(t *testing.T) {
	ext, err := NewExtension("mariadb/user", "u@localhost", PhasePost, map[string]any{
		"user":     "u",
		"password": "top-secret-password",
		"server":   map[string]any{"password": "root-secret"},
	}, []string{"/password", "/server/password"})
	if err != nil {
		t.Fatal(err)
	}
	secretFile := NewFile("/etc/secret.env", "API_KEY=xyz\n", 0o600, "root", "root").AsSensitive()
	secretExec := NewExec("run", []string{"/bin/true"}, "1").WithEnv(map[string]string{"KEY": "val"})

	for _, r := range []Resource{ext, secretFile, secretExec} {
		red1 := r.Redacted()
		red2 := red1.Redacted()
		if r.Digest() != red1.Digest() {
			t.Errorf("%s: digest changed after redaction", r.ID())
		}
		if red1.Digest() != red2.Digest() {
			t.Errorf("%s: redaction is not idempotent", r.ID())
		}
		b, _ := json.Marshal(red1)
		for _, secret := range []string{"top-secret-password", "root-secret", "API_KEY=xyz", `"val"`} {
			if strings.Contains(string(b), secret) {
				t.Errorf("%s: secret %q leaked in redacted JSON: %s", r.ID(), secret, b)
			}
		}
	}
}

func TestOwnershipConflictsAndForArch(t *testing.T) {
	m := New("n")
	if err := m.Add(NewRootFile("/etc/a", "1", 0o644), NewDownload("/etc/a", "https://x/a", 0o644)); err != nil {
		t.Fatalf("add different kinds: %v", err)
	}
	if err := m.Validate(); err == nil {
		t.Fatal("expected path ownership conflict between file and download")
	}

	m2 := New("n")
	_ = m2.Add(NewArchDownload("/usr/local/bin/tool", "tool", 0o755, map[string]Source{
		"amd64": {URL: "https://x/amd64.tgz", SHA256: "aa"},
		"arm64": {URL: "https://x/arm64.tgz", SHA256: "bb"},
	}))
	if err := m2.ForArch("arm64"); err != nil {
		t.Fatal(err)
	}
	d := m2.Resources[0].Download
	if d.URL != "https://x/arm64.tgz" || d.SHA256 != "bb" || len(d.Arch) != 0 {
		t.Errorf("unexpected download after ForArch: %+v", d)
	}
	var buf bytes.Buffer
	m2.Finalize()
	m2.Render(&buf, true)
	if !strings.Contains(buf.String(), "sha256 pinned") {
		t.Errorf("render missing pinned marker:\n%s", buf.String())
	}
}
