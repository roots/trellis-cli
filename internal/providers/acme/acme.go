// Package acme implements the optional single-pass core/v1 Provider for TLS
// certificates (self-signed and Let's Encrypt via certbot, docs/spec/03-apps.md
// Appendix A.1).
package acme

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"path"
	"time"

	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

const (
	Namespace = "acme"
	KindCert  = manifest.Kind("acme/cert")

	ProviderSelfSigned  = "self-signed"
	ProviderLetsEncrypt = "letsencrypt"
)

// CertSpec is the core/v1 spec for acme/cert.
type CertSpec struct {
	Provider     string   `json:"provider"` // "self-signed" or "letsencrypt"
	Domains      []string `json:"domains"`
	CertPath     string   `json:"cert_path"`
	KeyPath      string   `json:"key_path"`
	Webroot      string   `json:"webroot,omitempty"`
	EnableLink   string   `json:"enable_link,omitempty"`
	EnableTarget string   `json:"enable_target,omitempty"`
	Email        string   `json:"email,omitempty"`
}

// NewCert constructs an acme/cert extension resource.
// Self-signed certs run in phase "files" (before services start); Let's
// Encrypt certs run in phase "post" (after port 80 ingress is live).
func NewCert(name string, spec CertSpec, notify ...manifest.Notify) manifest.Resource {
	phase := manifest.PhasePost
	if spec.Provider == ProviderSelfSigned {
		phase = manifest.PhaseFiles
	}
	r, err := manifest.NewExtension(KindCert, name, phase, spec, nil, notify...)
	if err != nil {
		panic(err)
	}
	return r.InGroup("https")
}

// Provider implements engine.Provider for acme/*.
type Provider struct {
	Now func() time.Time
}

func NewProvider() *Provider { return &Provider{Now: time.Now} }

func (*Provider) Namespace() string { return Namespace }

func (*Provider) Validate(r *manifest.Resource) error {
	if r.Kind != KindCert {
		return fmt.Errorf("unknown acme kind %q", r.Kind)
	}
	var s CertSpec
	if err := r.DecodeSpec(&s); err != nil {
		return err
	}
	if s.Provider != ProviderSelfSigned && s.Provider != ProviderLetsEncrypt {
		return fmt.Errorf("invalid acme provider %q", s.Provider)
	}
	if len(s.Domains) == 0 {
		return fmt.Errorf("domains must not be empty")
	}
	if !path.IsAbs(s.CertPath) || !path.IsAbs(s.KeyPath) {
		return fmt.Errorf("cert_path and key_path must be absolute")
	}
	if s.Provider == ProviderLetsEncrypt && s.Webroot == "" {
		return fmt.Errorf("letsencrypt cert requires webroot")
	}
	if (s.EnableLink == "") != (s.EnableTarget == "") {
		return fmt.Errorf("enable_link and enable_target must be set together")
	}
	return nil
}

func (*Provider) OwnedPaths(r *manifest.Resource) []string {
	var s CertSpec
	if r.DecodeSpec(&s) != nil {
		return nil
	}
	paths := []string{s.CertPath, s.KeyPath}
	if s.EnableLink != "" {
		paths = append(paths, s.EnableLink)
	}
	return paths
}

type obsEntry struct {
	certExists bool
	keyExists  bool
	linkExists bool
	liveExists bool
}

func letsEncryptLive(name string) string {
	return "/etc/letsencrypt/live/" + name + "/fullchain.pem"
}

func (*Provider) Observe(_ context.Context, h host.Host, resources []manifest.Resource) (map[manifest.ID]any, error) {
	out := make(map[manifest.ID]any, len(resources))
	for i := range resources {
		r := &resources[i]
		var s CertSpec
		if err := r.DecodeSpec(&s); err != nil {
			return nil, err
		}
		var e obsEntry
		if fi, err := h.Stat(s.CertPath, false); err == nil {
			e.certExists = fi.Exists
		}
		if fi, err := h.Stat(s.KeyPath, false); err == nil {
			e.keyExists = fi.Exists
		}
		if s.EnableLink == "" {
			e.linkExists = true
		} else if fi, err := h.Stat(s.EnableLink, false); err == nil {
			e.linkExists = fi.Exists
		}
		if s.Provider == ProviderLetsEncrypt {
			if fi, err := h.Stat(letsEncryptLive(r.Name), false); err == nil {
				e.liveExists = fi.Exists
			}
		}
		out[r.ID()] = e
	}
	return out, nil
}

