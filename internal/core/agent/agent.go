// Package agent implements the core/v1 stateless NDJSON stdio wire protocol
// (docs/spec/01-core.md Section 11).
//
// Layer 0 supports three core modes (plan, apply, status) and explicit
// extension registries for higher-layer ModeHandlers and StatusProbes.
package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"

	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// Protocol is the core/v1 wire protocol version.
const Protocol = 1

// Core agent modes.
const (
	ModePlan   = "plan"
	ModeApply  = "apply"
	ModeStatus = "status"
)

// Request is one newline-terminated JSON request on stdin.
type Request struct {
	Protocol int                `json:"protocol"`
	Mode     string             `json:"mode"`
	Manifest *manifest.Manifest `json:"manifest,omitempty"`
	Expect   string             `json:"expect,omitempty"`
	Payload  json.RawMessage    `json:"payload,omitempty"`
}

// Capabilities advertises what this agent binary supports (core/v1 Section 11.3).
type Capabilities struct {
	Protocol  int      `json:"protocol"`
	Spec      string   `json:"spec"`
	Providers []string `json:"providers,omitempty"`
	Modes     []string `json:"modes"`
}

// StatusResult answers a core/v1 status request.
type StatusResult struct {
	engine.ServerStatus
	Capabilities Capabilities `json:"capabilities"`
	Busy         string       `json:"busy,omitempty"`
	PlanError    string       `json:"plan_error,omitempty"`
}

