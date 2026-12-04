package cli_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/roots/trellis-cli/v2/internal/github"
	"github.com/roots/trellis-cli/v2/internal/remote/remotetest"
)

// fakeGH stands in for the GitHub CLI: it records environments and
// secrets.
type fakeGH struct {
	repo    github.Repo
	envs    map[string]string // name: the branch it allows ("" any)
	secrets map[string]string // [env/]name: value
	envErr  error
}

func (g *fakeGH) Repo(_ context.Context, name string) (github.Repo, error) {
	if name != g.repo.Name {
		return github.Repo{}, &github.Error{Message: "gh repo view " + name + ": not found"}
	}
	return g.repo, nil
}

func (g *fakeGH) Environment(_ context.Context, repo, name, branch string) error {
	if g.envErr != nil {
		return g.envErr
	}
	if g.envs == nil {
		g.envs = map[string]string{}
	}
	g.envs[name] = branch
	return nil
}

func (g *fakeGH) SetSecret(_ context.Context, repo, env, name string, value []byte) error {
	if g.secrets == nil {
		g.secrets = map[string]string{}
	}
	if env != "" {
		name = env + "/" + name
	}
	g.secrets[name] = string(value)
	return nil
}

// ciEnv is a minimal project whose site is a git repository, as checked out
// in CI.
func ciEnv(t *testing.T) (*env, *fakeGH, string) {
	e := newEnv(t, "minimal")
	site := filepath.Dir(e.dir)
	for _, f := range []string{"composer.json", "composer.lock"} {
		if err := os.WriteFile(filepath.Join(site, f), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, site, "init", "-q", "-b", "main")
	git(t, site, "add", ".")
	git(t, site, "commit", "-qm", "init")
	gh := &fakeGH{repo: github.Repo{Name: "example/example.com"}}
	e.gh = gh
	return e, gh, site
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCIGitHub(t *testing.T) {
	e, gh, site := ciEnv(t)
	workflow := filepath.Join(site, ".github", "workflows", "deploy-production.yml")
	keyFile := filepath.Join(e.dir, "keys", "ci-production.pub")

	// Without a terminal and --yes, it asks nothing and changes nothing.
	e.run("ci", "github", "production").want(t, 3, "Set this up? (no terminal to ask in)", "pass --yes")
	if gh.secrets != nil || gh.envs != nil {
		t.Error("set up GitHub before asking")
	}
	if _, err := os.Stat(keyFile); err == nil {
		t.Error("wrote the key before asking")
	}

	// In a terminal it asks when to deploy, and says what it'll do.
	e.tty, e.stdin = true, "\ny\n"
	e.run("ci", "github", "production").want(t, 0,
		"When should GitHub deploy to production?", "1) When someone runs the workflow", "2) On every push to main",
		"Deploys of example.com to production from GitHub Actions, in example/example.com:",
		".github/workflows/deploy-production.yml: when someone runs it",
		"TRELLIS_SSH_KEY, in the GitHub environment production, which only main can deploy to",
		"trellis/keys/ci-production.pub: ssh-ed25519 SHA256:", "(deploy access to production)",
		"host keys  ssh-ed25519 SHA256:",
		"Set up deploys of example.com to production from GitHub Actions.",
		"1. trellis apply production, which lets the key in",
		"2. commit and push trellis/keys/ci-production.pub, trellis/trellis.yml, trellis/known_hosts and .github/workflows/deploy-production.yml",
		"3. deploy: gh workflow run deploy-production.yml",
	)
	e.tty = false

	if gh.envs["production"] != "main" {
		t.Errorf("environments %v", gh.envs)
	}
	priv, err := ssh.ParsePrivateKey([]byte(gh.secrets["production/TRELLIS_SSH_KEY"]))
	if err != nil {
		t.Fatalf("secret: %v", err)
	}
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(priv.PublicKey())))
	if got := read(t, keyFile); got != pub+" ci github example/example.com production\n" {
		t.Errorf("key file %q, want the secret's public key %q", got, pub)
	}
	if yml := read(t, filepath.Join(e.dir, "trellis.yml")); !strings.Contains(yml, "deploy: [file:keys/ci-production.pub]") {
		t.Errorf("trellis.yml:\n%s", yml)
	}
	if kh := read(t, filepath.Join(e.dir, "known_hosts")); !strings.Contains(kh, "\n203.0.113.10 "+strings.TrimSuffix(remotetest.HostKey, " root@server")+"\n") {
		t.Errorf("known_hosts:\n%s", kh)
	}
	wf := read(t, workflow)
	for _, want := range []string{"workflow_dispatch:", "name: production", `url: "https://example.com"`, "php-version: \"8.4\"", "run: trellis deploy production\n", "${{ secrets.TRELLIS_SSH_KEY }}"} {
		if !strings.Contains(wf, want) {
			t.Errorf("workflow lacks %q:\n%s", want, wf)
		}
	}
	if strings.Contains(wf, "push:") || strings.Contains(wf, "working-directory") {
		t.Errorf("workflow:\n%s", wf)
	}

	// The key works: apply puts it in web's authorized_keys.
	e.run("apply", "production", "--yes").want(t, 0)
	if !strings.Contains(string(e.host.Files["/home/web/.ssh/authorized_keys"].Data), pub) {
		t.Error("the key isn't web's after apply")
	}

	// Again: a new key replaces it, and the workflow is kept.
	e.run("ci", "github", "production", "--push", "--yes").want(t, 0,
		"there already, kept as it is", "replacing the key made before", "was there already: check it deploys with secrets.TRELLIS_SSH_KEY.")
	if read(t, workflow) != wf {
		t.Error("changed the workflow")
	}
	if strings.Contains(read(t, keyFile), pub) || strings.Count(read(t, keyFile), "ssh-ed25519") != 1 {
		t.Error("the old key is still there")
	}
}