func (*Provider) Diff(desired *manifest.Resource, observed any, prev *state.Generation) (engine.Op, []string) {
	obs, _ := observed.(obsEntry)
	var s CertSpec
	if desired.DecodeSpec(&s) != nil {
		return "", nil
	}
	if !obs.certExists || !obs.keyExists || !obs.linkExists {
		return engine.OpCreate, []string{"missing"}
	}
	if s.Provider == ProviderLetsEncrypt && !obs.liveExists {
		return engine.OpUpdate, []string{"not yet issued by Let's Encrypt"}
	}
	if old := prev.Applied(desired.ID()); old == nil || old.Digest() != desired.Digest() {
		return engine.OpUpdate, []string{"domains or provider changed"}
	}
	return "", nil
}

func (*Provider) PrunePolicy(_ *manifest.Resource, _ *manifest.Manifest, observed any) engine.PruneDecision {
	obs, _ := observed.(obsEntry)
	if obs.certExists || obs.keyExists || obs.liveExists {
		return engine.PruneDecision{Action: engine.PruneDelete}
	}
	return engine.PruneDecision{Action: engine.PruneKeep}
}

func (p *Provider) Apply(ctx context.Context, h host.Host, a engine.Action) error {
	var s CertSpec
	if err := a.Resource.DecodeSpec(&s); err != nil {
		return err
	}
	switch s.Provider {
	case ProviderSelfSigned:
		now := time.Now()
		if p.Now != nil {
			now = p.Now()
		}
		certPEM, keyPEM, err := selfSigned(s.Domains, now)
		if err != nil {
			return err
		}
		if err := h.WriteFile(s.KeyPath, keyPEM, 0o600, "root", "root", nil); err != nil {
			return err
		}
		if err := h.WriteFile(s.CertPath, certPEM, 0o644, "root", "root", nil); err != nil {
			return err
		}
	case ProviderLetsEncrypt:
		if _, err := h.Run(ctx, certbotCmd(a.Resource.Name, s)); err != nil {
			return err
		}
		live := "/etc/letsencrypt/live/" + a.Resource.Name
		for _, f := range []struct {
			src, dst string
			mode     fs.FileMode
		}{
			{live + "/privkey.pem", s.KeyPath, 0o600},
			{live + "/fullchain.pem", s.CertPath, 0o644},
		} {
			data, err := h.ReadFile(f.src)
			if err != nil {
				return err
			}
			if err := h.WriteFile(f.dst, data, f.mode, "root", "root", nil); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported acme provider %q", s.Provider)
	}
	if s.EnableLink != "" && s.EnableTarget != "" {
		if _, err := h.Run(ctx, host.Cmd{Argv: []string{"ln", "-sfn", s.EnableTarget, s.EnableLink}}); err != nil {
			return err
		}
	}
	return nil
}

func (*Provider) Prune(ctx context.Context, h host.Host, r manifest.Resource, _ *manifest.Manifest, claimed func(string) bool) error {
	var s CertSpec
	if err := r.DecodeSpec(&s); err != nil {
		return err
	}
	if s.Provider == ProviderLetsEncrypt {
		_, _ = h.Run(ctx, host.Cmd{Argv: []string{"certbot", "delete", "--non-interactive", "--cert-name", r.Name}})
	}
	var errs []error
	for _, p := range []string{s.CertPath, s.KeyPath, s.EnableLink} {
		if p != "" && !claimed(p) {
			errs = append(errs, h.Remove(p))
		}
	}
	return errors.Join(errs...)
}

func certbotCmd(name string, c CertSpec) host.Cmd {
	argv := []string{
		"certbot", "certonly", "--non-interactive", "--agree-tos",
		"--webroot", "--webroot-path", c.Webroot,
		"--cert-name", name, "--keep-until-expiring", "--expand",
	}
	if c.Email != "" {
		argv = append(argv, "--email", c.Email)
	} else {
		argv = append(argv, "--register-unsafely-without-email")
	}
	for _, d := range c.Domains {
		argv = append(argv, "-d", d)
	}
	return host.Cmd{Argv: argv}
}

func selfSigned(domains []string, now time.Time) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: domains[0]},
		DNSNames:              domains,
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}
