package mariadb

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

func TestMariaDBProviderConvergeAndWarnOnDatabasePrune(t *testing.T) {
	ctx := context.Background()
	h := hosttest.NewFake()
	dbs := map[string]bool{}
	users := map[string]bool{}
	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		if len(cmd.Argv) == 0 || cmd.Argv[0] != "mariadb" {
			return nil, false, nil
		}
		sql := string(cmd.Stdin)
		switch {
		case strings.Contains(sql, "information_schema.SCHEMATA"):
			var out strings.Builder
			for db := range dbs {
				out.WriteString("db " + db + "\n")
			}
			for u := range users {
				out.WriteString("user " + u + "\n")
			}
			return []byte(out.String()), true, nil
		case strings.Contains(sql, "CREATE DATABASE"):
			dbs["app_prod"] = true
			return nil, true, nil
		case strings.Contains(sql, "CREATE USER"):
			users["app@localhost"] = true
			return nil, true, nil
		case strings.Contains(sql, "DROP USER"):
			delete(users, "app@localhost")
			return nil, true, nil
		}
		return nil, true, nil
	}

	paths := state.MustPaths("testcore")
	reg := engine.NewRegistry(NewProvider())

	m1 := manifest.New("host1")
	_ = m1.Add(
		NewDatabase("app_prod", nil),
		NewUser("app", "localhost", "s3cr3t'pw", []string{"app_prod"}, nil),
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
	if !dbs["app_prod"] || !users["app@localhost"] {
		t.Fatalf("expected db and user created: dbs=%v users=%v", dbs, users)
	}

	// Second apply is a no-op.
	obs2, _ := engine.Observe(ctx, h, m1, paths, reg)
	if p2 := engine.Compute(m1, obs2, reg); !p2.Empty() {
		t.Fatalf("expected empty plan, got %+v", p2.Actions)
	}

	// Removing both: database warns (never dropped), user prunes.
	m2 := manifest.New("host1")
	m2.Finalize()
	obs3, _ := engine.Observe(ctx, h, m2, paths, reg)
	p3 := engine.Compute(m2, obs3, reg)
	if len(p3.Actions) != 1 || p3.Actions[0].Op != engine.OpPrune || p3.Actions[0].Resource.Kind != KindUser {
		t.Fatalf("expected only user prune, got %+v", p3.Actions)
	}
	if len(p3.Warnings) == 0 || !strings.Contains(p3.Warnings[0], "app_prod") {
		t.Fatalf("expected warning about kept database, got %v", p3.Warnings)
	}
	if _, err := engine.Apply(ctx, h, m2, p3, obs3.Previous, engine.Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}
	if !dbs["app_prod"] || users["app@localhost"] {
		t.Fatalf("expected db kept and user dropped: dbs=%v users=%v", dbs, users)
	}
}

func TestMariaDBRemoteUserPruneUsesLiveCredentials(t *testing.T) {
	ctx := context.Background()
	h := hosttest.NewFake()
	users := map[string]bool{}
	var dropEnv []string
	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		if len(cmd.Argv) == 0 || cmd.Argv[0] != "mariadb" {
			return nil, false, nil
		}
		for _, e := range cmd.Env {
			if strings.Contains(e, manifest.RedactedPrefix) {
				t.Fatalf("mariadb called with redacted password in env: %v", cmd.Env)
			}
		}
		sql := string(cmd.Stdin)
		switch {
		case strings.Contains(sql, "information_schema.SCHEMATA"):
			var out strings.Builder
			for u := range users {
				out.WriteString("user " + u + "\n")
			}
			return []byte(out.String()), true, nil
		case strings.Contains(sql, "CREATE USER IF NOT EXISTS 'old'"):
			users["old@%"] = true
		case strings.Contains(sql, "CREATE USER IF NOT EXISTS 'keep'"):
			users["keep@%"] = true
		case strings.Contains(sql, "DROP USER IF EXISTS 'old'"):
			dropEnv = cmd.Env
			delete(users, "old@%")
		}
		return nil, true, nil
	}

	paths := state.MustPaths("testcore")
	reg := engine.NewRegistry(NewProvider())
	remoteSrv := &Server{Host: "db.internal", Port: 3306, User: "admin", Password: "live-admin-password", TLS: true}

	m1 := manifest.New("host1")
	_ = m1.Add(
		NewUser("old", "%", "pw1", []string{"app"}, remoteSrv),
		NewUser("keep", "%", "pw2", []string{"app"}, remoteSrv),
	)
	m1.Finalize()
	obs1, _ := engine.Observe(ctx, h, m1, paths, reg)
	if _, err := engine.Apply(ctx, h, m1, engine.Compute(m1, obs1, reg), obs1.Previous, engine.Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}

	// Remove "old" while "keep" still carries live remote credentials.
	m2 := manifest.New("host1")
	_ = m2.Add(NewUser("keep", "%", "pw2", []string{"app"}, remoteSrv))
	m2.Finalize()
	obs2, _ := engine.Observe(ctx, h, m2, paths, reg)
	if _, err := engine.Apply(ctx, h, m2, engine.Compute(m2, obs2, reg), obs2.Previous, engine.Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}
	if users["old@%"] || !strings.Contains(strings.Join(dropEnv, " "), "MYSQL_PWD=live-admin-password") {
		t.Fatalf("expected remote prune with live password: users=%v env=%v", users, dropEnv)
	}
}
