package acme

import (
	"context"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

func TestSelfSignedAndLetsEncryptSinglePass(t *testing.T) {
	ctx := context.Background()
	h := hosttest.NewFake()
	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		switch cmd.Argv[0] {
		case "certbot":
			if cmd.Argv[1] == "certonly" {
				h.SetFile("/etc/letsencrypt/live/example.com/privkey.pem", "LE-KEY", 0o600)
				h.SetFile("/etc/letsencrypt/live/example.com/fullchain.pem", "LE-CERT", 0o644)
			}
			return nil, true, nil
		case "ln":
			h.SetFile(cmd.Argv[3], "symlink->"+cmd.Argv[2], 0o644)
			return nil, true, nil
		}
		return nil, false, nil
	}

	paths := state.MustPaths("testcore")
	reg := engine.NewRegistry(NewProvider())

	// Let's Encrypt single-pass: port 80 nginx starts in services, acme/cert
	// issues in post and reloads nginx.
	m := manifest.New("host1")
	_ = m.Add(
		manifest.NewUnit("nginx.service", manifest.Ptr(true), true),
		NewCert("example.com", CertSpec{
			Provider:     ProviderLetsEncrypt,
			Domains:      []string{"example.com"},
			CertPath:     "/etc/nginx/ssl/example.com.crt",
			KeyPath:      "/etc/nginx/ssl/example.com.key",
			Webroot:      "/var/lib/acme/webroot",
			EnableLink:   "/etc/nginx/sites/example.com.https.conf",
			EnableTarget: "/etc/nginx/sites-available/example.com.https.conf",
		}, manifest.ReloadUnit("nginx.service", "nginx", "-t")),
	)
	m.Finalize()

	obs, err := engine.Observe(ctx, h, m, paths, reg)
	if err != nil {
		t.Fatal(err)
	}
	p := engine.Compute(m, obs, reg)
	res, err := engine.Apply(ctx, h, m, p, obs.Previous, engine.Options{Paths: paths, Providers: reg})
	if err != nil {
		t.Fatal(err)
	}
	// Verify post notification reloaded nginx even though nginx started in services!
	foundReload := false
	for _, n := range res.Notified {
		if n == "reload nginx.service" {
			foundReload = true
		}
	}
	if !foundReload {
		t.Fatalf("expected nginx.service reload triggered by post acme/cert, got %v", res.Notified)
	}
	if got, _ := h.ReadFile("/etc/nginx/ssl/example.com.crt"); string(got) != "LE-CERT" {
		t.Fatalf("cert = %q", got)
	}

	// Self-signed cert in files phase.
	m2 := manifest.New("host1")
	_ = m2.Add(NewCert("dev.test", CertSpec{
		Provider: ProviderSelfSigned,
		Domains:  []string{"dev.test"},
		CertPath: "/etc/nginx/ssl/dev.test.crt",
		KeyPath:  "/etc/nginx/ssl/dev.test.key",
	}))
	m2.Finalize()
	obs2, _ := engine.Observe(ctx, h, m2, paths, reg)
	p2 := engine.Compute(m2, obs2, reg)
	if _, err := engine.Apply(ctx, h, m2, p2, obs2.Previous, engine.Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := h.Stat("/etc/nginx/ssl/dev.test.crt", false); !fi.Exists {
		t.Fatal("expected self-signed cert written")
	}
}
