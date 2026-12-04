package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/ops"
	"github.com/roots/trellis-cli/v2/internal/scaffold"
	"github.com/roots/trellis-cli/v2/internal/secrets"
)

// projectFlags answer new's and init's questions.
type projectFlags struct{ domain, key, php string }

func (p *projectFlags) add(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.StringVar(&p.domain, "domain", "", "The site's production `domain`")
	fl.StringVar(&p.key, "key", "", "Your SSH `key`: a .pub file, a public key or github:<user>")
	fl.StringVar(&p.php, "php", "", "The PHP `version` servers run (default "+config.DefaultPHP+")")
}

const trellisFiles = `  trellis.yml     the site in development, staging and production
  keys/<you>.pub  your SSH key, so you're the servers' admin
  secrets/        database passwords and salts, encrypted (development's
                  aren't: they only reach your VM)
  trellis.lock    the Composer and wp-cli versions servers get

and AGENTS.md, which tells coding agents how Trellis works (unless the
site has one: then see trellis docs agents).`

func newNew(f *app.Factory) *cobra.Command {
	var flags projectFlags
	cmd := &cobra.Command{
		Use:         "new <name>",
		Annotations: map[string]string{reports: "true"},
		Short:       "Create a Bedrock site with Trellis in its trellis/ directory",
		GroupID:     "develop",
		Long: `Creates the directory <name> from Bedrock's latest release, as a git
repository, with Trellis in its trellis/ directory:

` + trellisFiles + `

It asks for the site's domain (default: <name>), your SSH key and the PHP
version; --yes takes the defaults. Staging and production get a host: in
trellis.yml once they have servers.`,
		Example: examples(
			"trellis new example.com && cd example.com && trellis up",
			"trellis new example.com --key github:alice --yes",
		),
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return &app.Error{Message: "new needs the new site's directory", Hint: "usage: trellis new <name>, e.g. trellis new example.com"}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := ops.NewTarget(f, args[0])
			if err != nil {
				return err
			}
			o, err := askProject(cmd.Context(), f, filepath.Base(dir), flags)
			if err != nil {
				return err
			}
			res, err := ops.New(cmd.Context(), f, dir, o)
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, res)
			}
			outcome(f, "Created %s from Bedrock %s, with Trellis in %s.", args[0], res.Bedrock, filepath.Join(args[0], config.Dir)+"/")
			printProject(f, res)
			cmdNext := "cd " + args[0] + " && trellis up"
			if args[0] == "." {
				cmdNext = "trellis up"
			}
			result(f, "")
			next(f, "Next", cmdNext)
			return nil
		},
	}
	flags.add(cmd)
	return cmd
}

func newInit(f *app.Factory) *cobra.Command {
	var flags projectFlags
	cmd := &cobra.Command{
		Use:         "init",
		Annotations: map[string]string{reports: "true"},
		Short:       "Add Trellis to the Bedrock site in this directory",
		GroupID:     "develop",
		Long: `Adds Trellis to the Bedrock site in this directory (or -C <dir>), in its
trellis/ directory:

` + trellisFiles + `

It asks for the site's domain (default: the directory's name, when it's a
domain), your SSH key and the PHP version; --yes takes the defaults.
Deploys build the site's current branch.`,
		Example: examples("trellis init", "trellis init --domain example.com --key ~/.ssh/id_ed25519.pub --yes"),
		Args:    needEnv(0, 0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := ops.InitTarget(f)
			if err != nil {
				return err
			}
			o, err := askProject(cmd.Context(), f, filepath.Base(dir), flags)
			if err != nil {
				return err
			}
			res, err := ops.Init(cmd.Context(), f, dir, o)
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, res)
			}
			outcome(f, "Added Trellis to %s, in its %s directory.", filepath.Base(dir), config.Dir+"/")
			printProject(f, res)
			if res.Git == ops.GitNone {
				f.Warn("%s isn't in a git repository: deploys build the site from one", dir)
			}
			result(f, "")
			next(f, "Next", "trellis up")
			return nil
		},
	}
	flags.add(cmd)
	return cmd
}

