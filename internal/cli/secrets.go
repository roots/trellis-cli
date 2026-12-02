package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/project"
	"github.com/roots/trellis-cli/v2/internal/secrets"
)

const secretsLong = `Each environment's secrets are in trellis/secrets/<env>.yml.age, encrypted
with age to the environment's access.admins (their ed25519 or RSA SSH keys)
and access.recipients (age keys, e.g. for CI). Development's are plaintext,
in trellis/secrets/development.yml.

Decrypting uses, in order: $TRELLIS_AGE_KEY, $TRELLIS_AGE_KEY_FILE,
~/.config/trellis/age-key.txt, ~/.ssh/id_ed25519, ~/.ssh/id_rsa.

For readable diffs of encrypted secrets in git:
  echo 'secrets/*.age diff=trellis-secrets' >> .gitattributes
  git config diff.trellis-secrets.textconv "trellis secrets show"`

func newSecrets(f *app.Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "secrets <cmd> [env]",
		Short:   "init, edit, set, get or keygen an environment's encrypted secrets",
		GroupID: "project",
		Long:    secretsLong,
	}
	cmd.AddCommand(secretsInit(f), secretsEdit(f), secretsSet(f), secretsGet(f), secretsShow(f), secretsRekey(f), secretsKeygen(f))
	return cmd
}

func secretsCmd(f *app.Factory, use, short, long string, args int, run func(p *project.Project, args []string) error) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: short, Long: long,
		Args:              needEnv(1, args),
		ValidArgsFunction: completeEnvs(f),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := f.Project()
			if err != nil {
				return err
			}
			return run(p, args)
		},
	}
}

func warnAll(f *app.Factory, warnings []string) {
	for _, w := range warnings {
		f.Warn("%s", w)
	}
}

func secretsInit(f *app.Factory) *cobra.Command {
	return secretsCmd(f, "init <env>", "Generate the secrets sites need (database passwords, WordPress salts)",
		"Adds the generated secrets that are missing for every site. Existing values are never replaced.", 1,
		func(p *project.Project, args []string) error {
			env := args[0]
			e, err := p.Config.Resolve(env)
			if err != nil {
				return err
			}
			doc, file, err := p.LoadSecrets(env, f.Keys())
			if err != nil {
				return err
			}
			added, err := doc.Ensure(project.GeneratedSecrets(e))
			if err != nil {
				return err
			}
			if len(added) == 0 && file.Exists {
				result(f, "All generated secrets already exist in %s.", file.Path)
				return nil
			}
			b, err := doc.Marshal()
			if err != nil {
				return err
			}
			path, warnings, err := p.SaveSecrets(env, b)
			warnAll(f, warnings)
			if err != nil {
				return err
			}
			result(f, "Generated %d secrets in %s.", len(added), path)
			return nil
		})
}

func secretsEdit(f *app.Factory) *cobra.Command {
	return secretsCmd(f, "edit <env>", "Edit secrets in $EDITOR",
		"Decrypts to a private temporary file, opens $VISUAL or $EDITOR, then checks and re-encrypts it.", 1,
		func(p *project.Project, args []string) error {
			env := args[0]
			plain, file, err := p.ReadSecrets(env, f.Keys())
			if err != nil {
				return err
			}
			dir, err := os.MkdirTemp("", "trellis-secrets-")
			if err != nil {
				return err
			}
			defer func() { _ = os.RemoveAll(dir) }()
			tmp := filepath.Join(dir, env+".yml")
			if err := os.WriteFile(tmp, plain, 0o600); err != nil {
				return err
			}
			for {
				if err := runEditor(f, tmp); err != nil {
					return err
				}
				edited, err := os.ReadFile(tmp)
				if err != nil {
					return err
				}
				if bytes.Equal(edited, plain) && file.Exists {
					result(f, "No changes.")
					return nil
				}
				if _, err := secrets.ParseDoc(edited); err != nil {
					progress(f, "That isn't valid YAML: %v", err)
					if err := f.IO.Confirm("Edit again?", false); err != nil {
						return errors.New("secrets not saved")
					}
					continue
				}
				path, warnings, err := p.SaveSecrets(env, edited)
				warnAll(f, warnings)
				if err != nil {
					return err
				}
				result(f, "Saved %s.", path)
				return nil
			}
		})
}

func runEditor(f *app.Factory, path string) error {
	editor := f.Getenv("VISUAL")
	if editor == "" {
		editor = f.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	// Through sh so EDITOR="code --wait" works.
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("editor %q: %w", editor, err)
	}
	return nil
}

