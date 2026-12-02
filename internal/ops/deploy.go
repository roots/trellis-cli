package ops

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/deploy"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

// Deployed is what deploy reports.
type Deployed struct {
	Environment string `json:"environment"`
	Site        string `json:"site"`
	Server      string `json:"server"`
	Release     string `json:"release"`
	Commit      string `json:"commit"`
	// From describes where the commit came from, e.g. "main on origin".
	From     string        `json:"from"`
	Files    int           `json:"files"`
	Bytes    int           `json:"bytes"`
	Duration time.Duration `json:"duration_ns"`
	// Warnings are problems with the build that didn't stop it.
	Warnings []string `json:"warnings,omitempty"`
}

// DeployProgress reports a deploy's steps as they happen.
type DeployProgress struct {
	// Building is called with the source before building it.
	Building func(site string, src deploy.Source)
	// Event is called with each step on the server.
	Event func(engine.Event)
}

// Deploy builds site at ref (default: its branch on the remote; in CI, the
// checked-out commit) and releases it on env's server.
func Deploy(ctx context.Context, f *app.Factory, e *config.Environment, site config.Site, ref string, progress DeployProgress) (*Deployed, error) {
	if err := notDevelopment(e); err != nil {
		return nil, err
	}
	start := f.Now()
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	st := stacks.Get(site.Type)
	build := st.Build(site)
	source := site.Source
	if !filepath.IsAbs(source) {
		source = filepath.Join(p.Root, source)
	}
	repo, subtree, err := deploy.Locate(ctx, source, site.Repo, build.Requires)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", site.Name, err)
	}
	omit, err := trellisDirIn(source, p.Root)
	if err != nil {
		return nil, err
	}
	src, err := deploy.Resolve(ctx, repo, ref, site.Branch, f.CI())
	if err != nil {
		return nil, err
	}
	if progress.Building != nil {
		progress.Building(site.Name, src)
	}
	var out logBuffer
	art, err := deploy.Build(ctx, deploy.BuildOptions{
		Repo: repo, Ref: src.Commit, Subtree: subtree,
		Stack: build, Command: deploy.Local(p.Root, site.Deploy.Build),
		Env:     []string{"TRELLIS_ENV=" + e.Name, "TRELLIS_SITE=" + site.Name},
		Exclude: site.Deploy.Exclude, Omit: omit, Out: &out,
	})
	if err != nil {
		return nil, &app.Error{Message: err.Error(), Hint: out.tail(), Err: err}
	}

	rel, err := deploy.Server(p.Root, "deploy.release", site.Deploy.Release, false)
	if err != nil {
		return nil, err
	}
	after, err := deploy.Server(p.Root, "deploy.after", site.Deploy.After, true)
	if err != nil {
		return nil, err
	}
	spec := deploy.Spec(e, site, art, st.Release(e, site), deploy.Commands{Release: rel, After: after}, f.Now())
	s, srv, err := f.Session(ctx, e, app.Deployer)
	if err != nil {
		return nil, err
	}
	res, err := s.Deploy(ctx, srv, remote.Artifact{Data: art.Data, SHA256: art.SHA256, Path: art.RemotePath()}, spec, progress.Event)
	if err != nil {
		return nil, err
	}
	d := &Deployed{Environment: e.Name, Site: site.Name, Server: srv.Name, Release: res.To, Commit: art.Commit, From: src.From,
		Files: art.Files, Bytes: len(art.Data), Warnings: art.Warnings}
	if done := deploy.Local(p.Root, site.Deploy.Done); !done.IsZero() {
		env := []string{"TRELLIS_ENV=" + e.Name, "TRELLIS_SITE=" + site.Name, "TRELLIS_COMMIT=" + art.Commit, "TRELLIS_RELEASE=" + res.To}
		if err := done.Run(ctx, p.Root, env, f.IO.ErrOut); err != nil {
			return d, fmt.Errorf("deployed, but deploy.done failed: %w", err)
		}
	}
	d.Duration = f.Now().Sub(start)
	return d, nil
}

// trellisDirIn is root (the Trellis project) relative to source when the
// site's tree holds it, so deploys leave it out; "" otherwise.
func trellisDirIn(source, root string) (string, error) {
	src, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", err
	}
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(src, r)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", nil
	}
	return filepath.ToSlash(rel), nil
}

// RolledBack is what rollback reports.
type RolledBack struct {
	Environment string `json:"environment"`
	Site        string `json:"site"`
	Server      string `json:"server"`
	From        string `json:"from"`
	To          string `json:"to"`
}

// Rollback switches site on env's server back to its previous release.
func Rollback(ctx context.Context, f *app.Factory, e *config.Environment, site config.Site, onEvent func(engine.Event)) (*RolledBack, error) {
	if err := notDevelopment(e); err != nil {
		return nil, err
	}
	s, srv, err := f.Session(ctx, e, app.Deployer)
	if err != nil {
		return nil, err
	}
	units := stacks.Get(site.Type).Release(e, site).Units
	res, err := s.Rollback(ctx, srv, site.Name, units, onEvent)
	if err != nil {
		return nil, err
	}
	return &RolledBack{Environment: e.Name, Site: site.Name, Server: srv.Name, From: res.From, To: res.To}, nil
}

// logBuffer keeps a build's output, to show the end of it when it fails.
type logBuffer struct{ b []byte }

func (l *logBuffer) Write(p []byte) (int, error) { l.b = append(l.b, p...); return len(p), nil }

// tail is the last lines of the output.
func (l *logBuffer) tail() string {
	const max = 40
	lines := splitLines(string(l.b))
	if len(lines) > max {
		lines = append([]string{"…"}, lines[len(lines)-max:]...)
	}
	return joinLines(lines)
}

// notDevelopment refuses releases in development, which serves the sites
// from your files.
func notDevelopment(e *config.Environment) error {
	if e.Name == config.DevelopmentEnv && e.Host == "" {
		return app.Errorf("development serves the sites from your files, so there's nothing to deploy there").
			WithHint("edit your files; `trellis up` applies trellis.yml changes to the development VM")
	}
	return nil
}
