package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/roots/trellis-cli/v2/internal/agent"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/content"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/release"
)

// Server is an environment's server, logged in to with its agent
// installed.
type Server struct {
	// Name is the server for output: its host, with the environment's name
	// when they differ (a development VM).
	Name   string
	Target Target
	Binary Binary
}

// Session talks to environments' servers. It returns what the agent
// reports and never prints: progress goes to the callbacks callers pass.
type Session struct {
	SSH *SSH
	// FindBinary returns the agent binary for a server architecture.
	FindBinary func(arch string) (Binary, error)
	// Host and Port override the environment's address (e.g. a local VM).
	Host string
	Port int
	// User logs in: root to provision, web to deploy, or another user
	// with passwordless sudo (a Lima VM's).
	User string
	// RunAs runs the agent as this user instead of root: deploys and
	// rollbacks run as web.
	RunAs string
}

// Connect logs in to env's server, checks how to get root, and makes sure
// the agent is installed.
func (s *Session) Connect(ctx context.Context, env *config.Environment) (*Server, error) {
	host, port := env.Host, env.Port
	if s.Host != "" {
		host = s.Host
	}
	if s.Port != 0 {
		port = s.Port
	}
	if host == "" {
		return nil, fmt.Errorf("environment %s has no host", env.Name)
	}
	srv := &Server{Name: env.ServerName()}
	if srv.Name != host {
		srv.Name += " " + host
	}
	t, err := s.SSH.Connect(ctx, host, port, s.User)
	if err != nil {
		return nil, err
	}
	t.RunAs = s.RunAs
	if t.User != t.RunAs && t.User != "root" {
		if err := s.SSH.CheckSudo(ctx, t); err != nil {
			return nil, err
		}
	}
	srv.Target = t
	arch, err := s.SSH.Arch(ctx, t)
	if err != nil {
		return nil, err
	}
	if srv.Binary, err = s.FindBinary(arch); err != nil {
		return nil, err
	}
	if err := s.SSH.EnsureAgent(ctx, t, srv.Binary); err != nil {
		return nil, err
	}
	return srv, nil
}

// call runs one agent request. Events go to onEvent (if set); the result
// message goes to onResult.
func (s *Session) call(ctx context.Context, srv *Server, req agent.Request, onEvent func(engine.Event), onResult func(agent.Message)) error {
	err := s.SSH.Call(ctx, srv.Target, srv.Binary, req, func(m agent.Message) {
		switch m.Type {
		case "event":
			if onEvent != nil && m.Event != nil {
				onEvent(*m.Event)
			}
		case "plan", "result":
			onResult(m)
		}
	})
	if err != nil {
		return fmt.Errorf("%s: %w", srv.Name, err)
	}
	return nil
}

// Plan asks the agent what applying m would change.
func (s *Session) Plan(ctx context.Context, srv *Server, m *manifest.Manifest) (*engine.Plan, error) {
	var plan *engine.Plan
	err := s.call(ctx, srv, agent.Request{Mode: agent.ModePlan, Manifest: m}, nil, func(msg agent.Message) {
		if msg.Plan != nil {
			plan = msg.Plan
		}
	})
	if err == nil && plan == nil {
		err = fmt.Errorf("%s: the agent returned no plan", srv.Name)
	}
	return plan, err
}

