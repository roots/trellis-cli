package cmd

import (
	"flag"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/cli"
	"github.com/posener/complete"
	"github.com/roots/trellis-cli/command"
	"github.com/roots/trellis-cli/pkg/ansible"
	"github.com/roots/trellis-cli/trellis"
)

type XdebugTunnelOpenCommand struct {
	UI      cli.Ui
	Trellis *trellis.Trellis
	flags   *flag.FlagSet
	verbose bool
}

func NewXdebugTunnelOpenCommand(ui cli.Ui, trellis *trellis.Trellis) *XdebugTunnelOpenCommand {
	c := &XdebugTunnelOpenCommand{UI: ui, Trellis: trellis}
	c.init()
	return c
}

func (c *XdebugTunnelOpenCommand) init() {
	c.flags = flag.NewFlagSet("", flag.ContinueOnError)
	c.flags.Usage = func() { c.UI.Info(c.Help()) }
	c.flags.BoolVar(&c.verbose, "verbose", false, "Enable Ansible's verbose mode")
}

func warnXdebugTunnelDeprecated(ui cli.Ui) {
	ui.Warn("DEPRECATED: 'trellis xdebug-tunnel' is deprecated. Xdebug was removed from Trellis.")
	ui.Warn("This command will be removed in a future version.\n")
}

func checkXdebugTunnelPlaybook(ui cli.Ui, t *trellis.Trellis) bool {
	if _, err := os.Stat(filepath.Join(t.Path, "xdebug-tunnel.yml")); err != nil {
		ui.Error("Error: xdebug-tunnel.yml not found. This Trellis version doesn't include Xdebug.")
		ui.Error("See https://roots.io/trellis/docs/debugging-php/")
		return false
	}

	return true
}

func (c *XdebugTunnelOpenCommand) Run(args []string) int {
	warnXdebugTunnelDeprecated(c.UI)

	if err := c.Trellis.LoadProject(); err != nil {
		c.UI.Error(err.Error())
		return 1
	}

	if !checkXdebugTunnelPlaybook(c.UI, c.Trellis) {
		return 1
	}

	c.Trellis.CheckVirtualenv(c.UI)

	if err := c.flags.Parse(args); err != nil {
		return 1
	}

	args = c.flags.Args()

	commandArgumentValidator := &CommandArgumentValidator{required: 1, optional: 0}
	commandArgumentErr := commandArgumentValidator.validate(args)
	if commandArgumentErr != nil {
		c.UI.Error(commandArgumentErr.Error())
		c.UI.Output(c.Help())
		return 1
	}

	host := args[0]

	playbook := ansible.Playbook{
		Name:    "xdebug-tunnel.yml",
		Verbose: c.verbose,
		ExtraVars: map[string]string{
			"xdebug_tunnel_inventory_host": host,
			"xdebug_remote_enable":         "1",
			"sshd_allow_tcp_forwarding":    "yes",
		},
	}

	xdebugOpen := command.WithOptions(command.WithTermOutput(), command.WithLogging(c.UI)).Cmd("ansible-playbook", playbook.CmdArgs())

	if err := xdebugOpen.Run(); err != nil {
		c.UI.Error(err.Error())
		return 1
	}

	return 0
}

func (c *XdebugTunnelOpenCommand) Synopsis() string {
	return "Opens a remote SSH tunnel to allow remote Xdebug connections."
}

func (c *XdebugTunnelOpenCommand) Help() string {
	helpText := `
Usage: trellis xdebug-tunnel open [options] HOST

Opens a remote SSH tunnel to allow remote Xdebug connections.

Deprecated: Xdebug was removed from Trellis. This command only works with
Trellis versions that include xdebug-tunnel.yml.

Documentation: https://roots.io/trellis/docs/debugging-php/

Open Xdebug tunnel on host 1.2.3.4:

  $ trellis xdebug-tunnel open 1.2.3.4

Arguments:
  HOST Host (IP or name) to open the xdebug tunnel on

Options:
      --verbose Enable Ansible's verbose mode
  -h, --help    show this help
`

	return strings.TrimSpace(helpText)
}

func (c *XdebugTunnelOpenCommand) AutocompleteFlags() complete.Flags {
	return complete.Flags{
		"--verbose": complete.PredictNothing,
	}
}