// Message is one NDJSON response line on stdout.
type Message struct {
	Type   string          `json:"type"` // plan, event, data, result, error
	Plan   *engine.Plan    `json:"plan,omitempty"`
	Event  *engine.Event   `json:"event,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Code   string          `json:"code,omitempty"`
	Error  string          `json:"error,omitempty"`
	Hint   string          `json:"hint,omitempty"`
}

// ModeEnv is passed to registered extension ModeHandlers.
type ModeEnv struct {
	Host  host.Host
	Paths state.Paths
	Send  func(Message)
	// In reads bytes following the JSON request line (for streaming extensions).
	In io.Reader
	// Out writes raw bytes directly to stdout (for streaming extensions after
	// sending a {"type":"data"} message).
	Out io.Writer
}

// ModeHandler implements one registered extension mode (<namespace>/<op>).
type ModeHandler interface {
	Mode() string
	LockSpec() LockSpec
	Handle(ctx context.Context, env ModeEnv, payload json.RawMessage) (any, error)
}

// StatusProbe attaches layer-specific health information to status results
// under ServerStatus.Extensions[probe.Name()].
type StatusProbe interface {
	Name() string
	ExtraDisks(payload json.RawMessage) []string
	Probe(ctx context.Context, h host.Host, paths state.Paths, payload json.RawMessage) (any, error)
}

// Server dispatches core/v1 requests and registered extensions.
type Server struct {
	paths     state.Paths
	providers *engine.Registry
	modes     map[string]ModeHandler
	probes    []StatusProbe
	locker    Locker
	arch      string
}

// Option configures a Server.
type Option func(*Server)

// WithMode registers an extension ModeHandler.
func WithMode(h ModeHandler) Option {
	return func(s *Server) {
		if h == nil {
			return
		}
		name := h.Mode()
		if name == ModePlan || name == ModeApply || name == ModeStatus {
			panic("agent: cannot override core mode " + name)
		}
		if _, dup := s.modes[name]; dup {
			panic("agent: duplicate mode " + name)
		}
		s.modes[name] = h
	}
}

// WithStatusProbe registers a StatusProbe run during status requests.
func WithStatusProbe(p StatusProbe) Option {
	return func(s *Server) {
		if p != nil {
			s.probes = append(s.probes, p)
		}
	}
}

// WithLocker overrides the default Unix FileLocker (used by tests).
func WithLocker(l Locker) Option {
	return func(s *Server) { s.locker = l }
}

// WithArch overrides runtime.GOARCH for testing ForArch resolution.
func WithArch(arch string) Option {
	return func(s *Server) { s.arch = arch }
}

// NewServer constructs a core/v1 agent Server with explicit wiring.
func NewServer(paths state.Paths, providers *engine.Registry, opts ...Option) *Server {
	s := &Server{
		paths:     paths,
		providers: providers,
		modes:     map[string]ModeHandler{},
		arch:      runtime.GOARCH,
	}
	for _, o := range opts {
		o(s)
	}
	if s.locker == nil {
		var exclusive, all []string
		for _, m := range s.modes {
			ls := m.LockSpec()
			if ls.Kind == LockSecondary && ls.Name != "" {
				all = append(all, ls.Name)
				if ls.ExclusiveWithApply {
					exclusive = append(exclusive, ls.Name)
				}
			}
		}
		s.locker = NewFileLocker(paths, exclusive, all)
	}
	return s
}

// Capabilities reports the server's protocol, providers, and supported modes.
func (s *Server) Capabilities() Capabilities {
	modes := []string{ModePlan, ModeApply, ModeStatus}
	for name := range s.modes {
		modes = append(modes, name)
	}
	slices.Sort(modes)
	return Capabilities{
		Protocol:  Protocol,
		Spec:      manifest.SpecVersion,
		Providers: s.providers.Namespaces(),
		Modes:     modes,
	}
}

// Serve handles one request on in and streams NDJSON responses on out.
func (s *Server) Serve(ctx context.Context, h host.Host, in io.Reader, out io.Writer) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	send := func(m Message) { _ = enc.Encode(m) }

	err := s.serve(ctx, h, in, out, send)
	if err != nil {
		we := classifyError(err)
		send(Message{Type: "error", Code: we.Code, Error: we.Message, Hint: we.Hint})
	}
	return err
}

func (s *Server) serve(ctx context.Context, h host.Host, in io.Reader, out io.Writer, send func(Message)) error {
	rest := bufio.NewReaderSize(in, 64<<10)
	line, err := rest.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return NewError(CodeInvalidRequest, fmt.Sprintf("read request: %v", err), "")
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return NewError(CodeInvalidRequest, fmt.Sprintf("decode request: %v", err), "")
	}
	if req.Protocol != Protocol {
		return NewError(CodeProtocolMismatch,
			fmt.Sprintf("protocol mismatch: client %d, agent %d", req.Protocol, Protocol),
			"Re-upload the agent binary matching this CLI version.")
	}

	switch req.Mode {
	case ModePlan, ModeApply:
		return s.serveConverge(ctx, h, req, send)
	case ModeStatus:
		return s.serveStatus(ctx, h, req, send)
	default:
		handler, ok := s.modes[req.Mode]
		if !ok {
			return NewError(CodeModeUnknown, fmt.Sprintf("unknown mode %q", req.Mode), "")
		}
		if s.locker != nil {
			unlock, err := s.locker(handler.LockSpec())
			if err != nil {
				return err
			}
			defer unlock()
		}
		res, err := handler.Handle(ctx, ModeEnv{Host: h, Paths: s.paths, Send: send, In: rest, Out: out}, req.Payload)
		if err != nil {
			return err
		}
		return sendResult(send, res)
	}
}

func (s *Server) serveConverge(ctx context.Context, h host.Host, req Request, send func(Message)) error {
	if req.Manifest == nil {
		return NewError(CodeInvalidRequest, "request has no manifest", "")
	}
	if err := s.prepare(req.Manifest); err != nil {
		return err
	}
	if req.Mode == ModeApply && s.locker != nil {
		unlock, err := s.locker(LockSpec{Kind: LockApply})
		if err != nil {
			return err
		}
		defer unlock()
	}
	if err := checkOS(h, req.Manifest.OS); err != nil {
		return err
	}
	obs, err := engine.Observe(ctx, h, req.Manifest, s.paths, s.providers)
	if err != nil {
		return err
	}
	p := engine.Compute(req.Manifest, obs, s.providers)
	send(Message{Type: "plan", Plan: p.Redacted()})
	if req.Mode == ModePlan {
		return nil
	}
	if req.Expect != "" && req.Expect != p.Hash() {
		return NewError(CodePlanChanged,
			fmt.Sprintf("host changed since plan was approved (expected %s, now %s)", req.Expect, p.Hash()),
			"Run plan again and review the updated diff before applying.")
	}
	prev := obs.Previous
	if p.Empty() && prev != nil && !prev.Failed && prev.Manifest.Hash() == p.ManifestHash {
		return sendResult(send, &engine.Result{Generation: prev.Number})
	}
	res, err := engine.Apply(ctx, h, req.Manifest, p, prev, engine.Options{
		Paths:     s.paths,
		Providers: s.providers,
		Log:       func(e engine.Event) { send(Message{Type: "event", Event: &e}) },
	})
	if err != nil {
		return err
	}
	return sendResult(send, res)
}

func (s *Server) serveStatus(ctx context.Context, h host.Host, req Request, send func(Message)) error {
	var extraDisks []string
	for _, p := range s.probes {
		extraDisks = append(extraDisks, p.ExtraDisks(req.Payload)...)
	}
	st, err := engine.Status(ctx, h, s.paths, extraDisks...)
	if err != nil {
		return err
	}
	if len(s.probes) > 0 {
		st.Extensions = map[string]any{}
		for _, p := range s.probes {
			v, err := p.Probe(ctx, h, s.paths, req.Payload)
			if err != nil {
				return fmt.Errorf("status probe %s: %w", p.Name(), err)
			}
			st.Extensions[p.Name()] = v
		}
	}
	res := &StatusResult{
		ServerStatus: *st,
		Capabilities: s.Capabilities(),
	}
	defer func() { _ = sendResult(send, res) }()

	if s.locker != nil {
		unlock, err := s.locker(LockSpec{Kind: LockApply})
		if err != nil {
			res.Busy = err.Error()
			return nil
		}
		unlock()
	}
	if req.Manifest == nil {
		return nil
	}
	if err := s.prepare(req.Manifest); err != nil {
		res.PlanError = err.Error()
		return nil
	}
	if err := checkOS(h, req.Manifest.OS); err != nil {
		res.PlanError = err.Error()
		return nil
	}
	obs, err := engine.Observe(ctx, h, req.Manifest, s.paths, s.providers)
	if err != nil {
		res.PlanError = err.Error()
		return nil
	}
	send(Message{Type: "plan", Plan: engine.Compute(req.Manifest, obs, s.providers).Redacted()})
	return nil
}

func (s *Server) prepare(m *manifest.Manifest) error {
	if err := m.ForArch(s.arch); err != nil {
		return NewError(CodeInvalidRequest, err.Error(), "")
	}
	if err := s.providers.ValidateManifest(m); err != nil {
		return err
	}
	m.Finalize()
	return nil
}

func checkOS(h host.Host, want string) error {
	if want == "" {
		return nil
	}
	b, err := h.ReadFile("/etc/os-release")
	if err != nil {
		return fmt.Errorf("read /etc/os-release: %w", err)
	}
	have := engine.OSRelease(b)
	if have != want {
		return NewError(CodeOSMismatch,
			fmt.Sprintf("host runs %s but manifest targets %s", have, want),
			fmt.Sprintf("Update os to %s or reprovision the host with %s.", have, want))
	}
	return nil
}

func sendResult(send func(Message), v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	send(Message{Type: "result", Result: b})
	return nil
}

func classifyError(err error) *WireError {
	var we *WireError
	if errors.As(err, &we) {
		return we
	}
	var pm *engine.ProviderMissingError
	if errors.As(err, &pm) {
		return NewError(CodeProviderMissing, pm.Error(), "Build or upload an agent binary compiled with the required provider(s).")
	}
	var cf *engine.CheckFailedError
	if errors.As(err, &cf) {
		return NewError(CodeCheckFailed, cf.Error(), "Fix the invalid configuration file and retry apply.")
	}
	return NewError(CodeInternal, err.Error(), "")
}
