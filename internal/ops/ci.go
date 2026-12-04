package ops

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/roots/trellis-cli/v2/internal/access"
	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/ci"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/deploy"
	"github.com/roots/trellis-cli/v2/internal/github"
	"github.com/roots/trellis-cli/v2/internal/knownhosts"
	"github.com/roots/trellis-cli/v2/internal/secrets"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

// CIGitHubOptions is how trellis ci github sets deploys up.
type CIGitHubOptions struct {
	// Push deploys every push to the site's branch too, not only runs
	// someone starts.
	Push bool
	// AnyBranch lets runs on any branch deploy (and read the key). Without
	// it, the GitHub environment only lets the site's branch.
	AnyBranch bool
	// RepoSecret keeps the key in a repository secret instead of a GitHub
	// environment's, which private repositories on GitHub Free don't have.
	RepoSecret bool
	// Repo is the GitHub repository, OWNER/REPO (default: the site's).
	Repo string
}

// CIGitHub is a GitHub Actions deploy of a site to an environment, worked
// out and ready to be made.
type CIGitHub struct {
	Environment string `json:"environment"`
	Site        string `json:"site"`
	Repository  string `json:"repository"`
	Branch      string `json:"branch"`
	// Push reports that pushes to Branch deploy. Runs started by hand
	// always can.
	Push bool `json:"push"`
	// GitHubEnvironment holds the secret ("" for a repository secret).
	// Without AnyBranch, only runs on Branch can use it.
	GitHubEnvironment string `json:"github_environment,omitempty"`
	AnyBranch         bool   `json:"any_branch"`
	Secret            string `json:"secret"`
	// Workflow is the workflow's file in the repository. WorkflowKept
	// reports that it's there already, and is left as it is.
	Workflow     string    `json:"workflow"`
	WorkflowKept bool      `json:"workflow_kept"`
	Key          PublicKey `json:"key"`
	// Replaces reports that the key replaces one made before.
	Replaces bool        `json:"replaces"`
	KeyFile  string      `json:"key_file"`
	HostKeys []PublicKey `json:"host_keys"`
	// Files are the files it writes, relative to the repository.
	Files []string `json:"files"`
	// Apply reports that the server needs an apply to let the key in.
	Apply bool `json:"apply"`

	private      []byte // the key, for the secret
	repoPrivate  bool
	access       *AccessChange
	known        []byte
	knownPath    string
	workflow     ci.GitHubWorkflow
	workflowPath string
}

// PlanCIGitHub works out deploying site to env from GitHub Actions: a new
// deploy key, the server's host keys, the secret and the workflow. It reads
// the server's host keys and asks GitHub about the repository, and changes
// nothing until the change is made.
func PlanCIGitHub(ctx context.Context, f *app.Factory, e *config.Environment, site config.Site, o CIGitHubOptions) (*CIGitHub, error) {
	if err := notDevelopment(e); err != nil {
		return nil, err
	}
	if e.Host == "" {
		return nil, app.Errorf("%s has no host", e.Name).WithHint("set environments.%s.host in trellis.yml: CI needs the server's host key", e.Name)
	}
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	st := stacks.Get(site.Type)
	source := site.Source
	if !filepath.IsAbs(source) {
		source = filepath.Join(p.Root, source)
	}
	clone, _, err := deploy.Locate(ctx, source, site.Repo, st.Build(site).Requires)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", site.Name, err)
	}
	top, sub, err := deploy.Locate(ctx, p.Root, "", nil)
	if err != nil {
		return nil, app.Errorf("trellis.yml isn't in a git repository, which a workflow could check out")
	}
	if !sameDir(top, clone) {
		return nil, app.Errorf("%s's code is in another repository (%s) than trellis.yml (%s)", site.Name, clone, top).
			WithHint("a workflow checks out one repository: keep trellis/ in the site's")
	}

	repo, err := githubRepo(ctx, f, top, site, o.Repo)
	if err != nil {
		return nil, err
	}
	c := &CIGitHub{Environment: e.Name, Site: site.Name, Repository: repo.Name, Branch: site.Branch, Push: o.Push,
		AnyBranch: o.AnyBranch, Secret: "TRELLIS_SSH_KEY", HostKeys: []PublicKey{}, Files: []string{}, repoPrivate: repo.Private}
	if o.RepoSecret {
		c.Secret += "_" + secretSuffix(e.Name)
	} else {
		c.GitHubEnvironment = e.Name
	}

	line, private, err := newDeployKey("ci github " + repo.Name + " " + e.Name)
	if err != nil {
		return nil, err
	}
	c.private, c.Key = private, publicKey(line)
	name := "ci-" + strings.ToLower(e.Name)
	if c.access, err = planDeployKey(f, p, name, line, e.Name); err != nil {
		return nil, err
	}
	c.Replaces = len(c.access.RemovedKeys) > 0
	c.Apply = len(c.access.Apply) > 0
	// Files under the project, by their path in the repository.
	inRepo := func(rel string) string { return path.Join(sub, rel) }
	c.KeyFile = inRepo(access.FilePath(name))
	for _, w := range c.access.writes {
		c.Files = append(c.Files, inRepo(w.path))
	}

	// The host keys come over your own connection, which ssh checked.
	ep, err := f.Endpoint(ctx, e, app.Admin)
	if err != nil {
		return nil, err
	}
	keys, err := ep.SSH.HostKeys(ctx, ep.Target)
	if err != nil {
		return nil, err
	}
	c.HostKeys = publicKeys(keys)
	c.knownPath = filepath.Join(p.Root, knownhosts.FileName)
	before, err := os.ReadFile(c.knownPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if c.known, err = knownhosts.Set(before, knownhosts.Host(e.Host, e.Port), keys); err != nil {
		return nil, err
	}
	if string(c.known) != string(before) {
		c.Files = append(c.Files, inRepo(knownhosts.FileName))
	}

	c.workflow = ci.GitHubWorkflow{Env: e.Name, Branch: site.Branch, Push: o.Push, Environment: c.GitHubEnvironment, Secret: c.Secret}
	if len(e.Sites) > 1 {
		c.workflow.Site = site.Name
	}
	if err := c.workflow.Check(); err != nil {
		return nil, err
	}
	if c.GitHubEnvironment != "" && site.Domain != "" {
		c.workflow.URL = stack.Scheme(site) + "://" + site.Domain
	}
	// From the repository's root, trellis finds trellis.yml there or in
	// trellis/; anywhere else, the deploy runs where it is.
	if sub != "" && sub != config.Dir {
		c.workflow.Dir = sub
	}
	if s, ok := st.(stack.CI); ok {
		c.workflow.Setup = s.CI(e, site)
	}
	c.Workflow = ".github/workflows/" + c.workflow.FileName()
	c.workflowPath = filepath.Join(top, ".github", "workflows", c.workflow.FileName())
	if _, err := os.Stat(c.workflowPath); err == nil {
		c.WorkflowKept = true
	} else {
		c.Files = append(c.Files, c.Workflow)
	}
	return c, nil
}

