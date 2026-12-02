package ops

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/project"
	"github.com/roots/trellis-cli/v2/internal/remote"
)

// Target is an environment's server: compiled, connected and planned.
type Target struct {
	Environment string            `json:"environment"`
	Server      string            `json:"server"`
	Plan        *engine.Plan      `json:"plan"`
	Compiled    *project.Compiled `json:"-"`
	session     *remote.Session
	server      *remote.Server
}

// Changes counts the plan's changes.
func (t *Target) Changes() int { return len(t.Plan.Actions) }

// Plan compiles each environment (one at a time: decrypting secrets may
// ask for a passphrase), then connects to their servers and asks each for
// a plan, all at once.
func Plan(ctx context.Context, f *app.Factory, envs []string) ([]*Target, error) {
	targets := make([]*Target, len(envs))
	for i, env := range envs {
		c, err := f.Compile(env)
		if err != nil {
			return nil, err
		}
		targets[i] = &Target{Environment: env, Compiled: c}
	}
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() {
			s, srv, err := f.Session(ctx, t.Compiled.Env, app.Admin)
			if err != nil {
				errs[i] = fmt.Errorf("%s: %w", t.Environment, err)
				return
			}
			t.session, t.server, t.Server = s, srv, srv.Name
			if t.Plan, err = s.Plan(ctx, srv, t.Compiled.Manifest); err != nil {
				errs[i] = fmt.Errorf("%s: %w", t.Environment, err)
			}
		})
	}
	wg.Wait()
	return targets, errors.Join(errs...)
}

// Applied is one environment's apply.
type Applied struct {
	Environment string `json:"environment"`
	Server      string `json:"server"`
	Generation  int    `json:"generation"`
	Changed     int    `json:"changed"`
	// Upgradable are packages with updates waiting after a server's first
	// apply, which `trellis server update` installs now.
	Upgradable []string `json:"upgradable,omitempty"`
}

// Apply applies each target's approved plan, in order, stopping at the
// first failure (staging before production). Targets without changes are
// skipped.
func Apply(ctx context.Context, targets []*Target, onEvent func(*Target, engine.Event)) ([]Applied, error) {
	var done []Applied
	for _, t := range targets {
		if t.Plan.Empty() {
			continue
		}
		res, err := t.session.Apply(ctx, t.server, t.Compiled.Manifest, t.Plan.Hash(), func(e engine.Event) { onEvent(t, e) })
		if err != nil {
			return done, fmt.Errorf("%s: %w", t.Environment, err)
		}
		a := Applied{Environment: t.Environment, Server: t.Server, Generation: res.Generation, Changed: res.Changed}
		// A fresh image is usually behind, and the nightly run would take
		// until the next morning.
		if t.Plan.Generation == 1 {
			a.Upgradable = t.Plan.Upgradable
		}
		done = append(done, a)
	}
	return done, nil
}
