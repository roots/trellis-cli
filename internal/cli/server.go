package cli

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newServer(f *app.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:         "server",
		Short:       "Create, update, reboot or reach an environment's server",
		GroupID:     "servers",
		Annotations: map[string]string{expand: "true"},
	}
	cmd.AddCommand(&cobra.Command{
		Use:         "update <env>",
		Annotations: map[string]string{reports: "true"},
		Short:       "Install waiting package updates now",
		Long: `Installs the package updates waiting on the environment's server now, as
the nightly automatic updates would (and whatever auto_updates allows).`,
		Example:           examples("trellis server update production"),
		Args:              needEnv(1, 1),
		ValidArgsFunction: completeEnvs(f),
		RunE: func(cmd *cobra.Command, args []string) error {
			st := f.IO.UI.Start("Update", args[0]+"'s packages")
			u, err := ops.ServerUpdate(cmd.Context(), f, args[0], func(e engine.Event) {
				text := strings.TrimSpace(e.Op + " " + e.Target)
				st.Detail(text)
				st.Say(text)
			})
			if err != nil {
				st.Fail("the update failed")
				return err
			}
			if n := len(u.Upgraded); n > 0 {
				st.Done(plural(n, "package") + " updated")
			} else {
				st.Done("nothing to update")
			}
			if f.JSON {
				return printJSON(f, u)
			}
			switch n := len(u.Upgraded); n {
			case 0:
				outcome(f, "%s is up to date.", u.Server)
			default:
				outcome(f, "Updated %d packages on %s: %s.", n, u.Server, strings.Join(u.Upgraded, ", "))
			}
			if len(u.Waiting) > 0 {
				result(f, "  %s", f.IO.UI.OutTheme.Dim("Still waiting (pinned, held, or not allowed by auto_updates): "+strings.Join(u.Waiting, ", ")+"."))
			}
			if u.RebootRequired {
				f.Warn("%s needs a reboot to finish updating.", u.Server)
			}
			return nil
		},
	})
	return cmd
}
