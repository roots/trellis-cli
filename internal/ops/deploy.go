package ops

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/deploy"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/stacks"
	"github.com/roots/trellis-cli/v2/internal/ui"
)

// Deployed is what deploy reports.
type Deployed struct {
	Environment string `json:"environment"`
	Site        string `json:"site"`
	Server      string `json:"server"`
	Release     string `json:"release"`
	Commit      string `json:"commit"`
	// Described is the commit's subject, author and time.
	Described deploy.Commit `json:"described"`
	// From describes where the commit came from, e.g. "main on origin".
	From string `json:"from"`
	// Replaced is the release that was current before ("" for the
	// first), and NewCommits how many commits this one has that it
	// didn't (nil when the clone doesn't know its commit).
	Replaced   string        `json:"replaced,omitempty"`
	NewCommits *int          `json:"new_commits,omitempty"`
	Files      int           `json:"files"`
	Bytes      int           `json:"bytes"`
	Duration   time.Duration `json:"duration_ns"`
	// Warnings are problems with the build that didn't stop it.
	Warnings []string `json:"warnings,omitempty"`
}

// Deploy builds site at ref (default: its branch on the remote; in CI, the
// checked-out commit) and releases it on env's server, as steps: Build,
// Upload, Release.
func Deploy(ctx context.Context, f *app.Factory, e *config.Environment, site config.Site, ref string) (*Deployed, error) {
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
	described := deploy.Describe(ctx, repo, src.Commit)
	deployHeader(f, site.Name, e.Name, src, described)

	ui := f.IO.UI
	what := strings.Join(build.Command, " ")
	if site.Deploy.Build != "" {
		what = strings.TrimPrefix(what+", deploy.build", ", ")
	}
	step := ui.Start("Build", what)
	out := &stepOutput{step: step}
	art, err := deploy.Build(ctx, deploy.BuildOptions{
		Repo: repo, Ref: src.Commit, Subtree: subtree,
		Stack: build, Command: deploy.Local(p.Root, site.Deploy.Build),
		Env:     []string{"TRELLIS_ENV=" + e.Name, "TRELLIS_SITE=" + site.Name},
		Exclude: site.Deploy.Exclude, Omit: omit, Out: out,
	})
	out.flush()
	if err != nil {
		step.Fail("the build failed", out.last...)
		return nil, err
	}
	step.Done(fmt.Sprintf("%d files %s %s", art.Files, ui.ErrTheme.Dot(), sizeOf(len(art.Data))))

	rel, err := deploy.Server(p.Root, "deploy.release", site.Deploy.Release, false)
	if err != nil {
		return nil, err
	}
	after, err := deploy.Server(p.Root, "deploy.after", site.Deploy.After, true)
	if err != nil {
		return nil, err
	}
	spec := deploy.Spec(e, site, art, st.Release(e, site), deploy.Commands{Release: rel, After: after}, f.Now())

	upload := ui.Start("Upload", fmt.Sprintf("%s to %s", sizeOf(len(art.Data)), f.ServerLabel(e)))
	s, srv, err := f.Session(ctx, e, app.Deployer)
	if err != nil {
		upload.Fail("couldn't connect to " + f.ServerLabel(e))
		return nil, err
	}
	var release *releaseStep
	res, err := s.Deploy(ctx, srv, remote.Artifact{Data: art.Data, SHA256: art.SHA256, Path: art.RemotePath()}, spec, func(ev engine.Event) {
		if release == nil {
			upload.Done(fmt.Sprintf("%s to %s", sizeOf(len(art.Data)), f.ServerLabel(e)))
			release = &releaseStep{step: ui.Start("Release", spec.ID)}
		}
		release.event(ev)
	})
	if err != nil {
		if release == nil {
			upload.Fail("the upload failed")
		} else {
			release.fail()
		}
		return nil, err
	}
	release.done(res.To)
	d := &Deployed{Environment: e.Name, Site: site.Name, Server: f.ServerLabel(e), Release: res.To, Commit: art.Commit, Described: described,
		From: src.From, Replaced: res.From, Files: art.Files, Bytes: len(art.Data), Warnings: art.Warnings}
	if res.From != "" {
		if n, ok := deploy.CommitsSince(ctx, repo, res.From, art.Commit); ok {
			d.NewCommits = &n
		}
	}
	if done := deploy.Local(p.Root, site.Deploy.Done); !done.IsZero() {
		env := []string{"TRELLIS_ENV=" + e.Name, "TRELLIS_SITE=" + site.Name, "TRELLIS_COMMIT=" + art.Commit, "TRELLIS_RELEASE=" + res.To}
		step := ui.Start("Done", "deploy.done")
		out := &stepOutput{step: step}
		err := done.Run(ctx, p.Root, env, out)
		out.flush()
		if err != nil {
			step.Fail("deploy.done failed", out.last...)
			return d, fmt.Errorf("deployed, but deploy.done failed: %w", err)
		}
		step.Done("deploy.done")
	}
	d.Duration = f.Now().Sub(start)
	return d, nil
}

