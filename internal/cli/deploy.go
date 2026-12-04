package cli

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/deploy"
	"github.com/roots/trellis-cli/v2/internal/ops"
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
			d, err := ops.Deploy(cmd.Context(), f, e, s, ref, ops.DeployProgress{
				Building: func(site string, src deploy.Source) {
					progress(f, "Building %s at %s (%s)…", site, src.From, src.Commit[:7])
					for _, n := range src.Notes {
						progress(f, "Note: %s", n)
					}
				},
				Event: event(f),
			})
			if d != nil {
				for _, w := range d.Warnings {
					f.Warn("%s", w)
				}
			}
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, d)
			}
			outcome(f, "Deployed %s to %s: release %s (%s).", d.Site, d.Environment, d.Release, d.Duration.Round(100*time.Millisecond))
			result(f, "Undo with: trellis rollback %s", rollbackArgs(e.Name, s.Name, len(e.Sites)))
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
			r, err := ops.Rollback(cmd.Context(), f, e, s, event(f))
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
