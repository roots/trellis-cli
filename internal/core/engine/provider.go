// Package engine implements core/v1 host observation, pure planning, 6-phase
// convergence, and single-pass Provider dispatch (docs/spec/01-core.md).
package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// PruneAction controls how a previously owned extension resource is handled
// when it is no longer in the desired manifest.
type PruneAction int

const (
	PruneDelete PruneAction = iota // schedule OpPrune and call Provider.Prune
	PruneWarn                      // keep live state and add Message to plan warnings
	PruneKeep                      // keep silently (like exec)
)

// PruneDecision is returned by Provider.PrunePolicy.
type PruneDecision struct {
	Action  PruneAction
	Message string
}

// Provider handles one <namespace>/<type> family of extension resources
// compiled into an agent binary (core/v1 Section 9). Providers are strictly
// single-pass and registered explicitly via Registry.
type Provider interface {
	Namespace() string
	Validate(r *manifest.Resource) error
	OwnedPaths(r *manifest.Resource) []string
	Observe(ctx context.Context, h host.Host, resources []manifest.Resource) (map[manifest.ID]any, error)
	Diff(desired *manifest.Resource, observed any, prev *state.Generation) (Op, []string)
	PrunePolicy(prev *manifest.Resource, desired *manifest.Manifest, observed any) PruneDecision
	Apply(ctx context.Context, h host.Host, a Action) error
	Prune(ctx context.Context, h host.Host, r manifest.Resource, desired *manifest.Manifest, claimed func(path string) bool) error
}

// Registry maps extension provider namespaces to their Provider.
type Registry struct {
	providers map[string]Provider
}

// NewRegistry returns a Registry containing providers. Duplicate namespaces
// panic because registration is static program wiring.
func NewRegistry(providers ...Provider) *Registry {
	r := &Registry{providers: make(map[string]Provider, len(providers))}
	for _, p := range providers {
		if p == nil {
			continue
		}
		ns := p.Namespace()
		if _, dup := r.providers[ns]; dup {
			panic("engine: duplicate provider namespace " + ns)
		}
		r.providers[ns] = p
	}
	return r
}

// Get returns the Provider for ns, or nil.
func (r *Registry) Get(ns string) Provider {
	if r == nil {
		return nil
	}
	return r.providers[ns]
}

// Namespaces returns all registered provider namespaces in sorted order.
func (r *Registry) Namespaces() []string {
	if r == nil || len(r.providers) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.providers))
	for ns := range r.providers {
		out = append(out, ns)
	}
	slices.Sort(out)
	return out
}

// MissingProviders returns any required provider namespaces in m not
// registered in r.
func (r *Registry) MissingProviders(m *manifest.Manifest) []string {
	var missing []string
	for _, ns := range m.RequiredProviders() {
		if r.Get(ns) == nil {
			missing = append(missing, ns)
		}
	}
	return missing
}

// ValidateManifest validates m including provider-specific validation and
// provider OwnedPaths collision checks.
func (r *Registry) ValidateManifest(m *manifest.Manifest) error {
	if missing := r.MissingProviders(m); len(missing) > 0 {
		return &ProviderMissingError{Missing: missing}
	}
	if err := m.Validate(r.OwnedPathsFn()); err != nil {
		return err
	}
	for i := range m.Resources {
		res := &m.Resources[i]
		if ns := res.Kind.Namespace(); ns != "" {
			if err := r.Get(ns).Validate(res); err != nil {
				return fmt.Errorf("%s: %w", res.ID(), err)
			}
		}
	}
	return nil
}

// OwnedPathsFn returns a callback resolving owned filesystem paths for any
// extension resource registered in r.
func (r *Registry) OwnedPathsFn() func(*manifest.Resource) []string {
	return func(res *manifest.Resource) []string {
		if ns := res.Kind.Namespace(); ns != "" {
			if p := r.Get(ns); p != nil {
				return p.OwnedPaths(res)
			}
		}
		return nil
	}
}

// ProviderMissingError indicates the agent lacks one or more providers
// required by a manifest.
type ProviderMissingError struct {
	Missing []string
}

func (e *ProviderMissingError) Error() string {
	return "agent is missing required provider(s): " + strings.Join(e.Missing, ", ")
}

// CheckFailedError indicates a notification check command failed and
// triggering files were restored.
type CheckFailedError struct {
	Check    []string
	Restored int
	Err      error
}

func (e *CheckFailedError) Error() string {
	return fmt.Sprintf("check `%s` failed; restored %d file(s): %v",
		strings.Join(e.Check, " "), e.Restored, e.Err)
}

func (e *CheckFailedError) Unwrap() error { return e.Err }