func TestCIGitHubRepoSecret(t *testing.T) {
	e, gh, site := ciEnv(t)
	e.run("ci", "github", "production", "--push", "--repo-secret", "--yes", "--json").want(t, 0, `"secret": "TRELLIS_SSH_KEY_PRODUCTION"`, `"push": true`)
	if gh.envs != nil || gh.secrets["TRELLIS_SSH_KEY_PRODUCTION"] == "" {
		t.Errorf("environments %v, secrets %v", gh.envs, gh.secrets)
	}
	wf := read(t, filepath.Join(site, ".github", "workflows", "deploy-production.yml"))
	if !strings.Contains(wf, "branches: [main]") || strings.Contains(wf, "environment:") || !strings.Contains(wf, "secrets.TRELLIS_SSH_KEY_PRODUCTION") {
		t.Errorf("workflow:\n%s", wf)
	}
}

func TestCIGitHubErrors(t *testing.T) {
	e, gh, _ := ciEnv(t)
	e.run("ci", "github", "development").want(t, 1, "development serves the sites from your files")
	e.run("ci", "github", "production", "--repo", "nope").want(t, 1, "--repo nope: name it OWNER/REPO")
	e.run("ci", "github", "production", "--repo", "acme/other", "--yes").want(t, 1, "gh repo view acme/other: not found")

	// A private repository on GitHub Free has no environment secrets.
	gh.repo.Private = true
	gh.envErr = errors.New("gh api --method: HTTP 422")
	e.run("ci", "github", "production", "--yes").want(t, 1, "HTTP 422", "on GitHub Free, run this again with --repo-secret")
	if _, err := os.Stat(filepath.Join(e.dir, "keys", "ci-production.pub")); err == nil {
		t.Error("wrote the key though GitHub failed")
	}

	// Strict host key checking without the key: the hint says where it goes.
	e.ssh.UnknownHostKey = true
	e.getenv["CI"] = "true"
	e.run("deploy", "production").want(t, 1, "trellis/known_hosts", "trellis ci github")
}

func TestSSHKeyFromEnvironment(t *testing.T) {
	e := newEnv(t, "minimal")
	e.getenv["TRELLIS_SSH_KEY"] = "not a key"
	e.run("exec", "production", "--", "true").want(t, 1, "TRELLIS_SSH_KEY isn't a private SSH key", "from -----BEGIN to -----END")
}
