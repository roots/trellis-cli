package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/content"
	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay/modules"
)

// Server is an environment's connected host with its content-addressed agent ready.
type Server struct {
	Name   string
	Target Target
	Binary Binary
}

// StatusResult combines core/v1 StatusResult with unpacked Layer 2 apps status.
type StatusResult struct {
	agent.StatusResult
	Sites []release.AppStatus
}

// Session talks to environments' servers through the core/v1 agent protocol.
type Session struct {
	SSH        *SSH
	FindBinary func(arch string) (Binary, error)
	Host       string
	Port       int
	User       string
	RunAs      string
}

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

func mustPayload(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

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

func (s *Session) Apply(ctx context.Context, srv *Server, m *manifest.Manifest, expect string, onEvent func(engine.Event)) (*engine.Result, error) {
	if expect == "" {
		return nil, errors.New("apply needs the hash of the approved plan")
	}
	var raw json.RawMessage
	err := s.call(ctx, srv, agent.Request{Mode: agent.ModeApply, Manifest: m, Expect: expect}, onEvent, func(msg agent.Message) {
		if msg.Type == "result" {
			raw = msg.Result
		}
	})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	var res engine.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *Session) Upgrade(ctx context.Context, srv *Server, _ *manifest.Manifest, onEvent func(engine.Event)) (*modules.UpgradeResult, error) {
	var raw json.RawMessage
	err := s.call(ctx, srv, agent.Request{Mode: modules.ModeHostUpgrade}, onEvent, func(msg agent.Message) {
		if msg.Type == "result" {
			raw = msg.Result
		}
	})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	var res modules.UpgradeResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *Session) Reboot(ctx context.Context, srv *Server) (string, error) {
	var raw json.RawMessage
	err := s.call(ctx, srv, agent.Request{Mode: modules.ModeHostReboot}, nil, func(msg agent.Message) {
		if msg.Type == "result" {
			raw = msg.Result
		}
	})
	if err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	var res modules.RebootResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	s.SSH.CloseShared(ctx, srv.Target)
	return res.BootID, nil
}

func (s *Session) WaitForBoot(ctx context.Context, srv *Server, from string, onTry func(err error)) (string, error) {
	for {
		id, sysState, err := s.SSH.BootID(ctx, srv.Target)
		if err == nil && id != from {
			return sysState, nil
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

func (s *Session) Status(ctx context.Context, srv *Server, m *manifest.Manifest, sites []string) (*StatusResult, *engine.Plan, error) {
	var raw json.RawMessage
	var plan *engine.Plan
	payload := mustPayload(release.StatusPayload{Root: "/srv/www", Apps: sites})
	err := s.call(ctx, srv, agent.Request{Mode: agent.ModeStatus, Manifest: m, Payload: payload}, nil, func(msg agent.Message) {
		if msg.Plan != nil {
			plan = msg.Plan
		}
		if msg.Type == "result" {
			raw = msg.Result
		}
	})
	if err != nil {
		return nil, nil, err
	}
	if len(raw) == 0 {
		return nil, nil, fmt.Errorf("%s: the agent returned no status", srv.Name)
	}
	var coreSt agent.StatusResult
	if err := json.Unmarshal(raw, &coreSt); err != nil {
		return nil, nil, err
	}
	res := &StatusResult{StatusResult: coreSt}
	if appsRaw, ok := coreSt.Extensions["apps"]; ok {
		if b, err := json.Marshal(appsRaw); err == nil {
			_ = json.Unmarshal(b, &res.Sites)
		}
	}
	return res, plan, nil
}

func (s *Session) Export(ctx context.Context, srv *Server, req content.ExportRequest, out io.Writer) (*content.Exported, error) {
	var raw json.RawMessage
	err := s.SSH.Stream(ctx, srv.Target, srv.Binary, agent.Request{Mode: content.ModeExport, Payload: mustPayload(req)}, nil, out, func(m agent.Message) {
		if m.Type == "result" {
			raw = m.Result
		}
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", srv.Name, err)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	var res content.Exported
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *Session) Import(ctx context.Context, srv *Server, req content.ImportRequest, in io.Reader, onEvent func(engine.Event)) (*content.Imported, error) {
	var raw json.RawMessage
	err := s.SSH.Stream(ctx, srv.Target, srv.Binary, agent.Request{Mode: content.ModeImport, Payload: mustPayload(req)}, in, nil, func(m agent.Message) {
		if m.Event != nil && onEvent != nil {
			onEvent(*m.Event)
		}
		if m.Type == "result" {
			raw = m.Result
		}
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", srv.Name, err)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	var res content.Imported
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *Session) Undo(ctx context.Context, srv *Server, req content.UndoRequest, onEvent func(engine.Event)) (*content.Undone, error) {
	var raw json.RawMessage
	err := s.call(ctx, srv, agent.Request{Mode: content.ModeUndo, Payload: mustPayload(req)}, onEvent, func(m agent.Message) {
		if m.Type == "result" {
			raw = m.Result
		}
	})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	var res content.Undone
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// Artifact is a built release to upload.
type Artifact struct {
	Data   []byte
	SHA256 string
	Path   string
}

func (s *Session) Deploy(ctx context.Context, srv *Server, art Artifact, spec release.Spec, onEvent func(engine.Event)) (*release.Result, error) {
	if err := s.SSH.Upload(ctx, srv.Target, art.Data, art.SHA256, art.Path); err != nil {
		return nil, fmt.Errorf("%s: upload: %w", srv.Name, err)
	}
	return s.runRelease(ctx, srv, agent.Request{Mode: release.ModeDeploy, Payload: mustPayload(spec)}, onEvent)
}

func (s *Session) Rollback(ctx context.Context, srv *Server, site string, units []release.Unit, onEvent func(engine.Event)) (*release.Result, error) {
	spec := release.RollbackSpec{App: site, Root: "/srv/www", Units: units}
	return s.runRelease(ctx, srv, agent.Request{Mode: release.ModeRollback, Payload: mustPayload(spec)}, onEvent)
}

func (s *Session) runRelease(ctx context.Context, srv *Server, req agent.Request, onEvent func(engine.Event)) (*release.Result, error) {
	var raw json.RawMessage
	err := s.call(ctx, srv, req, onEvent, func(msg agent.Message) {
		if msg.Type == "result" {
			raw = msg.Result
		}
	})
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: the agent returned no result", srv.Name)
	}
	var res release.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
