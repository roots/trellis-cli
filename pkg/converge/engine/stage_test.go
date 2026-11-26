package engine_test

import (
	"context"
	"slices"
	"testing"

	"github.com/roots/trellis-cli/pkg/converge/config"
	"github.com/roots/trellis-cli/pkg/converge/engine"
)

// Apply announces a stage before any event that belongs to it, so clients
// can group progress.
func TestApplyAnnouncesStages(t *testing.T) {
	m := compileEnv(t, "minimal", "production", nil)
	h := newFake()
	p, obs := plan(t, h, m)

	var events []engine.Event
	opts := engine.Options{Log: func(e engine.Event) { events = append(events, e) }}
	if _, err := engine.Apply(context.Background(), h, m, p, obs.Previous, opts); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(events) == 0 || events[0].Op != engine.OpStage {
		t.Fatalf("first event isn't a stage: %+v", events)
	}

	known := []string{"repos", "packages", "identity", "files", "certs", "data", "services", "exec", "prune"}
	var stages []string
	current := ""
	for _, e := range events {
		if e.Op == engine.OpStage {
			if !slices.Contains(known, e.Target) {
				t.Errorf("unknown stage %q", e.Target)
			}
			if e.Target == current {
				t.Errorf("stage %q announced twice in a row", e.Target)
			}
			current = e.Target
			stages = append(stages, current)
			continue
		}
		switch e.Op {
		case "install", "fetch":
			if current != "packages" {
				t.Errorf("%s %s in stage %q", e.Op, e.Target, current)
			}
		case "start", "notify":
			if current != "services" {
				t.Errorf("%s %s in stage %q", e.Op, e.Target, current)
			}
		}
	}
	// A fresh server: packages start their daemons once their config is in
	// place, before the databases they serve are created.
	want := []string{"repos", "packages", "identity", "files", "certs", "services", "data"}
	if len(stages) < len(want) || !slices.Equal(stages[:len(want)], want) {
		t.Errorf("stages = %v, want prefix %v", stages, want)
	}

	// Pruning a removed site's resources is its own stage.
	h2 := newFake()
	converge(t, h2, compileEnv(t, "full", "production", nil))
	without := compileEnv(t, "full", "production", func(e *config.Environment) { e.Sites = e.Sites[:1] })
	p2, obs2 := plan(t, h2, without)
	var pruneEvents []engine.Event
	stageNow := ""
	if _, err := engine.Apply(context.Background(), h2, without, p2, obs2.Previous, engine.Options{Log: func(e engine.Event) {
		if e.Op == engine.OpStage {
			stageNow = e.Target
		} else if e.Op == "prune" && stageNow != "prune" {
			t.Errorf("prune %s in stage %q", e.Target, stageNow)
		} else if e.Op == "prune" {
			pruneEvents = append(pruneEvents, e)
		}
	}}); err != nil {
		t.Fatalf("apply without a site: %v", err)
	}
	if len(pruneEvents) == 0 {
		t.Error("removing a site pruned nothing")
	}

	// A no-op run has nothing to announce.
	p, obs = plan(t, h, m)
	events = nil
	if _, err := engine.Apply(context.Background(), h, m, p, obs.Previous, opts); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("no-op apply logged %+v", events)
	}
}
