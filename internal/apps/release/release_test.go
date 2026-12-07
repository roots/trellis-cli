package release

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/host/hosttest"
)

func TestValidateRejectsTraversal(t *testing.T) {
	s := Spec{App: "../bad", ID: "1", Artifact: "/tmp/a.tgz"}
	if err := s.Validate(); err == nil {
		t.Fatal("expected error for invalid app name")
	}
	s2 := Spec{App: "api", ID: "1", Artifact: "/tmp/a.tgz", Shared: []Link{{Path: "../x", Target: "shared/.env"}}}
	if err := s2.Validate(); err == nil {
		t.Fatal("expected error for escaping shared path")
	}
}

func TestActivateHealthFailureRollsBack(t *testing.T) {
	h := hosttest.NewFake()
	var switchedTo []string
	var removed []string
	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		joined := strings.Join(cmd.Argv, " ")
		switch {
		case cmd.Argv[0] == "readlink":
			return []byte("releases/20260101-old\n"), true, nil
		case strings.Contains(joined, "current.new"):
			switchedTo = append(switchedTo, cmd.Argv[len(cmd.Argv)-1])
			return nil, true, nil
		case cmd.Argv[0] == "rm":
			removed = append(removed, cmd.Argv[len(cmd.Argv)-1])
			return nil, true, nil
		case cmd.Argv[0] == "check-fail":
			return nil, true, errors.New("unhealthy")
		default:
			return nil, true, nil
		}
	}

	err := Activate(context.Background(), h, Spec{
		App:      "api",
		Root:     "/srv/apps",
		ID:       "20260102-new",
		Artifact: "/tmp/api.tar.gz",
		Units:    []Unit{{Name: "app-api.service", Action: Restart}},
		Health:   &HealthCheck{Command: []string{"check-fail"}, TimeoutSeconds: 1, IntervalMS: 10},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "rolled back to 20260101-old") {
		t.Fatalf("expected rollback error, got %v", err)
	}
	if !slices.Equal(switchedTo, []string{"20260102-new", "20260101-old"}) {
		t.Fatalf("unexpected switches: %v", switchedTo)
	}
	if !slices.Contains(removed, "/srv/apps/api/releases/20260102-new") {
		t.Fatalf("expected broken release removed, got %v", removed)
	}
}

func TestActivateLoadsEnvFile(t *testing.T) {
	h := hosttest.NewFake()
	h.SetFile("/srv/apps/api/shared/.env", "# comment\nDATABASE_URL=\"postgres://u:p@127.0.0.1/db\"\nAPP_KEY='abc'\n", 0o600)
	var migrateEnv []string
	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		if len(cmd.Argv) >= 2 && cmd.Argv[0] == "bin/api" && cmd.Argv[1] == "migrate" {
			migrateEnv = cmd.Env
		}
		return nil, true, nil
	}
	err := Activate(context.Background(), h, Spec{
		App:      "api",
		Root:     "/srv/apps",
		ID:       "20260103-env",
		Artifact: "/tmp/api.tar.gz",
		EnvFile:  "shared/.env",
		Before:   []Command{{Name: "migrate", Argv: []string{"bin/api", "migrate"}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"DATABASE_URL=postgres://u:p@127.0.0.1/db", "APP_KEY=abc", "APP_NAME=api"} {
		if !slices.Contains(migrateEnv, want) {
			t.Errorf("missing %q in migrate env %v", want, migrateEnv)
		}
	}
}
