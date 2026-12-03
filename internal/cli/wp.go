package cli

import (
	"path"
	"slices"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/release"
)

// wordpressSites are the sites wp works on.
var wordpressSites = siteFilter{
	fits: func(s config.Site) bool { return s.Type == config.TypeWordPress },
	what: "for WordPress sites",
}

func newWP(f *app.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "wp [env] [site] <command>",
		Short:   "Run WP-CLI (in development unless you name an environment)",
		GroupID: "develop",
		Long: `Runs WP-CLI on the environment's server, in the site's current release, as
web (the user PHP runs as), with a terminal when you have one.

The first argument is an environment only if trellis.yml has one by that
name, and the next a site only if the environment has it; everything else
is WP-CLI's. Put -- first for a command that starts with a flag.`,
		Example: examples(
			"trellis wp plugin list",
			"trellis wp production plugin install query-monitor --activate",
			"trellis wp staging shop.example.com cache flush",
			"trellis wp -- --info",
		),
		ValidArgsFunction: completeEnvSite(f, wordpressSites),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, s, rest, err := envSiteArgs(f, args, cmd.ArgsLenAtDash(), wordpressSites, "wp")
			if err != nil {
				return err
			}
			if len(rest) == 0 {
				return &app.Error{Message: "wp needs a WP-CLI command", Hint: "e.g. trellis wp plugin list"}
			}
			ep, err := f.Endpoint(cmd.Context(), e, app.Admin)
			if err != nil {
				return err
			}
			t := ep.Target
			t.RunAs = "web"
			dir := path.Join(release.Root, s.Name, "current")
			return passExit(ep.SSH.Interactive(cmd.Context(), t, dir, append([]string{"wp"}, rest...), tty(f), f.IO.In, f.IO.Out, f.IO.ErrOut))
		},
	}
	// WP-CLI's flags are WP-CLI's: trellis's own stop at the first argument.
	cmd.Flags().SetInterspersed(false)
	return cmd
}

// envSiteArgs splits [env] [site] <rest>: the first argument is an
// environment only if trellis.yml has it (else development), the next a
// site only if that environment has it (else its one site that fits).
// Arguments after -- (dash, from cobra) are never an environment or site.
func envSiteArgs(f *app.Factory, args []string, dash int, filter siteFilter, cmdName string) (*config.Environment, config.Site, []string, error) {
	p, err := f.Project()
	if err != nil {
		return nil, config.Site{}, nil, err
	}
	matchable := len(args)
	if dash >= 0 {
		matchable = dash
	}
	env := config.DevelopmentEnv
	i := 0
	if i < matchable && slices.Contains(p.Config.EnvironmentNames(), args[i]) {
		env = args[i]
		i++
	}
	e, err := environment(f, env)
	if err != nil {
		return nil, config.Site{}, nil, err
	}
	name := ""
	if i < matchable && slices.Contains(siteNames(e), args[i]) {
		name = args[i]
		i++
	}
	s, err := site(e, name, filter, cmdName)
	if err != nil {
		return nil, config.Site{}, nil, err
	}
	rest := args[i:]
	// After the environment and site, a -- cobra left in place (flag
	// parsing stopped before it) only separates.
	if len(rest) > 0 && rest[0] == "--" && i > 0 {
		rest = rest[1:]
	}
	return e, s, rest, nil
}

// tty reports whether a remote command gets a terminal: when you're at
// one, reading and seeing its output.
func tty(f *app.Factory) bool { return f.IO.CanPrompt() && f.IO.IsTerminal() }
