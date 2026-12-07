package deps_test

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

const modulePrefix = "github.com/roots/trellis-cli/v2/"

type goPkg struct {
	ImportPath  string   `json:"ImportPath"`
	Imports     []string `json:"Imports"`
	TestImports []string `json:"TestImports"`
	Standard    bool     `json:"Standard"`
}

// TestLayerBoundaries enforces the downward-only open core layer boundaries
// defined in docs/OPEN-CORE.md and docs/spec/:
//
//   - internal/core/...       -> stdlib, internal/core/...
//   - internal/providers/...  -> stdlib, internal/core/..., internal/providers/...
//   - internal/overlay/...    -> stdlib, internal/core/..., internal/overlay/...
//   - internal/apps/...       -> stdlib, internal/core/..., internal/overlay/..., internal/apps/...
func TestLayerBoundaries(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	cmd := exec.Command("go", "list", "-json", "./...")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}

	var pkgs []goPkg
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for dec.More() {
		var p goPkg
		if err := dec.Decode(&p); err != nil {
			t.Fatalf("decode go list: %v", err)
		}
		pkgs = append(pkgs, p)
	}

	rules := []struct {
		prefix  string
		allowed []string
	}{
		{"internal/core", []string{"internal/core"}},
		{"internal/providers", []string{"internal/core", "internal/providers"}},
		{"internal/overlay", []string{"internal/core", "internal/overlay"}},
		{"internal/apps", []string{"internal/core", "internal/overlay", "internal/apps"}},
	}

	for _, p := range pkgs {
		rel, ok := strings.CutPrefix(p.ImportPath, modulePrefix)
		if !ok {
			continue
		}
		for _, rule := range rules {
			if !matchesLayer(rel, rule.prefix) {
				continue
			}
			for _, imp := range p.Imports {
				if isStdlib(imp) {
					continue
				}
				impRel, inMod := strings.CutPrefix(imp, modulePrefix)
				if !inMod {
					t.Errorf("%s must stay stdlib-only (disallowed third-party import %s)", rel, imp)
					continue
				}
				if !matchesAny(impRel, rule.allowed) {
					t.Errorf("%s cannot import %s (layer %s may only import %v)", rel, impRel, rule.prefix, rule.allowed)
				}
			}
		}
	}
}

func matchesLayer(rel, prefix string) bool {
	return rel == prefix || strings.HasPrefix(rel, prefix+"/")
}

func matchesAny(rel string, prefixes []string) bool {
	for _, p := range prefixes {
		if matchesLayer(rel, p) {
			return true
		}
	}
	return false
}

// isStdlib reports whether import path belongs to the Go standard library
// (no dot in the first path segment).
func isStdlib(imp string) bool {
	first, _, _ := strings.Cut(imp, "/")
	return !strings.Contains(first, ".")
}