// Apply applies m. The agent refuses unless its plan is the one approved
// (expect is its hash): the server changed in between.
func (s *Session) Apply(ctx context.Context, srv *Server, m *manifest.Manifest, expect string, onEvent func(engine.Event)) (*engine.Result, error) {
	if expect == "" {
		return nil, errors.New("apply needs the hash of the approved plan")
	}
	var res *engine.Result
	err := s.call(ctx, srv, agent.Request{Mode: agent.ModeApply, Manifest: m, Expect: expect}, onEvent, func(msg agent.Message) {
		res = msg.Result
	})
	if err == nil && res == nil {
		err = fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	return res, err
}

// Upgrade runs unattended-upgrades on the server now.
func (s *Session) Upgrade(ctx context.Context, srv *Server, m *manifest.Manifest, onEvent func(engine.Event)) (*engine.UpgradeResult, error) {
	var res *engine.UpgradeResult
	err := s.call(ctx, srv, agent.Request{Mode: agent.ModeUpgrade, Manifest: m}, onEvent, func(msg agent.Message) {
		res = msg.Upgrade
	})
	if err == nil && res == nil {
		err = fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	return res, err
}

// Reboot reboots srv, unless an apply, a deploy or an import is running,
// and returns the boot it's leaving. The shared connection goes with it.
func (s *Session) Reboot(ctx context.Context, srv *Server) (string, error) {
	var res *agent.RebootResult
	err := s.call(ctx, srv, agent.Request{Mode: agent.ModeReboot}, nil, func(msg agent.Message) {
		res = msg.Reboot
	})
	if err == nil && res == nil {
		err = fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	if err != nil {
		return "", err
	}
	s.SSH.CloseShared(ctx, srv.Target)
	return res.BootID, nil
}

// WaitForBoot waits until srv is back from the boot it left (from) and has
// finished booting, trying every two seconds until ctx ends. It returns the
// system's state: running, or degraded when a unit failed. onTry hears each
// try: nil while the old boot is still shutting down, or why the server
// didn't answer.
func (s *Session) WaitForBoot(ctx context.Context, srv *Server, from string, onTry func(err error)) (string, error) {
	for {
		id, state, err := s.SSH.BootID(ctx, srv.Target)
		if err == nil && id != from {
			return state, nil
		}
		if onTry != nil {
			onTry(err)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// Status reports the server's health and sites' releases, with a plan for
// m when it's given and no apply or deploy is running.
func (s *Session) Status(ctx context.Context, srv *Server, m *manifest.Manifest, sites []string) (*agent.StatusResult, *engine.Plan, error) {
	var res *agent.StatusResult
	var plan *engine.Plan
	err := s.call(ctx, srv, agent.Request{Mode: agent.ModeStatus, Manifest: m, Sites: sites}, nil, func(msg agent.Message) {
		if msg.Plan != nil {
			plan = msg.Plan
		}
		if msg.Status != nil {
			res = msg.Status
		}
	})
	if err == nil && res == nil {
		err = fmt.Errorf("%s: the agent returned no status", srv.Name)
	}
	return res, plan, err
}

// Export writes a site's database to out. What's written is whole only
// when there's no error.
func (s *Session) Export(ctx context.Context, srv *Server, req content.ExportRequest, out io.Writer) (*content.Exported, error) {
	var res *content.Exported
	err := s.SSH.Stream(ctx, srv.Target, srv.Binary, agent.Request{Mode: agent.ModeExport, Export: &req}, nil, out, func(m agent.Message) {
		if m.Export != nil {
			res = m.Export
		}
	})
	if err == nil && res == nil {
		err = errors.New("the agent returned no result")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", srv.Name, err)
	}
	return res, nil
}

// Import replaces a site's database with the dump in. An error reading in
// leaves the site as it was, as any other does.
func (s *Session) Import(ctx context.Context, srv *Server, req content.ImportRequest, in io.Reader, onEvent func(engine.Event)) (*content.Imported, error) {
	var res *content.Imported
	err := s.SSH.Stream(ctx, srv.Target, srv.Binary, agent.Request{Mode: agent.ModeImport, Import: &req}, in, nil, func(m agent.Message) {
		if m.Event != nil && onEvent != nil {
			onEvent(*m.Event)
		}
		if m.Import != nil {
			res = m.Import
		}
	})
	if err == nil && res == nil {
		err = errors.New("the agent returned no result")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", srv.Name, err)
	}
	return res, nil
}

// Undo goes back to a site's database before the last import.
func (s *Session) Undo(ctx context.Context, srv *Server, req content.UndoRequest, onEvent func(engine.Event)) (*content.Undone, error) {
	var res *content.Undone
	err := s.call(ctx, srv, agent.Request{Mode: agent.ModeUndo, Undo: &req}, onEvent, func(m agent.Message) { res = m.Undo })
	if err == nil && res == nil {
		err = fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	return res, err
}

// Artifact is a built release to upload.
type Artifact struct {
	Data   []byte
	SHA256 string
	Path   string // content-addressed path on the server
}

// Deploy uploads art (unless the server has it) and activates spec.
func (s *Session) Deploy(ctx context.Context, srv *Server, art Artifact, spec release.Spec, onEvent func(engine.Event)) (*agent.ReleaseResult, error) {
	if err := s.SSH.Upload(ctx, srv.Target, art.Data, art.SHA256, art.Path); err != nil {
		return nil, fmt.Errorf("%s: upload: %w", srv.Name, err)
	}
	return s.release(ctx, srv, agent.Request{Mode: agent.ModeDeploy, Deploy: &spec}, onEvent)
}

// Rollback switches site back to its previous release, then reloads or
// restarts units.
func (s *Session) Rollback(ctx context.Context, srv *Server, site string, units []release.Unit, onEvent func(engine.Event)) (*agent.ReleaseResult, error) {
	return s.release(ctx, srv, agent.Request{Mode: agent.ModeRollback, Rollback: &agent.RollbackRequest{Site: site, Units: units}}, onEvent)
}

func (s *Session) release(ctx context.Context, srv *Server, req agent.Request, onEvent func(engine.Event)) (*agent.ReleaseResult, error) {
	var res *agent.ReleaseResult
	err := s.call(ctx, srv, req, onEvent, func(msg agent.Message) {
		res = msg.Release
	})
	if err == nil && res == nil {
		err = fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	return res, err
}
