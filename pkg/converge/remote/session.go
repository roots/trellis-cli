package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/roots/trellis-cli/pkg/converge/agent"
	"github.com/roots/trellis-cli/pkg/converge/config"
	"github.com/roots/trellis-cli/pkg/converge/engine"
	"github.com/roots/trellis-cli/pkg/converge/manifest"
	"github.com/roots/trellis-cli/pkg/converge/release"
)

// Server is an environment's server: its manifest, connection and plan.
type Server struct {
	Name     string // for messages: the environment's host, and the override if any
	Env      string // environment name
	Host     string // the address connected to
	Manifest *manifest.Manifest
	Target   Target
	Binary   Binary
	Plan     *engine.Plan
}

// Session runs plan/apply/deploy against an environment's server.
type Session struct {
	SSH *SSH
	// FindBinary returns the agent binary for a server architecture.
	FindBinary func(arch string) (Binary, error)
	Out        io.Writer
	// Host and Port override the environment's address (e.g. a local VM).
	Host string
	Port int
	// Users to try, in order.
	Users []string
	// SudoPassword is the admin user's sudo password (admin_password).
	SudoPassword string

	// Terminal, if set, is where Apply draws live progress (a TTY).
	// Otherwise each stage is printed to Out as it finishes.
	Terminal io.Writer
	// Color adds ANSI colors to output.
	Color bool
	// Width returns the terminal's columns (0 if unknown), so live
	// progress lines never wrap.
	Width func() int
	// Verbose lists every resource in plans and every step of an apply.
	Verbose bool
	// Start is when the command started, for the total time shown at the end.
	Start time.Time
	// Now is the clock (tests); time.Now if nil.
	Now func() time.Time
}

func (s *Session) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Session) elapsed() string {
	start := s.Start
	if start.IsZero() {
		return ""
	}
	return formatDuration(s.now().Sub(start))
}