// deployHeader says what's being deployed where: the site, and the commit
// as people know it.
func deployHeader(f *app.Factory, site, env string, src deploy.Source, c deploy.Commit) {
	t := f.IO.UI.ErrTheme
	w := f.IO.UI.Stderr()
	fmt.Fprintf(w, "Deploying %s to %s\n", t.Bold(site), t.Bold(env))
	line := "  " + src.From + " " + t.Yellow(shortHash(src.Commit))
	if c.Subject != "" {
		line += " " + strconvQuote(c.Subject)
	}
	var who []string
	if c.Author != "" {
		who = append(who, c.Author)
	}
	if !c.Time.IsZero() {
		who = append(who, ago(f.Now(), c.Time))
	}
	if len(who) > 0 {
		line += " " + t.Dim(t.Dot()+" "+strings.Join(who, ", "))
	}
	fmt.Fprintln(w, line)
	for _, n := range src.Notes {
		fmt.Fprintf(w, "  %s\n", t.Dim(n))
	}
	fmt.Fprintln(w)
}

// strconvQuote quotes a commit subject for a line of output.
func strconvQuote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `'`) + `"` }

func shortHash(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

// ago is how long ago t was, roughly: 2 hours ago.
func ago(now, t time.Time) string {
	d := now.Sub(t)
	unit := func(n int, s string) string {
		if n == 1 {
			return "1 " + s + " ago"
		}
		return fmt.Sprintf("%d %ss ago", n, s)
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return unit(int(d.Minutes()), "minute")
	case d < 48*time.Hour:
		return unit(int(d.Hours()), "hour")
	}
	return unit(int(d.Hours()/24), "day")
}

func sizeOf(n int) string { return ui.Size(int64(n)) }

// releaseStep shows a release's steps on the server as one step.
type releaseStep struct {
	step    *ui.Step
	last    string
	updated bool // the database was updated
	kept    string
}

func (r *releaseStep) event(e engine.Event) {
	r.last = e.Target
	switch {
	case strings.HasPrefix(e.Target, "update database"):
		r.updated = true
	case strings.HasPrefix(e.Target, "prune releases"):
		if n := strings.TrimSuffix(strings.TrimPrefix(e.Target, "prune releases (keep "), ")"); n != e.Target {
			r.kept = "kept " + n + " releases"
		}
	}
	text := e.Target
	if e.Message != "" {
		text += " (" + e.Message + ")"
	}
	r.step.Say(text)
	r.step.Detail(text)
}

func (r *releaseStep) done(release string) {
	parts := []string{"switched to " + release}
	if r.updated {
		parts = append(parts, "database updated")
	}
	if r.kept != "" {
		parts = append(parts, r.kept)
	}
	r.step.Done(strings.Join(parts, " · "))
}

func (r *releaseStep) fail() {
	what := "failed"
	if r.last != "" {
		what = "stopped at " + r.last
	}
	r.step.Fail(what)
}

// stepOutput is a program's output as its step's details, keeping its last
// lines for when it fails.
type stepOutput struct {
	step *ui.Step
	buf  []byte
	last []string
}

func (o *stepOutput) Write(p []byte) (int, error) {
	o.buf = append(o.buf, p...)
	for {
		i := bytes.IndexAny(o.buf, "\r\n")
		if i < 0 {
			return len(p), nil
		}
		o.line(string(o.buf[:i]))
		o.buf = o.buf[i+1:]
	}
}

func (o *stepOutput) flush() {
	if len(o.buf) > 0 {
		o.line(string(o.buf))
		o.buf = nil
	}
}

func (o *stepOutput) line(l string) {
	l = strings.TrimRight(ui.Strip(l), " ")
	if strings.TrimSpace(l) == "" {
		return
	}
	o.step.Detail(l)
	if o.last = append(o.last, l); len(o.last) > 10 {
		o.last = o.last[1:]
	}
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
func Rollback(ctx context.Context, f *app.Factory, e *config.Environment, site config.Site) (*RolledBack, error) {
	if err := notDevelopment(e); err != nil {
		return nil, err
	}
	step := f.IO.UI.Start("Rollback", site.Name+" on "+f.ServerLabel(e))
	s, srv, err := f.Session(ctx, e, app.Deployer)
	if err != nil {
		step.Fail("couldn't connect to " + f.ServerLabel(e))
		return nil, err
	}
	units := stacks.Get(site.Type).Release(e, site).Units
	r := &releaseStep{step: step}
	res, err := s.Rollback(ctx, srv, site.Name, units, r.event)
	if err != nil {
		r.fail()
		return nil, err
	}
	step.Done(res.From + " → " + res.To)
	return &RolledBack{Environment: e.Name, Site: site.Name, Server: f.ServerLabel(e), From: res.From, To: res.To}, nil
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
