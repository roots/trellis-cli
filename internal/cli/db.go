package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newDB(f *app.Factory) *cobra.Command {
	var tunnel bool
	var port int
	cmd := &cobra.Command{
		Use:     "db [env] [site]",
		Short:   "Open a site's database: a mysql prompt, or --tunnel for your SQL app",
		GroupID: "develop",
		Long: `Opens a mysql prompt in the site's database, on the environment's server
(development's VM unless you name an environment).

With --tunnel, it forwards a port on this machine to the database over SSH
and prints how to connect: any SQL app, mysqldump or script connects to
127.0.0.1 as if the database were local. The database is never exposed to
the network. The port is the first free one from 3307 (the same each time,
so saved connections keep working), or --port. Ctrl-C closes it.

The first argument is an environment only if trellis.yml has one by that
name, and the next a site only if the environment has it.`,
		Example:           examples("trellis db", "trellis db production", "trellis db production --tunnel", "trellis db staging shop.example.com --tunnel --port 3310"),
		ValidArgsFunction: completeEnvSite(f, anySite),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, s, rest, err := envSiteArgs(f, args, -1, anySite, "db")
			if err != nil {
				return err
			}
			if len(rest) > 0 {
				return &app.Error{Message: fmt.Sprintf("%s isn't an environment or one of %s's sites", rest[0], e.Name), Hint: "usage: trellis db [env] [site]"}
			}
			if cmd.Flags().Changed("port") && !tunnel {
				return &app.Error{Message: "--port is for --tunnel"}
			}
			if tunnel {
				return ops.OpenDBTunnel(cmd.Context(), f, e, s, port, func(t ops.DBTunnel) {
					if f.JSON {
						_ = printJSON(f, t)
						return
					}
					result(f, "%s's database on %s, through SSH:", t.Site, e.Name)
					result(f, "  host      %s\n  port      %d\n  user      %s\n  password  %s\n  database  %s", t.Host, t.Port, t.User, t.Password, t.Database)
					if t.TLS {
						result(f, "  The database expects TLS; its certificate names its own host, not 127.0.0.1.")
					}
					progress(f, "Ctrl-C closes the tunnel.")
				})
			}
			if e.Database != nil {
				return app.Errorf("%s's database is external (%s)", e.Name, e.Database.Host).
					WithHint("connect with: trellis db %s %s --tunnel", e.Name, s.Name)
			}
			ep, err := f.Endpoint(cmd.Context(), e, app.Admin)
			if err != nil {
				return err
			}
			// As root, over MariaDB's socket: no password to look up.
			return passExit(ep.SSH.Interactive(cmd.Context(), ep.Target, "/", []string{"mariadb", s.DBName()}, tty(f), f.IO.In, f.IO.Out, f.IO.ErrOut))
		},
	}
	cmd.Flags().BoolVar(&tunnel, "tunnel", false, "Forward a port on this machine to the database, for SQL apps")
	cmd.AddCommand(newDBExport(f), newDBImport(f))
	cmd.Flags().IntVar(&port, "port", 0, "The tunnel's `port` on this machine (default: the first free from 3307)")
	return cmd
}
