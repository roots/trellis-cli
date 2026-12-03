package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The agent runs on every server, so it links only the engine. This keeps
// it small and keeps config parsing, templates and secrets off servers.
func TestAgentDependencies(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	allowed := map[string]bool{
		"github.com/roots/trellis-cli/v2/cmd/trellis-agent": true,
		"github.com/roots/trellis-cli/v2/internal/agent":    true,
		"github.com/roots/trellis-cli/v2/internal/content":  true,
		"github.com/roots/trellis-cli/v2/internal/mariadb":  true,
		"github.com/roots/trellis-cli/v2/internal/rewrite":  true,
		"github.com/roots/trellis-cli/v2/internal/engine":   true,
		"github.com/roots/trellis-cli/v2/internal/host":     true,
		"github.com/roots/trellis-cli/v2/internal/manifest": true,
		"github.com/roots/trellis-cli/v2/internal/release":  true,
		"github.com/roots/trellis-cli/v2/internal/state":    true,
	}
	cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	cmd.Env = append(cmd.Environ(), "GOOS=linux", "CGO_ENABLED=0")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if !allowed[p] {
			t.Errorf("trellis-agent must not depend on %s", p)
		}
	}
}
