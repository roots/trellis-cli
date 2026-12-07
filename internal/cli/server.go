package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newServer(f *app.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:         "server",
		Short:       "Update or reboot an environment's server",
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
				next(f, "Reboot", "trellis server reboot "+u.Environment)
			}
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:         "reboot <env>",
		Annotations: map[string]string{reports: "true"},
		Short:       "Reboot the server and wait for it to come back",
		Long: `Reboots the environment's server, waits for it to come back, then shows
its status. A reboot finishes installing updates that need one (a new
kernel), which status and plan point out.

It doesn't cut anything off: it refuses while an apply, a deploy or a
database import is running, and the server holds off until automatic
updates finish. The sites are down until the server is back, usually
under a minute, so it asks first, except for development.

Exits 1 when the server comes back with errors status would report.`,
		Example:           examples("trellis server reboot production"),
		Args:              needEnv(1, 1),
		ValidArgsFunction: completeEnvs(f),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := environment(f, args[0])
			if err != nil {
				return err
			}
			if e.Name != config.DevelopmentEnv {
				q := fmt.Sprintf("Reboot %s's server (%s)? Its sites are down until it's back, usually under a minute.", e.Name, f.ServerLabel(e))
				if err := f.IO.Confirm(q, f.Yes); err != nil {
					return err
				}
			}
			r, err := ops.ServerReboot(cmd.Context(), f, e)
			if err != nil {
				return err
			}
			statuses, serr := ops.Status(cmd.Context(), f, []string{e.Name})
			if f.JSON {
				out := map[string]any{"rebooted": r}
				if serr == nil {
					out["status"] = statuses[0]
				}
				if err := printJSON(f, out); err != nil {
					return err
				}
			} else if serr == nil {
				result(f, "")
				printStatus(f, statuses[0])
			}
			if serr != nil {
				return fmt.Errorf("%s is back, but its status couldn't be read: %w", r.Server, serr)
			}
			if statuses[0].State == ops.StateError || statuses[0].State == ops.StateUnreachable {
				return app.Exit(app.ExitError)
			}
			return nil
		},
	})
	return cmd
}