// Connect logs in to env's server, checks how to get root, and makes sure
// the agent is installed.
func (s *Session) Connect(ctx context.Context, env *config.Environment, m *manifest.Manifest) (*Server, error) {
	host, port := env.Host, env.Port
	if s.Host != "" {
		host = s.Host
	}
	if s.Port != 0 {
		port = s.Port
	}
	if host == "" {
		return nil, fmt.Errorf("environment %s has no host (use --lima or --host for a local VM)", env.Name)
	}
	srv := &Server{Name: env.ServerName(), Env: env.Name, Host: host, Manifest: m}
	if srv.Name != host {
		srv.Name += " " + host
	}
	t, err := s.SSH.Connect(ctx, host, port, s.Users)
	if err != nil {
		return nil, err
	}
	if err := s.SSH.Elevate(ctx, &t, s.SudoPassword); err != nil {
		return nil, err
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

// Header introduces the run, e.g. "Provisioning production  203.0.113.10 · Ubuntu 26.04".
func (s *Session) Header(srv *Server, verb string) {
	st := style(s.Color)
	about := srv.Host
	if os := osName(srv.Manifest.OS); os != "" {
		about += " · " + os
	}
	fmt.Fprintf(s.Out, "%s  %s\n\n", st.bold(verb+" "+srv.Env), st.dim(about))
}

// osName turns a manifest OS ("ubuntu-26.04") into "Ubuntu 26.04".
func osName(os string) string {
	name, version, ok := strings.Cut(os, "-")
	if !ok || name == "" {
		return os
	}
	return strings.ToUpper(name[:1]) + name[1:] + " " + version
}

// Plan asks the agent for a plan.
func (s *Session) Plan(ctx context.Context, srv *Server) error {
	srv.Plan = nil
	err := s.SSH.Call(ctx, srv.Target, srv.Binary, agent.Request{Mode: agent.ModePlan, Manifest: srv.Manifest}, func(m agent.Message) {
		if m.Type == "plan" {
			srv.Plan = m.Plan
		}
	})
	if err != nil {
		return fmt.Errorf("%s: %w", srv.Name, err)
	}
	if srv.Plan == nil {
		return fmt.Errorf("%s: agent returned no plan", srv.Name)
	}
	return nil
}

// ShowPlan prints the plan grouped by stage (every resource if Verbose),
// then a diff for each file whose content changes.
func (s *Session) ShowPlan(srv *Server) {
	st := style(s.Color)
	if s.Verbose {
		srv.Plan.Render(s.Out, srv.Name)
	} else {
		for _, v := range planStages(srv.Plan) {
			fmt.Fprintf(s.Out, "  %s%s\n", pad(v.label, labelWidth), v.summary(false))
		}
	}
	_, _ = fmt.Fprintln(s.Out)
	writeFileDiffs(s.Out, srv.Plan, st, s.Verbose)
	fmt.Fprintf(s.Out, "  %s\n", st.dim(plural(len(srv.Plan.Actions), "change")+" · "+plural(srv.Plan.Unchanged, "resource")+" unchanged"))
	for _, warn := range srv.Plan.Warnings {
		fmt.Fprintf(s.Out, "  %s %s\n", st.yellow("!"), warn)
	}
	_, _ = fmt.Fprintln(s.Out)
}

// UpToDate reports that the server already matches the plan.
func (s *Session) UpToDate(srv *Server) {
	st := style(s.Color)
	fmt.Fprintf(s.Out, "%s %s\n", st.green("✓"), join("Up to date", plural(srv.Plan.Unchanged, "resource")+" checked", s.elapsed()))
}

// Apply applies the reviewed plan. The agent refuses if its plan differs
// from the reviewed one (the server changed in between).
func (s *Session) Apply(ctx context.Context, srv *Server) error {
	if srv.Plan == nil {
		return errors.New("apply needs a reviewed plan")
	}
	if srv.Plan.Empty() {
		return nil
	}
	w, live := s.Out, false
	if s.Terminal != nil {
		w, live = s.Terminal, true
	}
	st := style(s.Color)
	pr := newProgress(w, srv.Plan, live, s.Verbose, st, s.now, s.Width)
	pr.animate(80 * time.Millisecond)
	var res *engine.Result
	err := s.SSH.Call(ctx, srv.Target, srv.Binary, agent.Request{
		Mode: agent.ModeApply, Manifest: srv.Manifest, Expect: srv.Plan.Hash(),
	}, func(m agent.Message) {
		switch m.Type {
		case "event":
			pr.event(*m.Event)
		case "result":
			res = m.Result
		}
	})
	pr.finish(err)
	if err != nil {
		return fmt.Errorf("%s: %w", srv.Name, err)
	}
	changes := len(srv.Plan.Actions)
	if res != nil {
		changes = res.Changed
	}
	changes += pr.extraChanges()
	fmt.Fprintf(s.Out, "\n%s %s\n", st.green("✓"), join(srv.Env+" provisioned", plural(changes, "change"), s.elapsed()))
	return nil
}

// Artifact is a built release to upload.
type Artifact struct {
	Data   []byte
	SHA256 string
	Path   string // content-addressed path on the server
}

func (s *Session) releaseCall(ctx context.Context, srv *Server, req agent.Request, done func(*agent.ReleaseResult)) error {
	err := s.SSH.Call(ctx, srv.Target, srv.Binary, req, func(m agent.Message) {
		switch m.Type {
		case "event":
			_, _ = fmt.Fprintln(s.Out, m.Event.String())
		case "result":
			if m.Release != nil {
				done(m.Release)
			}
		}
	})
	if err != nil {
		return fmt.Errorf("%s: %w", srv.Name, err)
	}
	return nil
}

// Deploy uploads art (unless the server has it) and activates spec.
func (s *Session) Deploy(ctx context.Context, srv *Server, art Artifact, spec release.Spec) error {
	fmt.Fprintf(s.Out, "%s\n", srv.Name)
	fmt.Fprintf(s.Out, "  upload   %s (%.1f MB)\n", art.Path, float64(len(art.Data))/1e6)
	if err := s.SSH.Upload(ctx, srv.Target, art.Data, art.SHA256, art.Path); err != nil {
		return fmt.Errorf("%s: upload: %w", srv.Name, err)
	}
	return s.releaseCall(ctx, srv, agent.Request{Mode: agent.ModeDeploy, Deploy: &spec}, func(res *agent.ReleaseResult) {
		fmt.Fprintf(s.Out, "  ✓ %s is live\n\n", res.To)
	})
}

// Rollback switches site back to its previous release.
func (s *Session) Rollback(ctx context.Context, srv *Server, site, phpUnit string) error {
	fmt.Fprintf(s.Out, "%s\n", srv.Name)
	return s.releaseCall(ctx, srv, agent.Request{Mode: agent.ModeRollback, Rollback: &agent.RollbackRequest{Site: site, PHPUnit: phpUnit}},
		func(res *agent.ReleaseResult) {
			fmt.Fprintf(s.Out, "  ✓ rolled back %s → %s\n\n", res.From, res.To)
		})
}

// plural formats a count of things: "1 change", "2 changes".
func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
