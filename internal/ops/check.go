// Package ops holds the use cases commands run. Each takes the Factory for
// its side effects and returns a typed result (JSON-tagged), which the CLI
// prints for people or as JSON. Nothing here prints results.
package ops

import (
	"fmt"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
)

// CheckResult is what check reports.
type CheckResult struct {
	OK           bool       `json:"ok"`
	Environments []EnvCheck `json:"environments"`
}

// EnvCheck is one environment's check.
type EnvCheck struct {
	Environment string   `json:"environment"`
	OK          bool     `json:"ok"`
	Errors      []string `json:"errors"`
	Warnings    []string `json:"warnings"`
	// Compiled is false with configOnly, or when the config is invalid.
	Compiled bool `json:"compiled"`
}

// Check checks environments (all of them when envs is empty) without
// touching servers: their config, and unless configOnly, that they compile
// with their secrets, keys and server files.
func Check(f *app.Factory, envs []string, configOnly bool) (*CheckResult, error) {
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	if len(envs) == 0 {
		envs = p.Config.EnvironmentNames()
	}
	res := &CheckResult{OK: true}
	for _, env := range envs {
		r := EnvCheck{Environment: env, Errors: []string{}, Warnings: []string{}}
		e, err := p.Config.Resolve(env)
		if err != nil {
			r.Errors = errorLines(err)
		} else if e.Host == "" && env != config.DevelopmentEnv {
			r.Warnings = append(r.Warnings, "no host yet: plan, apply and deploy need environments."+env+".host")
		}
		if err == nil && !configOnly {
			if c, err := p.Compile(env, f.Version, f.Keys()); err != nil {
				r.Errors = errorLines(err)
			} else {
				r.Compiled = true
				r.Warnings = append(r.Warnings, c.Manifest.Warnings...)
				if sites := c.GeneratedFor(); len(sites) > 0 {
					r.Warnings = append(r.Warnings, fmt.Sprintf("no secrets for %s yet: the next apply generates them (or trellis secrets init %s)", strings.Join(sites, " and "), env))
				}
				if c.PlaintextSecrets != "" {
					r.Warnings = append(r.Warnings, c.PlaintextSecrets+" is not encrypted")
				}
			}
		}
		r.OK = len(r.Errors) == 0
		res.OK = res.OK && r.OK
		res.Environments = append(res.Environments, r)
	}
	return res, nil
}

// errorLines turns joined errors into one message per line.
func errorLines(err error) []string {
	var out []string
	for _, l := range strings.Split(err.Error(), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "compile ") {
			out = append(out, l)
		}
	}
	return out
}
