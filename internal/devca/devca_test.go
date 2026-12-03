package devca

import (
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func TestEnsureCreatesOnceAndSigns(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ca")
	if ca, err := Load(dir); ca != nil || err != nil {
		t.Fatalf("no CA yet: %v %v", ca, err)
	}
	ca, created, err := Ensure(dir, "me@laptop", now)
	if err != nil || !created {
		t.Fatalf("created = %v, %v", created, err)
	}
	if !ca.Cert.IsCA || ca.Cert.Subject.CommonName != Name || ca.Cert.Subject.OrganizationalUnit[0] != "me@laptop" {
		t.Errorf("CA = %+v", ca.Cert.Subject)
	}
	if fi, _ := os.Stat(keyPath(dir)); fi.Mode().Perm() != 0o600 {
		t.Errorf("key mode = %v", fi.Mode())
	}
	again, created, err := Ensure(dir, "me@laptop", now)
	if err != nil || created || !again.Cert.Equal(ca.Cert) {
		t.Fatalf("second Ensure made another CA: %v %v", created, err)
	}

	certPEM, keyPEM, err := ca.Issue([]string{"www.example.test", "example.test", "*.example.test"}, now)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(pair.Certificate[0])
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	for _, name := range []string{"example.test", "www.example.test", "shop.example.test"} {
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: now}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// macOS refuses a certificate valid (NotBefore to NotAfter) for more
	// than 825 days from a CA you trust yourself.
	if span := leaf.NotAfter.Sub(leaf.NotBefore); span > 825*24*time.Hour {
		t.Errorf("valid for %v: macOS refuses more than 825 days", span)
	}
}

// A site's certificate is reused while it's good, so development's plans
// stay stable, and reissued when it isn't.
func TestIssueReuses(t *testing.T) {
	ca, _, err := Ensure(t.TempDir(), "me", now)
	if err != nil {
		t.Fatal(err)
	}
	c1, k1, _ := ca.Issue([]string{"a.test", "b.test"}, now)
	c2, k2, _ := ca.Issue([]string{"b.test", "a.test"}, now.Add(24*time.Hour))
	if c1 != c2 || k1 != k2 {
		t.Error("the same domains got a new certificate")
	}
	if c3, _, _ := ca.Issue([]string{"a.test"}, now); c3 == c1 {
		t.Error("other domains got the same certificate")
	}
	// Within 30 days of expiring: a new one.
	if c4, _, _ := ca.Issue([]string{"a.test", "b.test"}, now.Add(leafValidity-29*24*time.Hour)); c4 == c1 {
		t.Error("an expiring certificate was reused")
	}
	// A new CA (the old one deleted): its own certificates.
	other, _, _ := Ensure(t.TempDir(), "me", now)
	_ = os.MkdirAll(filepath.Join(other.Dir, "sites"), 0o700)
	entries, _ := os.ReadDir(filepath.Join(ca.Dir, "sites"))
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(ca.Dir, "sites", e.Name()))
		_ = os.WriteFile(filepath.Join(other.Dir, "sites", e.Name()), b, 0o600)
	}
	if c5, _, _ := other.Issue([]string{"a.test", "b.test"}, now); c5 == c1 {
		t.Error("reused a certificate another CA signed")
	}
}

// Nothing trusts a CA made a moment ago.
func TestTrustedIsFalseForANewCA(t *testing.T) {
	ca, _, err := Ensure(t.TempDir(), "me", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ca.Trusted(time.Now()) {
		t.Error("a new CA is trusted")
	}
}
