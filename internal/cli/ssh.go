package cli

import (
	"slices"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/remote"
)

func newSSH(f *app.Factory) *cobra.Command {
	var as string
	cmd := &cobra.Command{
		Use:     "ssh [env] [-- <command>]",
		Short:   "Log in to a server (as admin; --as web or root)",
		GroupID: "develop",
		Long: `Logs in to the environment's server (development's VM unless you name an
environment) as admin, who has passwordless sudo, or with --as, as web
(the user PHP and deploys run as) or root. Everything after -- runs
instead of a shell.`,
		Example: examples(
			"trellis ssh",
			"trellis ssh production",
			"trellis ssh production --as web",
			"trellis ssh production -- df -h",
		),
		ValidArgsFunction: completeEnvs(f),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, command := args, []string(nil)
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				target, command = args[:dash], args[dash:]
			}
			if err := needEnv(0, 1)(cmd, target); err != nil {
				return err
			}
			if !slices.Contains([]string{"admin", "web", "root"}, as) {
				return &app.Error{Message: "--as must be admin, web or root"}
			}
			env := config.DevelopmentEnv
			if len(target) == 1 {
				env = target[0]
			}
			e, err := environment(f, env)
			if err != nil {
				return err
			}
			ep, err := f.Endpoint(cmd.Context(), e, app.Admin)
			if err != nil {
				return err
			}
			t, become := loginAs(ep, as, f.Conn.User != "")
			argv := command
			if become != nil {
				argv = append(become, command...)
			}
			return passExit(ep.SSH.Shell(cmd.Context(), t, argv, tty(f), f.IO.In, f.IO.Out, f.IO.ErrOut))
		},
	}
	cmd.Flags().StringVar(&as, "as", "admin", "Log in as `user`: admin, web or root")
	return cmd
}

// loginAs is who ssh logs in as to be as, and what it runs to become as
// from there. People log in to servers as admin; root logs in directly
// (it accepts admins' keys, even before admin exists on a new server); web
// is admin's sudo. A VM's user, which has passwordless sudo, stands in for
// admin. With --user (userSet), that user logs in.
func loginAs(ep *app.Endpoint, as string, userSet bool) (t remote.Target, become []string) {
	t = ep.Target
	t.RunAs = ""
	if !ep.VM && !userSet && as != "root" {
		t.User = "admin"
	}
	switch {
	case as == "web":
		become = []string{"sudo", "-iu", "web"}
	case as == "root" && t.User != "root":
		become = []string{"sudo", "-i"}
	}
	return t, become
}
