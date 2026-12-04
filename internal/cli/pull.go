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
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/ops"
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
			progress(f, "Pulling %s from %s to %s…", plan.Target.Name, source.Name, target.Name)
			c := newCopying(f)
			r, err := ops.Pull(cmd.Context(), f, plan, c.progress())
			c.done()
			if err != nil {
				return err
			}
			for _, w := range r.Warnings {
				f.Warn("%s", w)
			}
			if f.JSON {
				return printJSON(f, r)
			}
			outcome(f, "Pulled %s from %s to %s: %s.", r.Site, r.From, r.To, copied(r.Tables, r.Bytes, r.URLs, r.Duration))
			if len(r.Skipped) > 0 {
				result(f, "Without the rows of: %s", strings.Join(r.Skipped, ", "))
			}
			if r.Undo {
				result(f, "Undo with: trellis pull --undo%s", undoArgs(target, plan.Target))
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
	u, err := ops.UndoImport(cmd.Context(), f, e, s, ops.ContentProgress{Event: event(f)})
	if err != nil {
		return err
	}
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
	return s + fmt.Sprintf(" (%s)", d.Round(100*time.Millisecond))
}

// size is bytes for people.
func size(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%d KB", (n+999)/1000)
}

// copying shows how much of a database has been transferred, on one line
// at a terminal, between the steps.
type copying struct {
	f     *app.Factory
	mu    sync.Mutex
	last  time.Time
	shown bool
}

func newCopying(f *app.Factory) *copying { return &copying{f: f} }

func (c *copying) progress() ops.ContentProgress {
	return ops.ContentProgress{Event: c.event, Copied: c.copied}
}

func (c *copying) copied(n int64) {
	if !c.f.IO.ErrIsTerminal() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); now.Sub(c.last) > 100*time.Millisecond {
		c.last, c.shown = now, true
		fmt.Fprintf(c.f.IO.ErrOut, "\r\033[K  copied %s", size(n))
	}
}

func (c *copying) event(e engine.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clear()
	event(c.f)(e)
}

// done clears the line, before a result or an error.
func (c *copying) done() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clear()
}

func (c *copying) clear() {
	if c.shown {
		fmt.Fprint(c.f.IO.ErrOut, "\r\033[K")
		c.shown = false
	}
}
