package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/overlay/modules"
	"github.com/roots/trellis-cli/v2/internal/ui"
)

// Updated is what server update reports.
type Updated struct {
	Environment string `json:"environment"`
	Server      string `json:"server"`
	*modules.UpgradeResult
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
	if err := checkServer(c.Env, srv.Target.OS(), srv.Target.Memory()); err != nil {
		return nil, err
	}
	res, err := s.Upgrade(ctx, srv, c.Manifest, onEvent)
	if err != nil {
		return nil, err
	}
	return &Updated{Environment: env, Server: f.ServerLabel(c.Env), UpgradeResult: res}, nil
}

// Rebooted is what server reboot reports.
type Rebooted struct {
	Environment string `json:"environment"`
	Server      string `json:"server"`
	// Seconds is how long the server took to come back.
	Seconds float64 `json:"seconds"`
	// State is the system's once it's booted: running, or degraded when a
	// unit failed.
	State string `json:"state"`
}

// RebootTimeout is how long a reboot waits for the server to come back.
const RebootTimeout = 5 * time.Minute

// ServerReboot reboots e's server, unless an apply, a deploy or an import
// is running, and waits for it to come back and finish booting.
func ServerReboot(ctx context.Context, f *app.Factory, e *config.Environment) (*Rebooted, error) {
	label := f.ServerLabel(e)
	st := f.IO.UI.Start("Reboot", label)
	s, srv, err := f.Session(ctx, e, app.Admin)
	if err != nil {
		st.Fail("couldn't connect to " + label)
		return nil, err
	}
	from, err := s.Reboot(ctx, srv)
	if err != nil {
		st.Fail("didn't reboot")
		return nil, err
	}
	start := f.Now()
	st.Update("rebooting")
	wait, cancel := context.WithTimeout(ctx, RebootTimeout)
	defer cancel()
	state, err := s.WaitForBoot(wait, srv, from, func(err error) {
		if err == nil {
			st.Update("shutting down")
			return
		}
		st.Update("waiting for it to come back")
		first, _, _ := strings.Cut(err.Error(), "\n")
		st.Detail(first)
	})
	if err != nil {
		st.Fail("didn't come back")
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, &app.Error{
				Message: fmt.Sprintf("%s didn't come back within %s", label, ui.Duration(RebootTimeout)),
				Hint:    "look at its console at your provider: it may be stuck booting, or waiting for something",
			}
		}
		return nil, err
	}
	took := f.Now().Sub(start)
	st.Done(label + " is back")
	return &Rebooted{Environment: e.Name, Server: label, Seconds: took.Seconds(), State: state}, nil
}
