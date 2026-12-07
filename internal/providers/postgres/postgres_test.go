package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

func TestPostgresProviderConvergeAndWarnOnDatabasePrune(t *testing.T) {
	ctx := context.Background()
	h := hosttest.NewFake()
	dbs := map[string]bool{}
	roles := map[string]bool{}
	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		if !strings.Contains(strings.Join(cmd.Argv, " "), "psql") {
			return nil, false, nil
		}
		sql := string(cmd.Stdin)
		switch {
		case strings.Contains(sql, "pg_database WHERE NOT datistemplate"):
			var out strings.Builder
			for db := range dbs {
				out.WriteString("db " + db + "\n")
			}
			for r := range roles {
				out.WriteString("role " + r + "\n")
			}
			return []byte(out.String()), true, nil
		case strings.Contains(sql, "CREATE DATABASE"):
			dbs["api_prod"] = true
		case strings.Contains(sql, "CREATE ROLE"):
			roles["api"] = true
		case strings.Contains(sql, "DROP ROLE"):
			delete(roles, "api")
		}
		return nil, true, nil
	}

	paths := state.MustPaths("testcore")
	reg := engine.NewRegistry(NewProvider())

	m1 := manifest.New("host1")
	_ = m1.Add(
		NewDatabase("api_prod", "api", nil),
		NewRole("api", "p'w\"secret", []string{"api_prod"}, nil),
	)
	m1.Finalize()

	obs1, err := engine.Observe(ctx, h, m1, paths, reg)
	if err != nil {
		t.Fatal(err)
	}
	p1 := engine.Compute(m1, obs1, reg)
	if len(p1.Actions) != 2 {
		t.Fatalf("expected 2 actions, got %d", len(p1.Actions))
	}
	if _, err := engine.Apply(ctx, h, m1, p1, obs1.Previous, engine.Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}
	if !dbs["api_prod"] || !roles["api"] {
		t.Fatalf("expected db & role created: dbs=%v roles=%v", dbs, roles)
	}

	// Remove both: database warns (kept), role drops.
	m2 := manifest.New("host1")
	m2.Finalize()
	obs2, _ := engine.Observe(ctx, h, m2, paths, reg)
	p2 := engine.Compute(m2, obs2, reg)
	if len(p2.Actions) != 1 || p2.Actions[0].Op != engine.OpPrune || p2.Actions[0].Resource.Kind != KindRole {
		t.Fatalf("expected role prune only, got %+v", p2.Actions)
	}
	if len(p2.Warnings) == 0 || !strings.Contains(p2.Warnings[0], "api_prod") {
		t.Fatalf("expected kept database warning, got %v", p2.Warnings)
	}
	if _, err := engine.Apply(ctx, h, m2, p2, obs2.Previous, engine.Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}
	if !dbs["api_prod"] || roles["api"] {
		t.Fatalf("expected db kept and role dropped: dbs=%v roles=%v", dbs, roles)
	}
}

func TestPostgresRemoteRolePruneUsesLiveCredentials(t *testing.T) {
	ctx := context.Background()
	h := hosttest.NewFake()
	roles := map[string]bool{}
	var dropEnv []string
	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		if !strings.Contains(strings.Join(cmd.Argv, " "), "psql") {
			return nil, false, nil
		}
		for _, e := range cmd.Env {
			if strings.Contains(e, manifest.RedactedPrefix) {
				t.Fatalf("psql called with redacted password in env: %v", cmd.Env)
			}
		}
		sql := string(cmd.Stdin)
		switch {
		case strings.Contains(sql, "pg_database WHERE NOT datistemplate"):
			var out strings.Builder
			for r := range roles {
				out.WriteString("role " + r + "\n")
			}
			return []byte(out.String()), true, nil
		case strings.Contains(sql, `CREATE ROLE "old"`):
			roles["old"] = true
		case strings.Contains(sql, `CREATE ROLE "keep"`):
			roles["keep"] = true
		case strings.Contains(sql, `DROP ROLE IF EXISTS "old"`):
			dropEnv = cmd.Env
			delete(roles, "old")
		}
		return nil, true, nil
	}

	paths := state.MustPaths("testcore")
	reg := engine.NewRegistry(NewProvider())
	remoteSrv := &Server{Host: "pg.internal", Port: 5432, User: "admin", Password: "live-pg-password"}

	m1 := manifest.New("host1")
	_ = m1.Add(
		NewRole("old", "pw1", []string{"api"}, remoteSrv),
		NewRole("keep", "pw2", []string{"api"}, remoteSrv),
	)
	m1.Finalize()
	obs1, _ := engine.Observe(ctx, h, m1, paths, reg)
	if _, err := engine.Apply(ctx, h, m1, engine.Compute(m1, obs1, reg), obs1.Previous, engine.Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}

	m2 := manifest.New("host1")
	_ = m2.Add(NewRole("keep", "pw2", []string{"api"}, remoteSrv))
	m2.Finalize()
	obs2, _ := engine.Observe(ctx, h, m2, paths, reg)
	if _, err := engine.Apply(ctx, h, m2, engine.Compute(m2, obs2, reg), obs2.Previous, engine.Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}
	if roles["old"] || !strings.Contains(strings.Join(dropEnv, " "), "PGPASSWORD=live-pg-password") {
		t.Fatalf("expected remote prune with live password: roles=%v env=%v", roles, dropEnv)
	}
}