// askProject asks for what flags didn't say: the domain (suggested from
// the directory's name), your SSH key and the PHP version.
func askProject(ctx context.Context, f *app.Factory, name string, flags projectFlags) (ops.ProjectOptions, error) {
	var o ops.ProjectOptions
	check := func(a string) error { _, err := scaffold.DomainsFor(a); return err }
	domain := flags.domain
	if domain == "" {
		var suggested string
		if d, err := scaffold.DomainsFor(name); err == nil {
			suggested = d.Production
		}
		var err error
		if domain, err = f.IO.Ask(app.Question{Prompt: "The site's domain", Default: suggested, Flag: "--domain", Check: check}, f.Yes); err != nil {
			return o, err
		}
	}
	d, err := scaffold.DomainsFor(domain)
	if err != nil {
		return o, app.Errorf("--domain: %v", err)
	}
	o.Domains = d

	if o.Key, err = askKey(ctx, f, flags.key); err != nil {
		return o, err
	}

	o.PHP = flags.php
	if o.PHP == "" {
		o.PHP, err = f.IO.Ask(app.Question{Prompt: "PHP version", Default: config.DefaultPHP, Flag: "--php", Check: func(a string) error {
			if !config.IsPHPVersion(a) {
				return fmt.Errorf("%q isn't a PHP version (like %s)", a, config.DefaultPHP)
			}
			return nil
		}}, f.Yes)
		if err != nil {
			return o, err
		}
	}
	if !config.IsPHPVersion(o.PHP) {
		return o, app.Errorf("--php %s: not a PHP version (like %s)", o.PHP, config.DefaultPHP)
	}
	return o, nil
}

// askKey picks your SSH key: --key, or one of the keys this machine has.
func askKey(ctx context.Context, f *app.Factory, flag string) (string, error) {
	if flag != "" {
		return ops.ResolveKey("--key ", flag)
	}
	keys := ops.FindKeys(ctx, f)
	if len(keys) == 0 {
		return "", app.Errorf("no SSH key found in ~/.ssh or your SSH agent").
			WithHint("create one with `ssh-keygen -t ed25519`, or pass --key github:<user> or --key <file.pub>")
	}
	home, _ := os.UserHomeDir()
	options := make([]string, len(keys))
	for i, k := range keys {
		options[i] = describeKey(k, home)
	}
	i, err := f.IO.Choose("Your SSH key, to log in to servers and decrypt secrets:", options, f.Yes)
	if err != nil {
		return "", err
	}
	if len(keys) == 1 || f.Yes || !f.IO.CanPrompt() {
		progress(f, "Your SSH key: %s", options[i])
	}
	return keys[i].Line, nil
}

func describeKey(k ops.KeyChoice, home string) string {
	s := k.Type + " " + k.Fingerprint
	if k.Comment != "" {
		s += " " + k.Comment
	}
	var where []string
	if k.File != "" {
		where = append(where, strings.Replace(k.File, home+string(filepath.Separator), "~/", 1))
	}
	if k.Agent {
		where = append(where, "SSH agent")
	}
	s += " (" + strings.Join(where, ", ") + ")"
	if !k.Decrypts {
		s += ", decrypts with a personal age key"
	}
	return s
}

// printProject lists the site's environments and how secrets are
// decrypted.
func printProject(f *app.Factory, res *ops.NewResult) {
	for _, env := range scaffold.Environments {
		note := ""
		if env != config.DevelopmentEnv {
			note = "  " + f.IO.UI.OutTheme.Dim("no server yet: set host: in trellis.yml")
		}
		result(f, "  %-12s %s%s", env, res.Domains[env], note)
	}
	if res.AgeKey != "" {
		made := ""
		if res.AgeKeyCreated {
			made = ", created now: back it up"
		}
		result(f, "Secrets are encrypted to your personal age key too (%s%s): age can't decrypt with a key only in an SSH agent.", secrets.PersonalKeyFile(app.ConfigDir()), made)
	}
	if res.Agents == "kept" {
		result(f, "The site's AGENTS.md is unchanged: `trellis docs agents` is what coding agents should know about Trellis, to add to it.")
	}
}
