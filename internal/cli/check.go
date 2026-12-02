package cli

import (
	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newCheck(f *app.Factory) *cobra.Command {
	var configOnly bool
	cmd := &cobra.Command{
		Use:     "check [env]...",
		Short:   "Check trellis.yml, secrets and keys without touching servers",
		GroupID: "project",
		Long: `Checks every environment (or the ones named): trellis.yml, and that each
compiles with its secrets, keys and server files. It never connects to a
server, so it's safe in CI and editors.`,
		Example:           examples("trellis check", "trellis check production --json"),
		ValidArgsFunction: completeEnvs(f),
		RunE: func(cmd *cobra.Command, envs []string) error {
			res, err := ops.Check(f, envs, configOnly)
			if err != nil {
				return err
			}
			if f.JSON {
				if err := printJSON(f, res); err != nil {
					return err
				}
			} else {
				for _, r := range res.Environments {
					mark := "✓"
					if !r.OK {
						mark = "✗"
					}
					result(f, "%s %s", mark, r.Environment)
					for _, e := range r.Errors {
						result(f, "    error: %s", e)
					}
					for _, w := range r.Warnings {
						result(f, "    warning: %s", w)
					}
				}
			}
			if !res.OK {
				return app.Exit(app.ExitError)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&configOnly, "config-only", false, "Check trellis.yml only (no secrets, keys or server files)")
	return cmd
}
