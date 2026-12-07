package remote_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/project"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/remote/remotetest"
	"github.com/roots/trellis-cli/v2/internal/trellistest"
)

// session compiles project/env and connects a session to a fake server.
func session(t *testing.T, name, env string, s *remote.Session, f *remotetest.FakeSSH) (*project.Compiled, *remote.Server) {
	t.Helper()
	p, err := project.Open(filepath.Join("..", "testdata", "projects", name))
	if err != nil {
		t.Fatal(err)
	}
	c, err := p.Compile(env, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	bin := remotetest.Binary(t)
	s.SSH = &remote.SSH{Exec: f}
	s.FindBinary = func(string) (remote.Binary, error) { return bin, nil }
	srv, err := s.Connect(context.Background(), c.Env)
	if err != nil {
		t.Fatal(err)
	}
	return c, srv
}

func TestSessionPlanApplyWithExternalDatabase(t *testing.T) {
	ctx := context.Background()
	h := trellistest.New()
	h.Files["/etc/os-release"].Data = []byte("ID=debian\nVERSION_ID=\"13\"\n") // the fixture says os: debian-13
	f := &remotetest.FakeSSH{Host: h, Users: map[string]bool{"root": true}, Installed: map[string]bool{}}
	s := &remote.Session{User: "root"}
	c, srv := session(t, "external-db", "production", s, f)
	if srv.Target.User != "root" || srv.Target.Host != "198.51.100.7" {
		t.Fatalf("target = %+v", srv.Target)
	}

	plan, err := s.Plan(ctx, srv, c.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Empty() || srv.Name != "198.51.100.7" {
		t.Fatalf("plan for %s: %+v", srv.Name, plan)
	}
	var events []engine.Event
	res, err := s.Apply(ctx, srv, c.Manifest, plan.Hash(), func(e engine.Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Generation != 1 || len(events) == 0 {
		t.Errorf("result %+v after %d events", res, len(events))
	}
	if h.Packages["nginx"] == "" || h.Packages["mariadb-server"] != "" || h.Packages["mariadb-client"] == "" {
		t.Error("an external database means no local MariaDB server")
	}
	if !h.Databases["example_com_production"] {
		t.Error("database not created on the external server")
	}

	// Second round: nothing to do.
	if plan, err = s.Plan(ctx, srv, c.Manifest); err != nil {
		t.Fatal(err)
	}
	if !plan.Empty() {
		t.Errorf("not converged: %+v", plan)
	}
	if _, err := s.Apply(ctx, srv, c.Manifest, "", nil); err == nil {
		t.Error("apply without an approved plan")
	}
}

func TestHostOverride(t *testing.T) {
	f := &remotetest.FakeSSH{Host: trellistest.New(), Users: map[string]bool{"root": true}, Installed: map[string]bool{}}
	s := &remote.Session{User: "root", Host: "10.0.0.9", Port: 2222}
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
	if _, err := s.Connect(context.Background(), c.Env); err == nil || !strings.Contains(err.Error(), "has no host") {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionDeployAndRollback(t *testing.T) {
	ctx := context.Background()
	h := trellistest.New()
	// web logs in with a deploy key and has no sudo (beyond its PHP-FPM
	// reload rule, which sudo -n true doesn't match).
	f := &remotetest.FakeSSH{Host: h, Users: map[string]bool{"web": true}, Installed: map[string]bool{}, PasswordSudo: true}
	s := &remote.Session{User: "web", RunAs: "web"}
	_, srv := session(t, "minimal", "production", s, f)
	uploadsBefore := f.Uploads // the agent binary
	if !f.Installed["203.0.113.10/home/web/.local/lib/trellis/agent-"+srv.Binary.SHA256[:16]] {
		t.Errorf("agent not installed in web's home: %v", f.Installed)
	}

	art := remote.Artifact{Data: []byte("tarball"), SHA256: "abc123", Path: "/home/web/.cache/trellis/abc123.tar.gz"}
	units := []release.Unit{{Name: "php8.4-fpm.service", Action: release.Reload}}
	spec := release.Spec{App: "example.com", Root: "/srv/www", ID: "20261125120000-0123456", Artifact: art.Path, Units: units,
		Shared: []release.Link{{Path: ".env", Target: "shared/.env"}}}
	var steps []string
	res, err := s.Deploy(ctx, srv, art, spec, func(e engine.Event) { steps = append(steps, e.Target) })
	if err != nil {
		t.Fatal(err)
	}
	if f.Uploads != uploadsBefore+1 {
		t.Errorf("artifact uploads = %d, want 1", f.Uploads-uploadsBefore)
	}
	if len(h.Commands("tar -xzf /home/web/.cache/trellis/abc123.tar.gz")) != 1 {
		t.Error("release not unpacked")
	}
	if res.To != "20261125120000-0123456" || len(steps) == 0 {
		t.Errorf("result %+v, steps %v", res, steps)
	}

	// Same artifact again: not re-uploaded.
	if _, err := s.Deploy(ctx, srv, art, spec, nil); err != nil {
		t.Fatal(err)
	}
	if f.Uploads != uploadsBefore+1 {
		t.Error("an existing artifact was uploaded again")
	}

	h.Outputs = map[string]string{
		"readlink -- /srv/www/example.com/current": "releases/20261125120000-0123456\n",
		"ls -1 -- /srv/www/example.com/releases":   "20261120000000-aaaaaaa\n20261125120000-0123456\n",
	}
	res, err = s.Rollback(ctx, srv, "example.com", units, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.From != "20261125120000-0123456" || res.To != "20261120000000-aaaaaaa" {
		t.Errorf("rolled back %+v", res)
	}
	for _, u := range f.AgentUsers {
		if u != "web" {
			t.Errorf("a deploy ran the agent as %s", u)
		}
	}
}

// A user with passwordless sudo (a Lima VM's) deploys through sudo -u web,
// with the agent apply installed.
func TestDeployThroughSudo(t *testing.T) {
	ctx := context.Background()
	h := trellistest.New()
	f := &remotetest.FakeSSH{Host: h, Users: map[string]bool{"lima": true}, Installed: map[string]bool{}}
	bin := remotetest.Binary(t)
	f.Installed["203.0.113.10"+remote.RemotePath(bin)] = true
	s := &remote.Session{User: "lima", RunAs: "web"}
	_, srv := session(t, "minimal", "production", s, f)
	if f.Uploads != 0 {
		t.Errorf("uploaded the agent although apply installed it")
	}
	art := remote.Artifact{Data: []byte("tarball"), SHA256: "abc123", Path: "/home/web/.cache/trellis/abc123.tar.gz"}
	spec := release.Spec{App: "example.com", Root: "/srv/www", ID: "20261125120000-0123456", Artifact: art.Path}
	if _, err := s.Deploy(ctx, srv, art, spec, nil); err != nil {
		t.Fatal(err)
	}
	if len(f.AgentUsers) != 1 || f.AgentUsers[0] != "web" {
		t.Errorf("agent ran as %v", f.AgentUsers)
	}
}
