package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/ops"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/ui"
)

func newDeploy(f *app.Factory) *cobra.Command {
	var ref string
	cmd := &cobra.Command{
		Use:         "deploy <env> [site]",
		Annotations: map[string]string{reports: "true"},
		Short:       "Build the site's branch and release it (--ref for another commit)",
		GroupID:     "ship",
		Long: `Builds a site and releases it on an environment's server.

  1. Picks the commit: the site's branch as it is on its remote. In CI, the
     checked-out commit. --ref picks anything your clone has.
  2. Builds it on this machine: the site type's build (WordPress: composer
     install), then deploy.build.
  3. Uploads it, links shared files, runs deploy.release, switches the site
     to it, and keeps the last releases (deploy.keep).

If anything fails before the switch, the site is unchanged. To undo a
release: trellis rollback <env>.

Deploys log in as web (as access.admins and access.deploy can) and read no
secrets, so a deploy key is all CI needs: $TRELLIS_SSH_KEY holds it (trellis
ci github sets that up).

Arguments
  env    an environment in trellis.yml
  site   needed when the environment has more than one site`,
		Example:           examples("trellis deploy production", "trellis deploy staging shop.example.com --ref feature/checkout"),
		Args:              needEnv(1, 2),
		ValidArgsFunction: completeEnvSite(f, anySite),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := environment(f, args[0])
			if err != nil {
				return err
			}
			s, err := site(e, arg(args, 1), anySite, "deploy")
			if err != nil {
				return err
			}
			d, err := ops.Deploy(cmd.Context(), f, e, s, ref)
			if d != nil {
				for _, w := range d.Warnings {
					f.Warn("%s", w)
				}
			}
			if err != nil {
				return err
			}
			undo := "trellis rollback " + rollbackArgs(e.Name, s.Name, len(e.Sites))
			url := stack.Scheme(s) + "://" + s.Domain
			if path := f.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
				if err := deploySummary(path, d, url, undo); err != nil {
					f.Warn("couldn't write the job summary: %v", err)
				}
			}
			if f.JSON {
				return printJSON(f, d)
			}
			th := f.IO.UI.OutTheme
			result(f, "")
			f.IO.Status.Outcome = fmt.Sprintf("Deployed %s to %s", d.Site, d.Environment)
			took := ""
			if d.Duration >= 100*time.Millisecond {
				took = " " + th.Dim("("+ui.Duration(d.Duration)+")")
			}
			result(f, "%s %s%s", th.OK(), th.Bold(f.IO.Status.Outcome), took)
			if s.Domain != "" {
				result(f, "  %s", th.Command(url))
			}
			if n := d.NewCommits; n != nil {
				result(f, "  %s", th.Dim(fmt.Sprintf("%s since the release before (%s)", plural(*n, "new commit"), d.Replaced)))
			}
			next(f, "Undo", undo)
			return nil
		},
	}
	cmd.Flags().StringVar(&ref, "ref", "", "Deploy `ref` instead: a branch, tag or commit your clone has")
	return cmd
}

func newRollback(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:         "rollback <env> [site]",
		Annotations: map[string]string{reports: "true"},
		Short:       "Switch back to the previous release",
		GroupID:     "ship",
		Long: `Switches the site back to the release before the current one, and reloads
or restarts what a deploy would. It logs in as web, like deploys.`,
		Example:           examples("trellis rollback production"),
		Args:              needEnv(1, 2),
		ValidArgsFunction: completeEnvSite(f, anySite),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := environment(f, args[0])
			if err != nil {
				return err
			}
			s, err := site(e, arg(args, 1), anySite, "rollback")
			if err != nil {
				return err
			}
			r, err := ops.Rollback(cmd.Context(), f, e, s)
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, r)
			}
			outcome(f, "Rolled back %s on %s: %s → %s.", r.Site, r.Environment, r.From, r.To)
			return nil
		},
	}
}

func arg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

func rollbackArgs(env, site string, sites int) string {
	if sites > 1 {
		return env + " " + site
	}
	return env
}

// plural is n things: 1 new commit, 3 new commits.
func plural(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// deploySummary adds a deploy to GitHub Actions' job summary (the file
// $GITHUB_STEP_SUMMARY names), which shows on the run's page.
func deploySummary(path string, d *ops.Deployed, url, undo string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "### ✓ Deployed %s to %s\n\n", d.Site, d.Environment)
	fmt.Fprintf(&b, "- **Release** `%s`\n", d.Release)
	commit := "`" + d.Commit[:min(7, len(d.Commit))] + "`"
	if d.Described.Subject != "" {
		commit += " " + d.Described.Subject
	}
	if d.Described.Author != "" {
		commit += " · " + d.Described.Author
	}
	fmt.Fprintf(&b, "- **Commit** %s\n", commit)
	if n := d.NewCommits; n != nil {
		fmt.Fprintf(&b, "- **Since the release before** %s (`%s`)\n", plural(*n, "new commit"), d.Replaced)
	}
	fmt.Fprintf(&b, "- **Took** %s\n", ui.Duration(d.Duration))
	fmt.Fprintf(&b, "- **Site** %s\n", url)
	fmt.Fprintf(&b, "- **Undo** `%s`\n\n", undo)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = file.WriteString(b.String())
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	return err
}
