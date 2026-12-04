package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

const accessLong = `Who can reach the project's servers and secrets is access: in trellis.yml.
Each person has a file with their public keys, keys/<name>.pub, and a role:

  admin    logs in as root, deploys, and decrypts secrets
  deploy   deploys (CI, or a contractor)
  secrets  decrypts secrets, without any server access

Adding and removing people re-encrypts each environment's secrets to those
who should read them. Servers change with the next trellis apply.`

func newAccess(f *app.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "access <cmd>",
		Short:   "list, add or remove who can log in, deploy and decrypt secrets",
		GroupID: "project",
		Long:    accessLong,
	}
	cmd.AddCommand(accessList(f), accessAdd(f), accessRemove(f))
	return cmd
}

func accessList(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List who has access, where, and their keys",
		Long:    "Lists who trellis.yml gives access, in which environments, and their public\nkeys. Servers have them since the last trellis apply.",
		Example: examples("trellis access list", "trellis access list --json"),
		Args:    needEnv(0, 0),
		RunE: func(*cobra.Command, []string) error {
			p, err := f.Project()
			if err != nil {
				return err
			}
			people, err := ops.People(f)
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, map[string]any{"people": people})
			}
			all := len(p.Config.EnvironmentNames())
			width := 0
			for _, who := range people {
				width = max(width, len(who.Name))
			}
			for i, who := range people {
				if i > 0 {
					fmt.Fprintln(f.IO.Out)
				}
				var roles []string
				for _, role := range ops.Roles {
					envs := who.Roles[role]
					switch {
					case len(envs) == 0 || role != ops.RoleAdmin && len(who.Roles[ops.RoleAdmin]) == all:
						// Nothing, or no more than being an admin everywhere.
					case len(envs) == all:
						roles = append(roles, role)
					default:
						roles = append(roles, role+" ("+strings.Join(envs, ", ")+")")
					}
				}
				result(f, "%-*s  %s", width, who.Name, strings.Join(roles, ", "))
				for _, k := range who.Keys {
					result(f, "%-*s  %s", width, "", keyLine(k))
				}
				switch {
				case who.Error != "":
					result(f, "%-*s  ! %s", width, "", who.Error)
				case !who.Decrypts && (who.Roles[ops.RoleAdmin] != nil || who.Roles[ops.RoleSecrets] != nil):
					result(f, "%-*s  ! can't decrypt secrets with these keys", width, "")
				}
			}
			return nil
		},
	}
}

// keyLine describes a public key.
func keyLine(k ops.PublicKey) string {
	s := k.Type + " " + k.Fingerprint
	if k.Comment != "" {
		s += " " + k.Comment
	}
	return s
}

