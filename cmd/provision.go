package cmd

import (
	"flag"
	"strings"

	"github.com/hashicorp/cli"
	"github.com/posener/complete"
	"github.com/roots/trellis-cli/command"
	"github.com/roots/trellis-cli/pkg/ansible"
	"github.com/roots/trellis-cli/pkg/flags"
	"github.com/roots/trellis-cli/trellis"
)

func NewProvisionCommand(ui cli.Ui, trellis *trellis.Trellis) *ProvisionCommand {
	c := &ProvisionCommand{UI: ui, Trellis: trellis}
	c.init()
	return c
}

type ProvisionCommand struct {
	UI        cli.Ui
	flags     *flag.FlagSet
	extraVars flags.StringSliceVar
	tags      string
	skipTags  string
	Trellis   *trellis.Trellis
	verbose   bool
}

func (c *ProvisionCommand) init() {
	c.flags = flag.NewFlagSet("", flag.ContinueOnError)
	c.flags.Usage = func() { c.UI.Info(c.Help()) }
	c.flags.Var(&c.extraVars, "extra-vars", "Additional variables which are passed through to Ansible as 'extra-vars'")
	c.flags.StringVar(&c.tags, "tags", "", "only run roles and tasks tagged with these values")
	c.flags.StringVar(&c.skipTags, "skip-tags", "", "skip roles and tasks tagged with these values")
	c.flags.BoolVar(&c.verbose, "verbose", false, "Enable Ansible's verbose mode")
}

func (c *ProvisionCommand) Run(args []string) int {
	if err := c.Trellis.LoadProject(); err != nil {
		c.UI.Error(err.Error())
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

	environment := args[0]

	environmentErr := c.Trellis.ValidateEnvironment(environment)
	if environmentErr != nil {
		c.UI.Error(environmentErr.Error())
		return 1
	}

	galaxyInstallCommand := &GalaxyInstallCommand{c.UI, c.Trellis}
	galaxyInstallCommand.Run([]string{})

	playbook := ansible.Playbook{
		Name:    "server.yml",
		Env:     environment,
		Verbose: c.verbose,
	}

	for _, extraVars := range c.extraVars {
		playbook.AddExtraVars(extraVars)
	}

	if c.tags != "" {
		playbook.AddArg("--tags", c.tags)
	}

	if c.skipTags != "" {
		playbook.AddArg("--skip-tags", c.skipTags)
	}

	if environment == "development" {
		playbook.SetName("dev.yml")
		playbook.SetInventory(c.Trellis.VmInventoryPath())
	}

	provision := command.WithOptions(
		command.WithUiOutput(c.UI),
		command.WithLogging(c.UI),
	).Cmd("ansible-playbook", playbook.CmdArgs())

	if environment == "development" {
		// Only for this command: `trellis doctor --fix` may provision other
		// environments afterwards in the same process.
		provision.Env = append(provision.Environ(), "ANSIBLE_HOST_KEY_CHECKING=false")
	}

	if err := provision.Run(); err != nil {
		c.UI.Error(err.Error())
		return 1
	}

	return 0
}

func (c *ProvisionCommand) Synopsis() string {
	return "Provisions the specified environment"
}

func (c *ProvisionCommand) Help() string {
	helpText := `
Usage: trellis provision [options] ENVIRONMENT

Provisions a server on the specified environment.

This is considered a safe operation and can be re-run on existing servers to apply new configuration changes.
See https://roots.io/trellis/docs/remote-server-setup/#provision for more details.

Provision the production environment:

  $ trellis provision production

Multiple args within quotes, separated by space:

  $ trellis provision --extra-vars "key1=value key2=value" --tags "users mail" production

Provision the production environment but only run the 'users' role:

  $ trellis provision --tags users production

Provision and provide extra vars to Ansible:

  $ trellis provision --extra-vars key=value production

Arguments:
  ENVIRONMENT Name of environment (ie: production)
  
Options:
      --extra-vars  (multiple) Set additional variables as key=value or YAML/JSON, if filename prepend with @
      --skip-tags   (multiple) Skip roles and tasks tagged with these values
      --tags        (multiple) Only run roles and tasks tagged with these values
      --verbose     Enable Ansible's verbose mode
  -h, --help        Show this help
`

	return strings.TrimSpace(helpText)
}

func (c *ProvisionCommand) AutocompleteArgs() complete.Predictor {
	return c.Trellis.AutocompleteEnvironment(c.flags)
}

func (c *ProvisionCommand) AutocompleteFlags() complete.Flags {
	return complete.Flags{
		"--extra-vars": complete.PredictNothing,
		"--skip-tags":  complete.PredictNothing,
		"--tags":       complete.PredictNothing,
		"--verbose":    complete.PredictNothing,
	}
}
