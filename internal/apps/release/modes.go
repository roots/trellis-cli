package release

import (
	"context"
	"encoding/json"
	"path"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

const (
	ModeDeploy   = "release/deploy"
	ModeRollback = "release/rollback"
	LockName     = "release"
)

// Result answers release/deploy and release/rollback.
type Result struct {
	From string `json:"from,omitempty"`
	To   string `json:"to"`
}

var releaseLock = agent.LockSpec{
	Kind:               agent.LockSecondary,
	Name:               LockName,
	ExclusiveWithApply: true,
	Unprivileged:       true,
}

// DeployMode returns the core/v1 ModeHandler for release/deploy.
func DeployMode() agent.ModeHandler { return deployHandler{} }

type deployHandler struct{}

func (deployHandler) Mode() string             { return ModeDeploy }
func (deployHandler) LockSpec() agent.LockSpec { return releaseLock }

func (deployHandler) Handle(ctx context.Context, env agent.ModeEnv, payload json.RawMessage) (any, error) {
	var spec Spec
	if err := json.Unmarshal(payload, &spec); err != nil {
		return nil, agent.NewError(agent.CodeInvalidRequest, "decode release spec: "+err.Error(), "")
	}
	log := func(step, detail string) {
		env.Send(agent.Message{Type: "event", Event: &engine.Event{Op: "deploy", Target: step, Message: detail}})
	}
	from := Current(ctx, env.Host, spec.root(), spec.App)
	if err := Activate(ctx, env.Host, spec, log); err != nil {
		return nil, err
	}
	return &Result{From: from, To: spec.ID}, nil
}

// RollbackMode returns the core/v1 ModeHandler for release/rollback.
func RollbackMode() agent.ModeHandler { return rollbackHandler{} }

type rollbackHandler struct{}

func (rollbackHandler) Mode() string             { return ModeRollback }
func (rollbackHandler) LockSpec() agent.LockSpec { return releaseLock }

func (rollbackHandler) Handle(ctx context.Context, env agent.ModeEnv, payload json.RawMessage) (any, error) {
	var spec RollbackSpec
	if err := json.Unmarshal(payload, &spec); err != nil {
		return nil, agent.NewError(agent.CodeInvalidRequest, "decode rollback spec: "+err.Error(), "")
	}
	log := func(step, detail string) {
		env.Send(agent.Message{Type: "event", Event: &engine.Event{Op: "rollback", Target: step, Message: detail}})
	}
	from, to, err := Rollback(ctx, env.Host, spec, log)
	if err != nil {
		return nil, err
	}
	return &Result{From: from, To: to}, nil
}

// AppStatus is one entry returned by the apps StatusProbe (apps/v1 Section 5.3).
type AppStatus struct {
	Name     string `json:"name"`
	Current  string `json:"current"`
	Mounted  bool   `json:"mounted"`
	Releases int    `json:"releases"`
}

// StatusPayload is the optional payload passed inside status requests for the
// apps StatusProbe.
type StatusPayload struct {
	Root string   `json:"root,omitempty"`
	Apps []string `json:"apps,omitempty"`
}

// StatusProbe returns a core/v1 StatusProbe reporting app releases and disk
// usage for defaultRoot.
func StatusProbe(defaultRoot string) agent.StatusProbe {
	if defaultRoot == "" {
		defaultRoot = DefaultRoot
	}
	return appsProbe{defaultRoot: defaultRoot}
}

type appsProbe struct{ defaultRoot string }

func (appsProbe) Name() string { return "apps" }

func (p appsProbe) rootFor(payload json.RawMessage) (string, []string) {
	var sp StatusPayload
	if len(payload) > 0 {
		_ = json.Unmarshal(payload, &sp)
	}
	root := sp.Root
	if root == "" {
		root = p.defaultRoot
	}
	return root, sp.Apps
}

func (p appsProbe) ExtraDisks(payload json.RawMessage) []string {
	root, _ := p.rootFor(payload)
	return []string{root}
}

func (p appsProbe) Probe(ctx context.Context, h host.Host, _ state.Paths, payload json.RawMessage) (any, error) {
	root, apps := p.rootFor(payload)
	out := make([]AppStatus, 0, len(apps))
	for _, name := range apps {
		st := AppStatus{Name: name}
		dir := path.Join(root, name)
		if cur, err := h.Run(ctx, host.Cmd{Argv: []string{"readlink", "--", path.Join(dir, "current")}}); err == nil {
			st.Current = path.Base(strings.TrimSpace(string(cur)))
		} else if fi, err := h.Stat(path.Join(dir, "current"), false); err == nil && fi.Exists && fi.IsDir {
			st.Mounted = true
		}
		if ls, err := h.Run(ctx, host.Cmd{Argv: []string{"ls", "-1", "--", path.Join(dir, "releases")}}); err == nil {
			st.Releases = len(strings.Fields(string(ls)))
		}
		out = append(out, st)
	}
	return out, nil
}
