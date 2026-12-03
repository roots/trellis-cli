package cli

import (
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/compile"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

func newOpen(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:     "open [env] [site] [name]",
		Short:   "Open a site, its admin or a shortcut in your browser",
		GroupID: "develop",
		Long: `Opens a site in your browser: in development unless you name an
environment. name is one of:

  site     the site (the default)
  admin    its admin (WordPress: /wp/wp-admin/)
  mail     development's mail catcher

or a shortcut of your own from trellis.yml:

  open:
    analytics: https://analytics.google.com/analytics/web/#/p123
    shop: /shop/          # a path: on the site, in the environment you name

The first argument is an environment only if trellis.yml has one by that
name, and the next a site only if the environment has it. With --json, the
URL is printed and nothing is opened.`,
		Example: examples("trellis open", "trellis open admin", "trellis open production admin", "trellis open analytics"),
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
			p, err := f.Project()
			if err != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return append(slices.Clone(config.OpenBuiltins), slices.Sorted(maps.Keys(p.Config.File.Open))...), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			url, err := openURL(f, args)
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, map[string]string{"url": url})
			}
			result(f, "%s", url)
			opener := "xdg-open"
			if f.GOOS == "darwin" {
				opener = "open"
			}
			if err := f.Exec.Run(cmd.Context(), []string{opener, url}, nil, f.IO.ErrOut, f.IO.ErrOut); err != nil {
				return app.Errorf("%s %s: %v", opener, url, err)
			}
			return nil
		},
	}
}

// openURL resolves [env] [site] [name] to a URL.
func openURL(f *app.Factory, args []string) (string, error) {
	p, err := f.Project()
	if err != nil {
		return "", err
	}
	env, i := config.DevelopmentEnv, 0
	if i < len(args) && slices.Contains(p.Config.EnvironmentNames(), args[i]) {
		env, i = args[i], i+1
	}
	e, err := environment(f, env)
	if err != nil {
		return "", err
	}
	siteName := ""
	if i < len(args) && slices.Contains(siteNames(e), args[i]) {
		siteName, i = args[i], i+1
	}
	name := "site"
	if i < len(args) {
		name, i = args[i], i+1
	}
	if i < len(args) {
		return "", &app.Error{Message: "too many arguments: " + strings.Join(args[i:], " "), Hint: "usage: trellis open [env] [site] [name]"}
	}

	custom, isCustom := p.Config.File.Open[name]
	if isCustom && !strings.HasPrefix(custom, "/") {
		return custom, nil // a URL of its own: no site needed
	}
	if !isCustom && !slices.Contains(config.OpenBuiltins, name) {
		names := append(slices.Clone(config.OpenBuiltins), slices.Sorted(maps.Keys(p.Config.File.Open))...)
		return "", app.Errorf("there's no %q to open", name).
			WithHint("open one of: %s (add your own under open: in trellis.yml)", strings.Join(names, ", "))
	}
	s, err := site(e, siteName, anySite, "open")
	if err != nil {
		return "", err
	}
	base := stack.Scheme(s) + "://" + s.Domain
	switch {
	case isCustom:
		return base + custom, nil
	case name == "admin":
		a, ok := stacks.Get(s.Type).(stack.Admin)
		if !ok {
			return "", app.Errorf("%s is a %s site, which has no admin", s.Name, s.Type)
		}
		return base + a.AdminPath(s), nil
	case name == "mail":
		domain := compile.MailpitDomain(e)
		if domain == "" {
			return "", app.Errorf("%s sends real mail: mail is development's mail catcher", e.Name).
				WithHint("trellis open mail (in development)")
		}
		return "https://" + domain + "/", nil
	}
	return base + "/", nil
}
