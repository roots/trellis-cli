package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newCI(f *app.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "ci <cmd>",
		Short:   "Set up deploys from CI (GitHub Actions)",
		GroupID: "project",
		Long:    "Sets up deploys from CI. Deploys read no secrets: CI gets a key that logs in\nas web, which can deploy, but can't apply, decrypt secrets or become root.",
	}
	cmd.AddCommand(ciGitHub(f))
	return cmd
}

func ciGitHub(f *app.Factory) *cobra.Command {
	var o ops.CIGitHubOptions
	cmd := &cobra.Command{
		Use:   "github <env> [site]",
		Short: "Deploy a site from GitHub Actions",
		Long: `Sets up GitHub Actions to deploy a site to an environment:

  1. Makes a deploy key, which can only log in as web, and puts its public
     half in keys/ci-<env>.pub with deploy access to the environment.
  2. Adds the server's host keys to known_hosts, beside trellis.yml. They're
     read over your own connection, and CI trusts no others.
  3. Keeps the private key in a secret of the GitHub environment <env>,
     which only the site's branch can deploy to (--any-branch: any branch).
     It goes straight to GitHub and isn't kept anywhere else.
  4. Writes .github/workflows/deploy-<env>.yml, which deploys when someone
     runs it, or also on every push to the branch (--push; in a terminal, it
     asks). A workflow that's there already is kept as it is.

Then trellis apply <env> lets the key in, and you commit and push. Running
it again replaces the key.

It needs the GitHub CLI (gh), logged in. Private repositories on GitHub Free
have no environment secrets: --repo-secret uses a repository secret, which
workflows on any branch can read.

Arguments
  env    an environment in trellis.yml
  site   needed when the environment has more than one site`,
		Example: examples(
			"trellis ci github production",
			"trellis ci github staging --push --any-branch",
		),
		Args:              needEnv(1, 2),
		ValidArgsFunction: completeEnvSite(f, anySite),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := environment(f, args[0])
			if err != nil {
				return err
			}
			s, err := site(e, arg(args, 1), anySite, "ci github")
			if err != nil {
				return err
			}
			c, err := ops.PlanCIGitHub(cmd.Context(), f, e, s, o)
			if err != nil {
				return err
			}
			if !c.WorkflowKept && !cmd.Flags().Changed("push") {
				i, err := f.IO.Choose("When should GitHub deploy to "+e.Name+"?", []string{
					"When someone runs the workflow",
					"On every push to " + c.Branch + ", and when someone runs it",
				}, f.Yes)
				if err != nil {
					return err
				}
				c.SetPush(i == 1)
			}
			if !f.JSON {
				describeCI(f, c)
			}
			if err := f.IO.Confirm("Set this up?", f.Yes); err != nil {
				return err
			}
			if err := c.Make(cmd.Context(), f); err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, c)
			}
			outcome(f, "Set up deploys of %s to %s from GitHub Actions.", c.Site, c.Environment)
			var next []string
			if c.Apply {
				next = append(next, "trellis apply "+c.Environment+", which lets the key in")
			}
			if len(c.Files) > 0 {
				next = append(next, "commit and push "+and(c.Files))
			}
			run := "deploy: gh workflow run " + strings.TrimPrefix(c.Workflow, ".github/workflows/")
			if c.Push {
				run += ", or push to " + c.Branch
			}
			next = append(next, run)
			result(f, "\nNext:")
			for i, n := range next {
				result(f, "  %d. %s", i+1, n)
			}
			if c.WorkflowKept {
				result(f, "\n%s was there already: check it deploys with secrets.%s.", c.Workflow, c.Secret)
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&o.Push, "push", false, "Also deploy every push to the site's branch")
	fl.BoolVar(&o.AnyBranch, "any-branch", false, "Let workflow runs on any branch deploy, not only the site's")
	fl.BoolVar(&o.RepoSecret, "repo-secret", false, "Keep the key in a repository secret (private repositories on GitHub Free)")
	fl.StringVar(&o.Repo, "repo", "", "Set up `OWNER/REPO` instead of the site's repository")
	return cmd
}

// describeCI shows what ci github will set up, before asking.
func describeCI(f *app.Factory, c *ops.CIGitHub) {
	result(f, "Deploys of %s to %s from GitHub Actions, in %s:", c.Site, c.Environment, c.Repository)
	when := "when someone runs it"
	if c.Push {
		when += ", and on every push to " + c.Branch
	}
	if c.WorkflowKept {
		when = "there already, kept as it is"
	}
	result(f, "  workflow   %s: %s", c.Workflow, when)
	switch {
	case c.GitHubEnvironment == "":
		result(f, "  secret     %s, a repository secret: workflows on any branch can read it", c.Secret)
	case c.AnyBranch:
		result(f, "  secret     %s, in the GitHub environment %s, which any branch can deploy to", c.Secret, c.GitHubEnvironment)
	default:
		result(f, "  secret     %s, in the GitHub environment %s, which only %s can deploy to", c.Secret, c.GitHubEnvironment, c.Branch)
	}
	replaces := ""
	if c.Replaces {
		replaces = ", replacing the key made before"
	}
	result(f, "  key        %s: %s (deploy access to %s%s)", c.KeyFile, keyLine(c.Key), c.Environment, replaces)
	for i, k := range c.HostKeys {
		label := "host keys"
		if i > 0 {
			label = ""
		}
		result(f, "  %-9s  %s", label, fmt.Sprintf("%s %s", k.Type, k.Fingerprint))
	}
}
