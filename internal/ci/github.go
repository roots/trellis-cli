// Package ci writes the workflows that deploy sites from CI (trellis ci
// github). A workflow is written once and is the project's own after that.
package ci

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/stack"
)

// Actions the workflows use, by major version.
const (
	Checkout     = "actions/checkout@v7"
	SetupTrellis = "roots/setup-trellis-cli@v2"
)

// GitHubWorkflow is a GitHub Actions workflow that deploys a site.
type GitHubWorkflow struct {
	Env  string // the Trellis environment
	Site string // the site, named when the environment has several ("" otherwise)
	// Branch is the site's: Push deploys every push to it. Without Push,
	// the workflow only runs when someone runs it.
	Branch string
	Push   bool
	// Environment is the GitHub environment that holds the secret ("": a
	// repository secret), and URL the site's, shown with its deploys.
	Environment, URL string
	Secret           string // holds the deploy key
	Dir              string // where trellis runs, relative to the repository ("": its root)
	Setup            stack.CISetup
}

var name = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Check reports names that can't go in a workflow as they are.
func (w GitHubWorkflow) Check() error {
	for _, n := range []string{w.Env, w.Site} {
		if n != "" && !name.MatchString(n) {
			return fmt.Errorf("%q can't name a workflow: use letters, digits, dots, dashes and underscores", n)
		}
	}
	return nil
}

// FileName is the workflow's file in .github/workflows.
func (w GitHubWorkflow) FileName() string {
	if w.Site != "" {
		return "deploy-" + w.Env + "-" + w.Site + ".yml"
	}
	return "deploy-" + w.Env + ".yml"
}

// Name is the workflow's name in the Actions tab.
func (w GitHubWorkflow) Name() string {
	if w.Site != "" {
		return "Deploy " + w.Site + " to " + w.Env
	}
	return "Deploy " + w.Env
}

// YAML is the workflow.
func (w GitHubWorkflow) YAML() []byte {
	var b strings.Builder
	line := func(indent int, format string, args ...any) {
		b.WriteString(strings.Repeat("  ", indent))
		fmt.Fprintf(&b, format, args...)
		b.WriteByte('\n')
	}
	what, args := w.Env, w.Env
	if w.Site != "" {
		what, args = w.Site+" to "+w.Env, w.Env+" "+w.Site
	}
	line(0, "# Deploys %s with Trellis. Run it from the Actions tab, or with:", what)
	line(0, "#   gh workflow run %s", w.FileName())
	if w.Push {
		line(0, "# It also runs on every push to %s.", w.Branch)
	}
	line(0, "# Written by `trellis ci github %s`; it's yours to change.", args)
	line(0, "name: %s", quote(w.Name()))
	b.WriteByte('\n')
	line(0, "on:")
	line(1, "workflow_dispatch:")
	if w.Push {
		line(1, "push:")
		line(2, "branches: [%s]", quote(w.Branch))
	}
	b.WriteByte('\n')
	line(0, "permissions:")
	line(1, "contents: read")
	b.WriteByte('\n')
	line(0, "# One deploy to %s at a time: a new one waits for the one running.", w.Env)
	line(0, "concurrency:")
	line(1, "group: %s", quote("deploy-"+w.Env))
	line(1, "cancel-in-progress: false")
	b.WriteByte('\n')
	line(0, "jobs:")
	line(1, "deploy:")
	line(2, "runs-on: ubuntu-latest")
	if w.Environment != "" {
		line(2, "environment:")
		line(3, "name: %s", quote(w.Environment))
		if w.URL != "" {
			line(3, "url: %s", quote(w.URL))
		}
	}
	line(2, "steps:")
	line(3, "- uses: %s", Checkout)
	line(4, "with:")
	line(5, "persist-credentials: false")
	for _, s := range w.Setup.Steps {
		if s.Name != "" {
			line(3, "- name: %s", quote(s.Name))
			line(4, "uses: %s", s.Uses)
		} else {
			line(3, "- uses: %s", s.Uses)
		}
		if len(s.With) > 0 {
			line(4, "with:")
			for _, kv := range s.With {
				line(5, "%s: %s", kv[0], quote(kv[1]))
			}
		}
	}
	line(3, "- uses: %s", SetupTrellis)
	line(3, "- name: Deploy")
	if w.Dir != "" {
		line(4, "working-directory: %s", quote(w.Dir))
	}
	line(4, "run: trellis deploy %s", args)
	line(4, "env:")
	line(5, "TRELLIS_SSH_KEY: ${{ secrets.%s }}", w.Secret)
	for _, e := range w.Setup.Env {
		if e.Comment != "" {
			line(5, "# %s", e.Comment)
		}
		line(5, "%s: ${{ secrets.%s }}", e.Name, e.Name)
	}
	return []byte(b.String())
}

var plain = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 ./_-]*[A-Za-z0-9]$`)

// quote is s as a YAML string: plain when it can only be read as that
// string, double-quoted otherwise (numbers such as PHP's 8.10, words YAML
// reads as booleans, anything with YAML's punctuation).
func quote(s string) string {
	switch strings.ToLower(s) {
	case "y", "yes", "n", "no", "true", "false", "on", "off", "null":
		return strconv.Quote(s)
	}
	if plain.MatchString(s) {
		return s
	}
	return strconv.Quote(s)
}
