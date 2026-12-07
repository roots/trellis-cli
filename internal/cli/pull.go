package cli

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/ops"
	"github.com/roots/trellis-cli/v2/internal/ui"
)

func newPull(f *app.Factory) *cobra.Command {
	var to string
	var undo, allowMail bool
	cmd := &cobra.Command{
		Use:         "pull [from] [site]",
		Annotations: map[string]string{reports: "true"},
		Short:       "Copy production's database to development (--undo goes back)",
		GroupID:     "content",
		Long: `Copies a site's database from one environment to another, changing its URLs
to the other's domain: from production to development, unless you say.

Nothing changes until all of it has arrived: it's imported into a database
of its own, prepared there, and swapped in at once. If anything fails, the
site keeps the database it had. What it replaces is kept, and --undo goes
back to it (and back again).

Uploads aren't copied. production's database is never replaced by a pull:
see trellis db import.

Preparing the copy
  The site's pull settings in trellis.yml, for the environment it goes to:

    skip   tables copied without their rows, e.g. [wp_wc_orders*]
    after  a command that runs on the copy before it goes live, to remove
           personal data, turn off live payments, …

  A copy of production has people's personal data in it. Trellis doesn't
  know which: these settings do.

An environment that sends mail (server.mail) isn't pulled to: people in the
copy would get it. Development's is caught by Mailpit. --allow-mail is for a
server.mail that is a mail catcher. What's in the copy can still reach the
outside: a plugin's own mail or payment keys, and scheduled events. Turn
those off in after.`,
		Example: examples("trellis pull", "trellis pull staging", "trellis pull production --to staging", "trellis pull --undo"),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
			return completeEnvSite(f, anySite)(cmd, args, toComplete)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := f.Project()
			if err != nil {
				return err
			}
			target, err := environment(f, to)
			if err != nil {
				return err
			}
			from := ""
			if len(args) > 0 && slices.Contains(p.Config.EnvironmentNames(), args[0]) {
				from, args = args[0], args[1:]
			}
			if len(args) > 1 {
				return &app.Error{Message: "too many arguments: " + strings.Join(args[1:], " "), Hint: "usage: trellis pull [from] [site]"}
			}
			if undo {
				if from != "" {
					return &app.Error{Message: "--undo goes back to what an environment had; it isn't from " + from, Hint: "say where with --to (default: development)"}
				}
				s, err := pullSite(target, arg(args, 0), "pull --undo")
				if err != nil {
					return err
				}
				return undoImport(cmd, f, target, s)
			}
			if from == "" {
				from = ops.ProductionEnv
				if !slices.Contains(p.Config.EnvironmentNames(), from) {
					return &app.Error{Message: "there's no environment production in trellis.yml to pull from",
						Hint: "say which: trellis pull <from>, from one of: " + strings.Join(p.Config.EnvironmentNames(), ", ")}
				}
			}
			source, err := environment(f, from)
			if err != nil {
				return err
			}
			plan := ops.PullPlan{From: source, To: target}
			if plan.Target, err = pullSite(target, arg(args, 0), "pull"); err != nil {
				return err
			}
			if plan.Source, err = site(source, plan.Target.Name, anySite, "pull"); err != nil {
				return err
			}
			if err := plan.Check(allowMail); err != nil {
				return err
			}
			if target.Name != config.DevelopmentEnv {
				q := fmt.Sprintf("This replaces %s's database on %s with a copy of %s's.", plan.Target.Name, target.Name, source.Name)
				if err := f.IO.ConfirmName(q, target.Name, f.Yes); err != nil {
					return err
				}
			}
			c := startContent(f, "Pull", fmt.Sprintf("%s from %s to %s", plan.Target.Name, source.Name, target.Name))
			r, err := ops.Pull(cmd.Context(), f, plan, c.progress())
			if err != nil {
				c.fail()
				return err
			}
			c.done(copied(r.Tables, r.Bytes, r.URLs, 0))
			for _, w := range r.Warnings {
				f.Warn("%s", w)
			}
			if f.JSON {
				return printJSON(f, r)
			}
			outcome(f, "Pulled %s from %s to %s: %s.", r.Site, r.From, r.To, copied(r.Tables, r.Bytes, r.URLs, r.Duration))
			if len(r.Skipped) > 0 {
				result(f, "  %s", f.IO.UI.OutTheme.Dim("Without the rows of: "+strings.Join(r.Skipped, ", ")))
			}
			if r.Undo {
				next(f, "Undo", "trellis pull --undo"+undoArgs(target, plan.Target))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&to, "to", config.DevelopmentEnv, "The `environment` to copy to")
	cmd.Flags().BoolVar(&undo, "undo", false, "Go back to the database before the last pull")
	cmd.Flags().BoolVar(&allowMail, "allow-mail", false, "Pull although the environment sends mail (its server.mail is a mail catcher)")
	_ = cmd.RegisterFlagCompletionFunc("to", completeEnvs(f))
	return cmd
}

// pullSite is the site to pull: named, or the environment's only one.
func pullSite(e *config.Environment, name, cmd string) (config.Site, error) {
	if name == "" && len(e.Sites) > 1 {
		return config.Site{}, app.Errorf("%s has several sites; say which", e.Name).
			WithHint("trellis %s <site>, where site is one of: %s", cmd, strings.Join(siteNames(e), ", "))
	}
	return site(e, name, anySite, cmd)
}

// undoArgs are what --undo needs to find the same site again.
func undoArgs(e *config.Environment, s config.Site) string {
	out := ""
	if len(e.Sites) > 1 {
		out += " " + s.Name
	}
	if e.Name != config.DevelopmentEnv {
		out += " --to " + e.Name
	}
	return out
}

// undoImport swaps a site's database with the one before the last import.
func undoImport(cmd *cobra.Command, f *app.Factory, e *config.Environment, s config.Site) error {
	if e.Name != config.DevelopmentEnv {
		q := fmt.Sprintf("This puts back %s's database on %s as it was before the last pull or import. What it has now is kept: undoing again returns to it.", s.Name, e.Name)
		if err := f.IO.ConfirmName(q, e.Name, f.Yes); err != nil {
			return err
		}
	}
	c := startContent(f, "Undo", s.Name+" on "+e.Name)
	u, err := ops.UndoImport(cmd.Context(), f, e, s, c.progress())
	if err != nil {
		c.fail()
		return err
	}
	c.done(fmt.Sprintf("%d tables", u.Tables))
	for _, w := range u.Warnings {
		f.Warn("%s", w)
	}
	if f.JSON {
		return printJSON(f, u)
	}
	outcome(f, "%s on %s has the database from before the last pull or import again (%d tables). Undo again to return to it.", u.Site, u.Environment, u.Tables)
	return nil
}

func copied(tables int, bytes int64, urls int, d time.Duration) string {
	s := fmt.Sprintf("%d tables, %s", tables, size(bytes))
	if urls > 0 {
		s += fmt.Sprintf(", %d URLs changed", urls)
	}
	if d > 0 {
		s += " (" + ui.Duration(d) + ")"
	}
	return s
}

// size is bytes for people.
func size(n int64) string { return ui.Size(n) }

// contentStep shows a database being copied as one step: how much has
// arrived, and what the server is doing with it.
type contentStep struct {
	step   *ui.Step
	mu     sync.Mutex
	bytes  int64
	events int
	last   string
}

// startContent starts the step (nil when there's no screen to show it on,
// as when a database is written to the terminal itself).
func startContent(f *app.Factory, label, text string) *contentStep {
	return &contentStep{step: f.IO.UI.Start(label, text), last: text}
}

func (c *contentStep) progress() ops.ContentProgress {
	return ops.ContentProgress{Event: c.event, Copied: c.copied}
}

func (c *contentStep) copied(n int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bytes = n
	c.update()
}

func (c *contentStep) event(e engine.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last = e.Target
	c.events++
	if e.Message != "" {
		c.last += " (" + e.Message + ")"
	}
	c.step.Detail(c.last)
	c.step.Say(c.last)
	c.update()
}

func (c *contentStep) update() {
	if c.bytes > 0 {
		c.step.Update(c.last + " · " + size(c.bytes) + " copied")
		return
	}
	c.step.Update(c.last)
}

func (c *contentStep) done(summary string) { c.step.Done(summary) }

func (c *contentStep) fail() {
	c.mu.Lock()
	last, started := c.last, c.events > 0
	c.mu.Unlock()
	if !started {
		c.step.Fail("failed")
		return
	}
	c.step.Fail("stopped at " + last)
}
