// Package devca is your machine's development certificate authority. trellis
// up creates it once and has your system trust it; it then signs each
// development site's certificate, so https://example.test is trusted in
// every project without a warning.
//
// The CA's key never leaves this machine. Sites' certificates are kept
// next to it and reused while they're valid, so development's plans stay
// stable.
package devca

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Name is the CA's common name, as Keychain Access shows it.
const Name = "Trellis development CA"

const (
	caValidity = 10 * 365 * 24 * time.Hour
	// leafValidity is a site certificate's lifetime, from NotBefore to
	// NotAfter: under the 825 days macOS (and so Safari and Chrome)
	// accept from a CA you trust yourself; one day more and they refuse it.
	leafValidity = 820 * 24 * time.Hour
	// renewBefore reissues a site's certificate this long before it
	// expires.
	renewBefore = 30 * 24 * time.Hour
)

// CA is the development CA in a directory.
type CA struct {
	Dir  string
	Cert *x509.Certificate
	key  crypto.Signer
}

// CertPath is the CA's certificate, which systems trust.
func (ca *CA) CertPath() string { return filepath.Join(ca.Dir, "ca.crt") }

func keyPath(dir string) string { return filepath.Join(dir, "ca.key") }

// Load reads the CA in dir: nil if there's none yet.
func Load(dir string) (*CA, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(keyPath(dir))
	if err != nil {
		return nil, fmt.Errorf("the development CA's key: %w", err)
	}
	cert, err := parseCert(certPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "ca.crt"), err)
	}
	key, err := parseKey(keyPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", keyPath(dir), err)
	}
	return &CA{Dir: dir, Cert: cert, key: key}, nil
}

// Ensure loads the CA in dir, creating it the first time. owner names
// whose it is (user@host) in its subject.
func Ensure(dir, owner string, now time.Time) (ca *CA, created bool, err error) {
	if ca, err := Load(dir); ca != nil || err != nil {
		return ca, false, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, false, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: Name, Organization: []string{"Trellis"}, OrganizationalUnit: []string{owner}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(caValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, false, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}
	// The key first: a certificate without its key isn't a CA.
	if err := os.WriteFile(keyPath(dir), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return nil, false, err
	}
	ca, err = Load(dir)
	return ca, true, err
}

// Issue returns a certificate and key (PEM) for domains, signed by the CA.
// It reuses the one issued before for the same domains while it's valid
// for another 30 days, so a site's certificate only changes when it must.
func (ca *CA) Issue(domains []string, now time.Time) (certPEM, keyPEM string, err error) {
	domains = slices.Sorted(slices.Values(domains))
	sum := sha256.Sum256([]byte(strings.Join(domains, "\n")))
	path := filepath.Join(ca.Dir, "sites", hex.EncodeToString(sum[:12])+".pem")
	if b, err := os.ReadFile(path); err == nil {
		if c, k, ok := ca.reusable(b, domains, now); ok {
			return c, k, nil
		}
	}
	c, k, err := ca.sign(domains, now)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", "", err
	}
	if err := os.WriteFile(path, []byte(c+k), 0o600); err != nil {
		return "", "", err
	}
	return c, k, nil
}

// reusable checks a kept certificate: signed by this CA, for exactly these
// domains, and not about to expire.
func (ca *CA) reusable(b []byte, domains []string, now time.Time) (certPEM, keyPEM string, ok bool) {
	var certBlock, keyBlock *pem.Block
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			break
		}
		switch blk.Type {
		case "CERTIFICATE":
			certBlock = blk
		case "PRIVATE KEY":
			keyBlock = blk
		}
	}
	if certBlock == nil || keyBlock == nil {
		return "", "", false
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil || cert.CheckSignatureFrom(ca.Cert) != nil || now.Add(renewBefore).After(cert.NotAfter) ||
		cert.NotAfter.Sub(cert.NotBefore) > leafValidity ||
		!slices.Equal(slices.Sorted(slices.Values(cert.DNSNames)), domains) {
		return "", "", false
	}
	return string(pem.EncodeToMemory(certBlock)), string(pem.EncodeToMemory(keyBlock)), true
}

func (ca *CA) sign(domains []string, now time.Time) (certPEM, keyPEM string, err error) {
	if len(domains) == 0 {
		return "", "", errors.New("a certificate needs at least one domain")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: domains[0], Organization: []string{"Trellis development"}},
		DNSNames:     domains,
		// An hour back: the VM's clock may trail this machine's.
		NotBefore:   now.Add(-time.Hour),
		NotAfter:    now.Add(-time.Hour).Add(leafValidity),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &key.PublicKey, ca.key)
	if err != nil {
		return "", "", err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})), nil
}

// Trusted reports whether this machine trusts the CA for websites: it
// verifies a certificate the CA signs with the system's verifier, as a
// browser would.
func (ca *CA) Trusted(now time.Time) bool {
	c, _, err := ca.sign([]string{"trellis-trust-check.test"}, now)
	if err != nil {
		return false
	}
	leaf, err := parseCert([]byte(c))
	if err != nil {
		return false
	}
	_, err = leaf.Verify(x509.VerifyOptions{DNSName: "trellis-trust-check.test", CurrentTime: now})
	return err == nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		panic(err)
	}
	return n
}

func parseCert(b []byte) (*x509.Certificate, error) {
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "CERTIFICATE" {
		return nil, errors.New("not a PEM certificate")
	}
	return x509.ParseCertificate(blk.Bytes)
}

func parseKey(b []byte) (crypto.Signer, error) {
	blk, _ := pem.Decode(bytes.TrimSpace(b))
	if blk == nil {
		return nil, errors.New("not a PEM key")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, errors.New("not a signing key")
	}
	return s, nil
}

// Truster makes this machine trust the CA for websites.
type Truster interface {
	Trusted(ca *CA) bool
	Trust(ctx context.Context, ca *CA) error
}

// Exec runs a local process (remote.OSExec, or a fake in tests).
type Exec interface {
	Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error
}

// Keychain trusts the CA in macOS's System keychain, through sudo (which
// may ask for your password on In). Safari and Chrome use it.
type Keychain struct {
	Exec Exec
	In   io.Reader
	Out  io.Writer
	Now  func() time.Time
}

func (k Keychain) Trusted(ca *CA) bool { return ca.Trusted(k.Now()) }

func (k Keychain) Trust(ctx context.Context, ca *CA) error {
	argv := []string{"sudo", "security", "add-trusted-cert", "-d", "-r", "trustRoot", "-k", "/Library/Keychains/System.keychain", ca.CertPath()}
	if err := k.Exec.Run(ctx, argv, k.In, k.Out, k.Out); err != nil {
		return fmt.Errorf("trust the development CA in the System keychain: %w", err)
	}
	return nil
}