func accessAdd(f *app.Factory) *cobra.Command {
	var o ops.AccessAdd
	cmd := &cobra.Command{
		Use:   "add <who> [env]...",
		Short: "Add someone, or another key of theirs",
		Long: `Adds someone's public keys to keys/<name>.pub and gives them a role in the
environments you name (everywhere, unless you name some), then re-encrypts
the secrets of environments where they can read them. <who> is:

  github:<user>  their SSH keys on GitHub, fetched now; adding them again
                 fetches them again
  a public key   an SSH key or its file, or an age key (age1…)
  a name         someone in keys/, to give them a role or an environment

A new person is an admin, unless --role says otherwise (an age key only
decrypts secrets). Another key for someone leaves what they can do as it
is, except that an age key lets them decrypt secrets.

Secrets are decrypted with ed25519 and RSA SSH keys on disk. With another
type, or one only in an SSH agent (1Password's), they run ` + "`trellis secrets\nkeygen`" + ` and you add the age key it prints, with --name.`,
		Example: examples(
			"trellis access add github:alice",
			"trellis access add github:bob staging --role deploy",
			"trellis access add age1… --name alice",
		),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return &app.Error{Message: "access add needs someone to add", Hint: "usage: trellis access add <who> [env]..., e.g. trellis access add github:alice"}
			}
			return nil
		},
		ValidArgsFunction: completeAfterFirst(f, nil),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.Who, o.Envs = args[0], args[1:]
			c, err := ops.PlanAccessAdd(cmd.Context(), f, o)
			if err != nil {
				return err
			}
			return changeAccess(f, c, func() {
				switch {
				case len(c.Environments) == 0 && len(c.AddedKeys)+len(c.RemovedKeys) == 0:
					result(f, "Added %s (%s): their keys had that access already.", c.Name, c.Role)
				case len(c.AddedKeys) == 0 && len(c.RemovedKeys) == 0:
					result(f, "%s now has %s access to %s.", c.Name, c.Role, strings.Join(c.Environments, ", "))
				default:
					result(f, "Added %s (%s, %s):", c.Name, c.Role, where(f, c.Environments))
				}
				printKeys(f, "+", c.AddedKeys)
				printKeys(f, "-", c.RemovedKeys)
			})
		},
	}
	cmd.Flags().StringVar(&o.Name, "name", "", "Whose key it is (default: the GitHub user, or who the key's comment names)")
	cmd.Flags().StringVar(&o.Role, "role", "", "What they can do: admin, deploy or secrets")
	_ = cmd.RegisterFlagCompletionFunc("role", cobra.FixedCompletions(ops.Roles, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func accessRemove(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <who> [env]...",
		Short: "Remove someone, or one of their keys",
		Long: `Removes someone's access to the environments you name (every one, unless
you name some) and re-encrypts the secrets they could read. <who> is their
name (as in trellis access list), or one key: an SSH or age public key.

It stops them reading secrets from now on, not ones they've seen: change
those. Their keys work on servers until the next trellis apply.`,
		Example: examples("trellis access remove alice", "trellis access remove bob production"),
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return &app.Error{Message: "access remove needs someone to remove", Hint: "usage: trellis access remove <who> [env]..., with a name from trellis access list"}
			}
			return nil
		},
		ValidArgsFunction: completeAfterFirst(f, func() []string {
			people, err := ops.People(f)
			if err != nil {
				return nil
			}
			var names []string
			for _, who := range people {
				names = append(names, who.Name)
			}
			return names
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := ops.PlanAccessRemove(f, args[0], args[1:])
			if err != nil {
				return err
			}
			return changeAccess(f, c, func() {
				switch {
				case len(c.Environments) == 0:
					result(f, "Removed %s: their keys still have access as someone else.", c.Name)
				default:
					result(f, "Removed %s (%s).", c.Name, where(f, c.Environments))
				}
				printKeys(f, "-", c.RemovedKeys)
				if len(c.Reencrypted) > 0 {
					result(f, "They may have seen the secrets of %s: change the ones that matter.", and(c.Reencrypted))
				}
			})
		},
	}
}

// changeAccess makes the change, asking first only when you'd lose access
// to secrets yourself, then prints it and what's next.
func changeAccess(f *app.Factory, c *ops.AccessChange, print func()) error {
	for _, w := range c.Warnings {
		f.Warn("%s", w)
	}
	if c.Empty() {
		if f.JSON {
			return printJSON(f, c)
		}
		result(f, "Nothing to change: %s has that access already (%s).", c.Name, c.Role)
		return nil
	}
	if len(c.LosesSecrets) > 0 {
		if err := f.IO.Confirm(fmt.Sprintf("You won't be able to decrypt %s's secrets after this. Go ahead?", and(c.LosesSecrets)), f.Yes); err != nil {
			return err
		}
	}
	if err := c.Make(); err != nil {
		return err
	}
	if f.JSON {
		return printJSON(f, c)
	}
	print()
	if len(c.Reencrypted) > 0 {
		result(f, "Re-encrypted the secrets of %s.", and(c.Reencrypted))
	}
	result(f, "")
	result(f, "  %s", f.IO.UI.OutTheme.Dim("Commit "+and(c.Files)+"."))
	if len(c.Apply) > 0 {
		next(f, "Then", "trellis apply "+strings.Join(c.Apply, " "))
	}
	return nil
}

func printKeys(f *app.Factory, sign string, keys []ops.PublicKey) {
	for _, k := range keys {
		result(f, "  %s %s", sign, keyLine(k))
	}
}

// where names environments, or says it's all of them.
func where(f *app.Factory, envs []string) string {
	if p, err := f.Project(); err == nil && len(envs) == len(p.Config.EnvironmentNames()) {
		return "everywhere"
	}
	return strings.Join(envs, ", ")
}

// and lists things: a, b and c.
func and(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// completeAfterFirst completes environments after a first argument, which
// first lists (nil: files).
func completeAfterFirst(f *app.Factory, first func() []string) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
		switch {
		case len(args) > 0:
			return completeEnvs(f)(cmd, args[1:], toComplete)
		case first == nil:
			return nil, cobra.ShellCompDirectiveDefault
		}
		return slices.Clone(first()), cobra.ShellCompDirectiveNoFileComp
	}
}
