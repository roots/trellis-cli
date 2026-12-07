package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/project"
	"github.com/roots/trellis-cli/v2/internal/remote"
)

// Target is an environment's server: compiled, connected and planned.
type Target struct {
	Environment string       `json:"environment"`
	Server      string       `json:"server"`
	PlanHash    string       `json:"plan_hash,omitempty"`
	Plan        *engine.Plan `json:"plan"`
	// Generates are the sites that need secrets generated, which apply does.
	Generates []string          `json:"generates,omitempty"`
	Compiled  *project.Compiled `json:"-"`
	session   *remote.Session
	server    *remote.Server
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
		targets[i] = &Target{Environment: env, Compiled: c, Generates: c.GeneratedFor()}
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
			t.session, t.server, t.Server = s, srv, f.ServerLabel(t.Compiled.Env)
			if err := checkServer(t.Compiled.Env, srv.Target.OS(), srv.Target.Memory()); err != nil {
				errs[i] = err // it names the environment
				return
			}
			if t.Plan, err = s.Plan(ctx, srv, t.Compiled.Manifest); err != nil {
				errs[i] = fmt.Errorf("%s: %w", t.Environment, err)
				return
			}
			t.PlanHash = t.Plan.Hash()
		})
	}
	wg.Wait()
	return targets, errors.Join(errs...)
}

// Blocked is why the plan mustn't be applied (nil: it can be).
func (t *Target) Blocked(f *app.Factory) error {
	if len(t.Generates) == 0 || t.Environment == config.DevelopmentEnv {
		return nil
	}
	if !t.Compiled.Secrets.Exists && t.Plan.Generation > 1 {
		return app.Errorf("%s has been applied before, but its secrets file (%s) isn't here: new secrets would replace its databases' passwords and its sites' salts", t.Environment, t.Compiled.Secrets.Path).
			WithHint("get the file back (from git?), or run `trellis secrets init %s` if you mean to replace them", t.Environment)
	}
	if f.CI() { // a job's checkout goes away, and the secrets with it
		return app.Errorf("%s has no secrets for %s yet, and CI can't keep new ones", t.Environment, strings.Join(t.Generates, " and ")).
			WithHint("run `trellis secrets init %s` on your machine and commit its secrets file", t.Environment)
	}
	return nil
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

// ApplyProgress reports an apply's steps as they happen.
type ApplyProgress struct {
	// Expect, if set, overrides the approved plan hash sent to the agent.
	Expect string
	Step   func(format string, args ...any)
	Event  func(*Target, engine.Event)
}

// Apply applies each target's approved plan, in order, stopping at the
// first failure (staging before production). Targets without changes are
// skipped. A new site's secrets are generated and kept in the environment's
// secrets file first, so a server never has any the project doesn't.
func Apply(ctx context.Context, f *app.Factory, targets []*Target, progress ApplyProgress) ([]Applied, error) {
	for _, t := range targets {
		if err := t.Blocked(f); err != nil {
			return nil, err
		}
	}
	var done []Applied
	for _, t := range targets {
		if t.Plan.Empty() {
			continue
		}
		if len(t.Generates) > 0 {
			if err := saveGenerated(f, t, progress); err != nil {
				return done, fmt.Errorf("%s: %w", t.Environment, err)
			}
		}
		expect := t.Plan.Hash()
		if progress.Expect != "" {
			expect = progress.Expect
		}
		res, err := t.session.Apply(ctx, t.server, t.Compiled.Manifest, expect, func(e engine.Event) { progress.Event(t, e) })
		if err != nil {
			if cerr := certFailure(ctx, f, t, err); cerr != err {
				return done, cerr
			}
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

func saveGenerated(f *app.Factory, t *Target, progress ApplyProgress) error {
	p, err := f.Project()
	if err != nil {
		return err
	}
	path, warnings, err := p.SaveGenerated(t.Compiled, f.Keys())
	for _, w := range warnings {
		f.Warn("%s", w)
	}
	if err != nil {
		return err
	}
	progress.Step("Generated secrets for %s in %s: commit it.", strings.Join(t.Generates, " and "), path)
	return nil
}
