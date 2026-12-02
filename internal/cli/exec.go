package cli

import (
	"path"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/release"
)

func newExec(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:     "exec <env> [site] -- <cmd>",
		Short:   "Run a command on a server, in the site's release, as web",
		GroupID: "develop",
		Long: `Runs a command on the environment's server, in the site's current release,
as web (the user PHP and deploys run as), with a terminal when you have
one. Everything after -- is the command.`,
		Example:           examples("trellis exec production -- wp plugin list", "trellis exec production api.example.com -- bin/console cache:clear"),
		ValidArgsFunction: completeEnvSite(f, anySite),
		RunE: func(cmd *cobra.Command, args []string) error {
			dash := cmd.ArgsLenAtDash()
			if dash < 0 || dash == len(args) {
				return &app.Error{Message: "exec needs a command after --", Hint: "usage: trellis exec <env> [site] -- <command>..."}
			}
			target, command := args[:dash], args[dash:]
			if err := needEnv(1, 2)(cmd, target); err != nil {
				return err
			}
			e, err := environment(f, target[0])
			if err != nil {
				return err
			}
			s, err := site(e, arg(target, 1), anySite, "exec")
			if err != nil {
				return err
			}
			sess, srv, err := f.Session(cmd.Context(), e, app.Admin)
			if err != nil {
				return err
			}
			t := srv.Target
			t.RunAs = "web"
			dir := path.Join(release.Root, s.Name, "current")
			return sess.SSH.Interactive(cmd.Context(), t, dir, command, f.IO.CanPrompt(), f.IO.In, f.IO.Out, f.IO.ErrOut)
		},
	}
}
