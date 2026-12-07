package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The agent runs on every server, so it links only core/v1, registered
// providers/modes, and the Go standard library (zero third-party deps, no
// config parsing, templates, or secrets).
func TestAgentDependencies(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	allowed := map[string]bool{
		"github.com/roots/trellis-cli/v2/cmd/trellis-agent":          true,
		"github.com/roots/trellis-cli/v2/internal/core/agent":        true,
		"github.com/roots/trellis-cli/v2/internal/core/engine":       true,
		"github.com/roots/trellis-cli/v2/internal/core/host":         true,
		"github.com/roots/trellis-cli/v2/internal/core/manifest":     true,
		"github.com/roots/trellis-cli/v2/internal/core/state":        true,
		"github.com/roots/trellis-cli/v2/internal/overlay":           true,
		"github.com/roots/trellis-cli/v2/internal/overlay/builder":   true,
		"github.com/roots/trellis-cli/v2/internal/overlay/modules":   true,
		"github.com/roots/trellis-cli/v2/internal/apps/release":      true,
		"github.com/roots/trellis-cli/v2/internal/providers/acme":    true,
		"github.com/roots/trellis-cli/v2/internal/providers/mariadb": true,
		"github.com/roots/trellis-cli/v2/internal/content":           true,
		"github.com/roots/trellis-cli/v2/internal/rewrite":           true,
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
