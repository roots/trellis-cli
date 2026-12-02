package cli

import (
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/project"
)

// environment resolves a named environment from trellis.yml.
func environment(f *app.Factory, name string) (*config.Environment, error) {
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(p.Config.EnvironmentNames(), name) {
		return nil, app.Errorf("there's no environment %q in trellis.yml", name).
			WithHint("environments: %s", strings.Join(p.Config.EnvironmentNames(), ", "))
	}
	return p.Config.Resolve(name)
}

// siteFilter is which sites a command works on, and what it says about
// the others.
type siteFilter struct {
	fits func(config.Site) bool
	// what describes the sites that fit, e.g. "for WordPress sites".
	what string
}

// anySite fits every site.
var anySite = siteFilter{fits: func(config.Site) bool { return true }}

// site picks the site a command works on: name when given, otherwise the
// one site of e that fits. A site name is needed only when several fit.
func site(e *config.Environment, name string, filter siteFilter, cmd string) (config.Site, error) {
	var fitting []string
	for _, s := range e.Sites {
		if filter.fits(s) {
			fitting = append(fitting, s.Name)
		}
	}
	if name != "" {
		i := slices.IndexFunc(e.Sites, func(s config.Site) bool { return s.Name == name })
		if i < 0 {
			return config.Site{}, app.Errorf("%s has no site %q", e.Name, name).WithHint("sites: %s", strings.Join(siteNames(e), ", "))
		}
		if s := e.Sites[i]; !filter.fits(s) {
			return config.Site{}, app.Errorf("%s is a %s site; %s is %s", s.Name, s.Type, cmd, filter.what)
		}
		return e.Sites[i], nil
	}
	switch len(fitting) {
	case 1:
		i := slices.IndexFunc(e.Sites, func(s config.Site) bool { return s.Name == fitting[0] })
		return e.Sites[i], nil
	case 0:
		return config.Site{}, app.Errorf("%s has no sites %s works on", e.Name, cmd)
	}
	return config.Site{}, app.Errorf("%s has several sites; say which", e.Name).
		WithHint("trellis %s %s <site>, where site is one of: %s", cmd, e.Name, strings.Join(fitting, ", "))
}

func siteNames(e *config.Environment) []string {
	var names []string
	for _, s := range e.Sites {
		names = append(names, s.Name)
	}
	return names
}

// completeEnvs completes environment names for every argument.
func completeEnvs(f *app.Factory) cobra.CompletionFunc {
	return func(_ *cobra.Command, args []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
		p, err := f.Project()
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		var out []cobra.Completion
		for _, e := range p.Config.EnvironmentNames() {
			if !slices.Contains(args, e) {
				out = append(out, e)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

// completeEnvSite completes an environment, then one of its sites.
func completeEnvSite(f *app.Factory, filter siteFilter) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
		switch len(args) {
		case 0:
			return completeEnvs(f)(cmd, args, toComplete)
		case 1:
			p, err := f.Project()
			if err != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return siteCompletions(p, args[0], filter), cobra.ShellCompDirectiveNoFileComp
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
}

func siteCompletions(p *project.Project, env string, filter siteFilter) []cobra.Completion {
	e, err := p.Config.Resolve(env)
	if err != nil {
		return nil
	}
	var out []cobra.Completion
	for _, s := range e.Sites {
		if filter.fits(s) {
			out = append(out, s.Name)
		}
	}
	return out
}

// needEnv is an Args check for commands that need environments.
func needEnv(min, max int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) < min {
			return &app.Error{Message: cmd.Name() + " needs an environment", Hint: "usage: " + cmd.CommandPath() + " " + afterName(cmd.Use)}
		}
		if max >= 0 && len(args) > max {
			return &app.Error{Message: "too many arguments: " + strings.Join(args[max:], " "), Hint: "usage: " + cmd.CommandPath() + " " + afterName(cmd.Use)}
		}
		return nil
	}
}

func afterName(use string) string {
	_, args, _ := strings.Cut(use, " ")
	return args
}