// SetPush changes whether pushes to the branch deploy.
func (c *CIGitHub) SetPush(push bool) { c.Push, c.workflow.Push = push, push }

// WorkflowYAML is the workflow it writes (nil when it keeps the one there).
func (c *CIGitHub) WorkflowYAML() []byte {
	if c.WorkflowKept {
		return nil
	}
	return c.workflow.YAML()
}

// Make sets up GitHub, then writes the files: a failure at GitHub leaves
// the project as it was, and running it again replaces the key.
func (c *CIGitHub) Make(ctx context.Context, f *app.Factory) error {
	if c.GitHubEnvironment != "" {
		branch := c.Branch
		if c.AnyBranch {
			branch = ""
		}
		if err := f.GH.Environment(ctx, c.Repository, c.GitHubEnvironment, branch); err != nil {
			return c.githubError(err)
		}
	}
	if err := f.GH.SetSecret(ctx, c.Repository, c.GitHubEnvironment, c.Secret, c.private); err != nil {
		return c.githubError(err)
	}
	if err := c.access.Make(); err != nil {
		return err
	}
	if err := secrets.WriteFile(c.knownPath, c.known, 0o644); err != nil {
		return err
	}
	if !c.WorkflowKept {
		return secrets.WriteFile(c.workflowPath, c.workflow.YAML(), 0o644)
	}
	return nil
}

// githubError is err with what to do about it.
func (c *CIGitHub) githubError(err error) error {
	e := &app.Error{Message: err.Error(), Err: err}
	var ge *github.Error
	if errors.As(err, &ge) {
		e.Hint = ge.Hint
	}
	if c.GitHubEnvironment != "" && c.repoPrivate {
		e.Hint = "private repositories need GitHub Pro, Team or Enterprise for environment secrets; on GitHub Free, run this again with --repo-secret"
	}
	return e
}

// githubRepo finds the site's repository on GitHub, and checks gh can reach
// it: name (OWNER/REPO) when given, else the site's repo, else the clone's
// origin.
func githubRepo(ctx context.Context, f *app.Factory, clone string, site config.Site, name string) (github.Repo, error) {
	if name != "" && !github.IsRepoName(name) {
		return github.Repo{}, app.Errorf("--repo %s: name it OWNER/REPO", name)
	}
	if name == "" {
		name = github.RepoName(site.Repo)
	}
	if name == "" {
		if out, err := exec.CommandContext(ctx, "git", "-C", clone, "remote", "get-url", "origin").Output(); err == nil {
			name = github.RepoName(string(out))
		}
	}
	if name == "" {
		return github.Repo{}, app.Errorf("can't tell %s's GitHub repository from its repo or its clone's origin", site.Name).
			WithHint("pass --repo OWNER/REPO")
	}
	r, err := f.GH.Repo(ctx, name)
	if err != nil {
		e := &app.Error{Message: err.Error(), Err: err}
		var ge *github.Error
		if errors.As(err, &ge) {
			e.Hint = ge.Hint
		}
		return github.Repo{}, e
	}
	return r, nil
}

// newDeployKey makes an ed25519 key pair: the public key as an
// authorized_keys line with comment, and the private key in OpenSSH's
// format, which never touches the disk.
func newDeployKey(comment string) (line string, private []byte, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", nil, err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " " + comment, pem.EncodeToMemory(block), nil
}

// secretSuffix is an environment's name as part of a secret's: letters,
// digits and underscores, in capitals.
func secretSuffix(env string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, env)
}

// sameDir reports whether a and b are the same directory.
func sameDir(a, b string) bool {
	x, err1 := filepath.EvalSymlinks(a)
	y, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && x == y
}
