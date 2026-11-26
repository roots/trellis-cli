package remote_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/roots/trellis-cli/pkg/converge/host/hosttest"
	"github.com/roots/trellis-cli/pkg/converge/project"
	"github.com/roots/trellis-cli/pkg/converge/release"
	"github.com/roots/trellis-cli/pkg/converge/remote"
)

// session compiles project/env and connects a session to a fake server.
func session(t *testing.T, name, env string, s *remote.Session, f *fakeSSH) (*project.Compiled, *remote.Server) {
	t.Helper()
	p, err := project.Open(filepath.Join("..", "testdata", "projects", name))
	if err != nil {
		t.Fatal(err)
	}
	c, err := p.Compile(env, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	bin := binary(t)
	s.SSH = &remote.SSH{Exec: f}
	s.FindBinary = func(string) (remote.Binary, error) { return bin, nil }
	srv, err := s.Connect(context.Background(), c.Env, c.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	return c, srv
}

func TestSessionPlanApplyWithExternalDatabase(t *testing.T) {
	ctx := context.Background()
	h := hosttest.New()
	h.Files["/etc/os-release"].Data = []byte("ID=debian\nVERSION_ID=\"13\"\n") // the fixture says os: debian-13
	f := &fakeSSH{host: h, users: map[string]bool{"root": true}, installed: map[string]bool{}}
	var out bytes.Buffer
	clock := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	now := func() time.Time { clock = clock.Add(100 * time.Millisecond); return clock }
	s := &remote.Session{Out: &out, Users: []string{"admin", "root"}, Now: now, Start: clock}
	_, srv := session(t, "external-db", "production", s, f)
	if srv.Target.User != "root" || srv.Target.Host != "198.51.100.7" {
		t.Fatalf("target = %+v", srv.Target)
	}

	s.Header(srv, "Provisioning")
	if err := s.Plan(ctx, srv); err != nil {
		t.Fatal(err)
	}
	s.ShowPlan(srv)
	for _, want := range []string{
		"Provisioning production  198.51.100.7 · Debian 13\n",
		"  Packages      ", "to install",
		"  Databases     2 to create · example_com_production\n",
		"  Services      5 to start · fail2ban, nftables, nginx +2\n",
		" resources unchanged",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("plan output lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := s.Apply(ctx, srv); err != nil {
		t.Fatal(err)
	}
	// Without a terminal, each stage is printed once it's done.
	for _, want := range []string{"  ✓ Packages      ", "  ✓ Databases     ", "✓ production provisioned · "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("apply output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("escape codes without a terminal:\n%q", out.String())
	}
	// The engine comes back to some stages (services, certificates); each
	// is still printed once.
	for _, label := range []string{"Repositories", "Packages", "Users", "Files", "Certificates", "Services", "Databases", "Commands"} {
		if n := strings.Count(out.String(), "✓ "+label+" "); n != 1 {
			t.Errorf("%s printed %d times:\n%s", label, n, out.String())
		}
	}
	if h.Packages["nginx"] == "" || h.Packages["mariadb-server"] != "" || h.Packages["mariadb-client"] == "" {
		t.Error("an external database means no local MariaDB server")
	}
	if !h.Databases["example_com_production"] {
		t.Error("database not created on the external server")
	}

	// Second round: nothing to do.
	if err := s.Plan(ctx, srv); err != nil {
		t.Fatal(err)
	}
	if !srv.Plan.Empty() {
		t.Errorf("not converged:\n%s", out.String())
	}
	out.Reset()
	s.UpToDate(srv)
	if got := out.String(); !strings.HasPrefix(got, "✓ Up to date · ") || !strings.Contains(got, " resources checked · ") {
		t.Errorf("up to date = %q", got)
	}

	// Drift in a managed file: the plan shows what's on the server now
	// (sent by the agent) against what it will be.
	conf := h.Files["/etc/nginx/nginx.conf"]
	conf.Data = append(conf.Data, []byte("# edited by hand\n")...)
	if err := s.Plan(ctx, srv); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	s.ShowPlan(srv)
	for _, want := range []string{"  Files         1 to update\n", "  /etc/nginx/nginx.conf\n", "    -# edited by hand\n", "  1 change · "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("plan lacks %q:\n%s", want, out.String())
		}
	}
}

func TestHostOverride(t *testing.T) {
	f := &fakeSSH{host: hosttest.New(), users: map[string]bool{"root": true}, installed: map[string]bool{}}
	s := &remote.Session{Out: &bytes.Buffer{}, Users: []string{"root"}, Host: "10.0.0.9", Port: 2222}
	_, srv := session(t, "minimal", "production", s, f)
	if srv.Target.Host != "10.0.0.9" || srv.Target.Port != 2222 {
		t.Errorf("target = %+v", srv.Target)
	}
	if srv.Name != "203.0.113.10 10.0.0.9" {
		t.Errorf("name = %q", srv.Name)
	}
}

func TestDevelopmentNeedsAHost(t *testing.T) {
	p, _ := project.Open(filepath.Join("..", "testdata", "projects", "minimal"))
	c, err := p.Compile("development", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &remote.Session{SSH: &remote.SSH{}}
	if _, err := s.Connect(context.Background(), c.Env, c.Manifest); err == nil || !strings.Contains(err.Error(), "--lima") {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionDeployAndRollback(t *testing.T) {
	ctx := context.Background()
	h := hosttest.New()
	f := &fakeSSH{host: h, users: map[string]bool{"root": true}, installed: map[string]bool{}}
	var out bytes.Buffer
	s := &remote.Session{Out: &out, Users: []string{"root"}}
	_, srv := session(t, "minimal", "production", s, f)
	uploadsBefore := f.uploads // the agent binary

	art := remote.Artifact{Data: []byte("tarball"), SHA256: "abc123", Path: "/var/cache/trellis/abc123.tar.gz"}
	spec := release.Spec{Site: "example.com", ID: "20261125120000-0123456", Artifact: art.Path, PHPUnit: "php8.4-fpm.service",
		Shared: []release.Link{{Path: ".env", Target: "shared/.env"}}}
	if err := s.Deploy(ctx, srv, art, spec); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if f.uploads != uploadsBefore+1 {
		t.Errorf("artifact uploads = %d, want 1", f.uploads-uploadsBefore)
	}
	if len(h.Commands("runuser -u web -- tar -xzf /var/cache/trellis/abc123.tar.gz")) != 1 {
		t.Error("release not unpacked")
	}
	if !strings.Contains(out.String(), "✓ 20261125120000-0123456 is live") {
		t.Errorf("output:\n%s", out.String())
	}

	// Same artifact again: not re-uploaded.
	if err := s.Deploy(ctx, srv, art, spec); err != nil {
		t.Fatal(err)
	}
	if f.uploads != uploadsBefore+1 {
		t.Error("an existing artifact was uploaded again")
	}

	h.Outputs = map[string]string{
		"readlink /srv/www/example.com/current": "releases/20261125120000-0123456\n",
		"ls -1 /srv/www/example.com/releases":   "20261120000000-aaaaaaa\n20261125120000-0123456\n",
	}
	out.Reset()
	if err := s.Rollback(ctx, srv, "example.com", "php8.4-fpm.service"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "rolled back 20261125120000-0123456 → 20261120000000-aaaaaaa") {
		t.Errorf("output:\n%s", out.String())
	}
}
