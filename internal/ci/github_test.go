package ci

import (
	"os"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/roots/trellis-cli/v2/internal/stack"
)

func setup() stack.CISetup {
	return stack.CISetup{
		Steps: []stack.CIStep{{Name: "Set up PHP 8.4", Uses: "shivammathur/setup-php@v2", With: [][2]string{{"php-version", "8.4"}, {"tools", "composer"}}}},
		Env:   []stack.CIEnv{{Name: "COMPOSER_AUTH", Comment: "Credentials for private Composer packages."}},
	}
}

// TestGitHubWorkflow pins a workflow people commit. Run `go test
// ./internal/ci -update` after changing it, and review the diff.
func TestGitHubWorkflow(t *testing.T) {
	for _, c := range []struct {
		name string
		w    GitHubWorkflow
	}{
		{"manual", GitHubWorkflow{Env: "production", Branch: "main", Environment: "production", URL: "https://example.com", Secret: "TRELLIS_SSH_KEY", Setup: setup()}},
		{"push-repo-secret", GitHubWorkflow{Env: "staging", Site: "shop.example.com", Branch: "feature/a: b", Push: true, Secret: "TRELLIS_SSH_KEY_STAGING", Dir: "ops/trellis", Setup: setup()}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := c.w.YAML()
			var wf struct {
				Name string
				On   map[string]struct {
					Branches []string
				}
				Jobs map[string]struct {
					Environment struct{ Name, URL string }
					Steps       []struct {
						Uses, Run        string
						WorkingDirectory string `yaml:"working-directory"`
						Env              map[string]string
					}
				}
			}
			if err := yaml.Unmarshal(got, &wf); err != nil {
				t.Fatalf("%v\n%s", err, got)
			}
			steps := wf.Jobs["deploy"].Steps
			deploy := steps[len(steps)-1]
			if wf.Name != c.w.Name() || deploy.Run != "trellis deploy "+c.w.Env+map[bool]string{true: " " + c.w.Site}[c.w.Site != ""] ||
				deploy.Env["TRELLIS_SSH_KEY"] != "${{ secrets."+c.w.Secret+" }}" || deploy.WorkingDirectory != c.w.Dir {
				t.Errorf("parsed %+v\n%s", wf, got)
			}
			if _, push := wf.On["push"]; push != c.w.Push || (push && wf.On["push"].Branches[0] != c.w.Branch) {
				t.Errorf("push trigger: %+v", wf.On)
			}
			if wf.Jobs["deploy"].Environment.Name != c.w.Environment {
				t.Errorf("environment %+v", wf.Jobs["deploy"].Environment)
			}

			path := filepath.Join("testdata", c.name+".yml")
			if *update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update)", err)
			}
			if string(got) != string(want) {
				t.Errorf("differs from %s (run with -update and review):\n%s", path, got)
			}
		})
	}
}

func TestCheck(t *testing.T) {
	if err := (GitHubWorkflow{Env: "production", Site: "example.com"}).Check(); err != nil {
		t.Error(err)
	}
	if err := (GitHubWorkflow{Env: "production", Site: "${{ github.token }}"}).Check(); err == nil {
		t.Error("an expression as a site name")
	}
}