func secretsSet(f *app.Factory) *cobra.Command {
	return secretsCmd(f, "set <env> <path> [value]", "Set one secret",
		`Sets the secret at path (slash-separated, as in secret: references).
Without a value it's read from stdin, or asked for, which keeps it out of
your shell history:

  trellis secrets set production mail/password
  op read op://Vault/Postmark/password | trellis secrets set production mail/password`, 3,
		func(p *project.Project, args []string) error {
			if len(args) < 2 {
				return &app.Error{Message: "secrets set needs a path", Hint: "usage: trellis secrets set <env> <path> [value]"}
			}
			env, path := args[0], secrets.RefPath(args[1])
			var value string
			switch {
			case len(args) == 3:
				value = args[2]
			case f.IO.CanPrompt():
				v, err := f.IO.ReadSecret("Value for " + args[1] + ":")
				if err != nil {
					return err
				}
				value = v
			default:
				b, err := io.ReadAll(f.IO.In)
				if err != nil {
					return err
				}
				value = strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
			}
			doc, _, err := p.LoadSecrets(env, f.Keys())
			if err != nil {
				return err
			}
			changed, err := doc.Set(path, value, true)
			if err != nil {
				return err
			}
			if !changed {
				result(f, "Unchanged.")
				return nil
			}
			b, err := doc.Marshal()
			if err != nil {
				return err
			}
			file, warnings, err := p.SaveSecrets(env, b)
			warnAll(f, warnings)
			if err != nil {
				return err
			}
			result(f, "Set %s in %s.", args[1], file)
			return nil
		})
}

func secretsGet(f *app.Factory) *cobra.Command {
	return secretsCmd(f, "get <env> <path>", "Print one secret", "Prints the secret at path (slash-separated, as in secret: references).", 2,
		func(p *project.Project, args []string) error {
			if len(args) < 2 {
				return &app.Error{Message: "secrets get needs a path", Hint: "usage: trellis secrets get <env> <path>"}
			}
			doc, _, err := p.LoadSecrets(args[0], f.Keys())
			if err != nil {
				return err
			}
			v, ok := doc.Get(secrets.RefPath(args[1])...)
			if !ok {
				return app.Errorf("%s has no secret %s", args[0], args[1])
			}
			result(f, "%s", v)
			return nil
		})
}

func secretsShow(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "show <env|file>",
		Short: "Print decrypted secrets",
		Long:  "Prints an environment's (or a file's) decrypted secrets. It also works as a git textconv driver.",
		Args:  needEnv(1, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			arg := args[0]
			var plain []byte
			if fi, err := os.Stat(arg); err == nil && !fi.IsDir() {
				data, err := os.ReadFile(arg)
				if err != nil {
					return err
				}
				plain = data
				if secrets.IsEncrypted(data) {
					if plain, err = secrets.Decrypt(data, f.Keys()); err != nil {
						return fmt.Errorf("%s: %w", arg, err)
					}
				}
			} else {
				p, err := f.Project()
				if err != nil {
					return err
				}
				if plain, _, err = p.ReadSecrets(arg, f.Keys()); err != nil {
					return err
				}
			}
			_, err := f.IO.Out.Write(plain)
			return err
		},
	}
}

func secretsRekey(f *app.Factory) *cobra.Command {
	return secretsCmd(f, "rekey <env>", "Re-encrypt secrets to the current admins and recipients",
		`Re-encrypts the environment's secrets to its current access.admins and
access.recipients: run it after changing either (and after `+"`trellis lock`"+`
when GitHub keys changed). It also encrypts a plaintext secrets file.

Removing someone only stops them decrypting future versions: rotate any
secret they could read.`, 1,
		func(p *project.Project, args []string) error {
			env := args[0]
			plain, file, err := p.ReadSecrets(env, f.Keys())
			if err != nil {
				return err
			}
			if !file.Exists {
				return app.Errorf("%s has no secrets file", env).WithHint("run `trellis secrets init %s`", env)
			}
			path, warnings, err := p.SaveSecrets(env, plain)
			warnAll(f, warnings)
			if err != nil {
				return err
			}
			e, err := p.Config.Resolve(env)
			if err != nil {
				return err
			}
			result(f, "Encrypted %s for: %s", path, strings.Join(append(e.Access.Admins, e.Access.Recipients...), ", "))
			return nil
		})
}

func secretsKeygen(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "keygen",
		Short: "Create a personal age key for secrets",
		Long: `Creates ~/.config/trellis/age-key.txt and prints its public key. You only
need one if your SSH key can't decrypt (it's ECDSA, a security key, or only
in an SSH agent like 1Password's): add the public key to access.recipients.
For CI, put the key file's contents in $TRELLIS_AGE_KEY.`,
		Args: needEnv(0, 0),
		RunE: func(*cobra.Command, []string) error {
			path := filepath.Join(app.ConfigDir(), "age-key.txt")
			if b, err := os.ReadFile(path); err == nil {
				pub, err := secrets.RecipientOf(b)
				if err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
				result(f, "%s already exists. Public key:\n\n  %s", path, pub)
				return nil
			}
			identity, pub, err := secrets.NewIdentity()
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(identity), 0o600); err != nil {
				return err
			}
			result(f, "Created %s. Public key:\n\n  %s\n\nAdd it to access.recipients in trellis.yml, then have an admin run\n`trellis secrets rekey <env>`.", path, pub)
			return nil
		},
	}
}
