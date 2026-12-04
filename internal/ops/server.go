package ops

import (
	"context"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/engine"
)

// Updated is what server update reports.
type Updated struct {
	Environment string `json:"environment"`
	Server      string `json:"server"`
	*engine.UpgradeResult
}

// ServerUpdate installs waiting package updates on env's server now (what
// unattended-upgrades would install, whatever auto_updates says).
func ServerUpdate(ctx context.Context, f *app.Factory, env string, onEvent func(engine.Event)) (*Updated, error) {
	c, err := f.Compile(env)
	if err != nil {
		return nil, err
	}
	s, srv, err := f.Session(ctx, c.Env, app.Admin)
	if err != nil {
		return nil, err
	}
	res, err := s.Upgrade(ctx, srv, c.Manifest, onEvent)
	if err != nil {
		return nil, err
	}
	return &Updated{Environment: env, Server: f.ServerLabel(c.Env), UpgradeResult: res}, nil
}
