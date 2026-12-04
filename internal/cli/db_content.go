package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newDBExport(f *app.Factory) *cobra.Command {
	var plain bool
	cmd := &cobra.Command{
		Use:         "export <env> [site]",
		Short:       "Write a site's database to stdout, to keep or to import elsewhere",
		Annotations: map[string]string{listIn: "content", reports: "true"},
		Long: `Writes the site's database to stdout, as it is at one moment, without
holding up the site. It's SQL compressed with zstd, which trellis db import
and zstd -d read; --plain leaves it uncompressed, for other tools.

Its first line says which domain its URLs are on, so importing it into
another environment changes them.`,
		Example: examples("trellis db export production > backup.sql.zst", "trellis db export production | trellis db import staging -", "trellis db export staging --plain | grep wp_options"),
		Args:    needEnv(1, 2), ValidArgsFunction: completeEnvSite(f, anySite),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, s, err := envAndSite(f, args, "db export")
			if err != nil {
				return err
			}
			if f.IO.IsTerminal() && !plain {
				return &app.Error{Message: "a compressed database isn't for a terminal", Hint: "write it to a file: trellis db export " + e.Name + " > db.sql.zst"}
			}
			if f.JSON {
				return &app.Error{Message: "db export writes the database itself, so there's no --json"}
			}
			// The database goes to stdout as it is: when that's the
			// terminal, there's no live step under it.
			var c *contentStep
			var pr ops.ContentProgress
			if !f.IO.IsTerminal() {
				c = startContent(f, "Export", s.Name+" from "+e.Name)
				pr = c.progress()
			}
			out := &countingWriter{w: f.IO.Out}
			r, err := ops.ExportDB(cmd.Context(), f, e, s, plain, out, pr)
			if err != nil {
				if c != nil {
					c.fail()
				}
				if out.n == 0 {
					return err
				}
				return app.Errorf("%w", err).WithHint("what was written isn't the whole database")
			}
			f.IO.Status.Outcome = fmt.Sprintf("Exported %s from %s: %d tables, %s.", r.Site, r.Environment, r.Tables, size(r.Bytes))
			if c != nil {
				c.done(fmt.Sprintf("%d tables, %s", r.Tables, size(r.Bytes)))
			} else {
				// To stderr: the result is the database.
				progress(f, "%s", f.IO.Status.Outcome)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&plain, "plain", false, "Don't compress it")
	return cmd
}

func newDBImport(f *app.Factory) *cobra.Command {
	var undo bool
	var domain string
	cmd := &cobra.Command{
		Use:         "import <env> [site] <file>",
		Short:       "Replace a site's database with a dump (--undo goes back)",
		Annotations: map[string]string{listIn: "content", reports: "true"},
		Long: `Replaces the site's database with a dump: one that trellis db export wrote, or
any other SQL dump. It may be compressed with zstd or gzip; - reads stdin.

Nothing changes until all of it has arrived: it's imported into a database
of its own and swapped in at once. If anything fails, the site keeps the
database it had. What it replaces is kept, and --undo goes back to it.

URLs are changed to the environment's domain: from the domain an export says
it's from, or --from-domain for other dumps. WordPress's database update runs
on it, as after a deploy. Everything else is as it is in the dump: pull's
settings (pull.skip, pull.after) aren't used.

This is how to launch a site, restore a backup or move a site from another
host. For a fresh copy of production elsewhere, use trellis pull.`,
		Example: examples("trellis db import production backup.sql.zst", "trellis db import production old-host.sql.gz --from-domain old.example.com", "trellis db import production --undo"),
		Args:    needEnv(1, 3), ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
			if len(args) == 0 {
				return completeEnvs(f)(cmd, args, toComplete)
			}
			return nil, cobra.ShellCompDirectiveDefault
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if undo {
				e, s, err := envAndSite(f, args, "db import --undo")
				if err != nil {
					return err
				}
				return undoImport(cmd, f, e, s)
			}
			if len(args) < 2 {
				return &app.Error{Message: "db import needs a file", Hint: "usage: trellis db import <env> [site] <file>"}
			}
			file := args[len(args)-1]
			e, s, err := envAndSite(f, args[:len(args)-1], "db import")
			if err != nil {
				return err
			}
			var in io.Reader = f.IO.In
			if file != "-" {
				o, err := os.Open(file)
				if err != nil {
					return err
				}
				defer func() { _ = o.Close() }()
				in = o
			}
			if e.Name != config.DevelopmentEnv {
				q := fmt.Sprintf("This replaces %s's database on %s.", s.Name, e.Name)
				if err := f.IO.ConfirmName(q, e.Name, f.Yes); err != nil {
					return err
				}
			}
			c := startContent(f, "Import", s.Name+" on "+e.Name)
			r, err := ops.ImportDB(cmd.Context(), f, e, s, domain, in, c.progress())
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
			outcome(f, "Imported %s on %s: %s.", r.Site, r.Environment, copied(r.Tables, r.Bytes, r.URLs, r.Duration))
			if r.Undo {
				next(f, "Undo", "trellis db import "+rollbackArgs(e.Name, s.Name, len(e.Sites))+" --undo")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&undo, "undo", false, "Go back to the database before the last import")
	cmd.Flags().StringVar(&domain, "from-domain", "", "The `domain` the dump's URLs are on, if trellis didn't make it")
	return cmd
}

// envAndSite is <env> [site].
func envAndSite(f *app.Factory, args []string, cmd string) (*config.Environment, config.Site, error) {
	if len(args) > 2 {
		return nil, config.Site{}, &app.Error{Message: "too many arguments: " + args[2], Hint: "usage: trellis " + cmd + " <env> [site]"}
	}
	e, err := environment(f, args[0])
	if err != nil {
		return nil, config.Site{}, err
	}
	s, err := site(e, arg(args, 1), anySite, cmd)
	return e, s, err
}

// countingWriter counts what's written through it.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
