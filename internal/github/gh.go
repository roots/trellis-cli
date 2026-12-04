package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
)

// CLI is GitHub through the GitHub CLI (gh), logged in as you: trellis ci
// github sets up deploys with it.
type CLI interface {
	// Repo checks that gh can reach the repository (OWNER/REPO), and
	// describes it.
	Repo(ctx context.Context, name string) (Repo, error)
	// Environment creates or updates a deployment environment. With a
	// branch, only workflow runs on it can deploy to it (and read its
	// secrets); "" lets any branch.
	Environment(ctx context.Context, repo, name, branch string) error
	// SetSecret sets an Actions secret: the environment env's, or the
	// repository's when env is "".
	SetSecret(ctx context.Context, repo, env, name string, value []byte) error
}

// Repo is a GitHub repository.
type Repo struct {
	Name string `json:"name"` // OWNER/REPO
	// Private reports a private or internal repository: environment
	// secrets there need a paid plan.
	Private bool `json:"private"`
}

// Exec runs a local process.
type Exec interface {
	Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error
}

// GH runs gh.
type GH struct{ Exec Exec }

func (g GH) run(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	var out, errb bytes.Buffer
	var in io.Reader
	if stdin != nil {
		in = bytes.NewReader(stdin)
	}
	err := g.Exec.Run(ctx, append([]string{"gh"}, args...), in, &out, &errb)
	if err == nil {
		return out.Bytes(), nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return nil, &Error{Message: "the GitHub CLI (gh) isn't installed", Hint: "install it (https://cli.github.com), then run `gh auth login`"}
	}
	msg := strings.TrimSpace(errb.String())
	if msg == "" {
		msg = err.Error()
	}
	e := &Error{Message: "gh " + args[0] + " " + args[1] + ": " + msg}
	if strings.Contains(msg, "gh auth login") {
		e.Hint = "log in with `gh auth login`"
	}
	return nil, e
}

// Error is a failure with a hint for what to do.
type Error struct{ Message, Hint string }

func (e *Error) Error() string { return e.Message }

func (g GH) Repo(ctx context.Context, name string) (Repo, error) {
	out, err := g.run(ctx, nil, "repo", "view", name, "--json", "nameWithOwner,visibility")
	if err != nil {
		return Repo{}, err
	}
	var r struct{ NameWithOwner, Visibility string }
	if err := json.Unmarshal(out, &r); err != nil {
		return Repo{}, fmt.Errorf("gh repo view %s: %w", name, err)
	}
	return Repo{Name: r.NameWithOwner, Private: r.Visibility != "PUBLIC"}, nil
}

func (g GH) Environment(ctx context.Context, repo, name, branch string) error {
	path := "repos/" + repo + "/environments/" + url.PathEscape(name)
	body := `{"deployment_branch_policy":null}`
	if branch != "" {
		body = `{"deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}`
	}
	if _, err := g.run(ctx, []byte(body), "api", "--method", "PUT", path, "--input", "-"); err != nil {
		return err
	}
	if branch == "" {
		return nil
	}
	out, err := g.run(ctx, nil, "api", path+"/deployment-branch-policies?per_page=100")
	if err != nil {
		return err
	}
	var list struct {
		Policies []struct{ Name, Type string } `json:"branch_policies"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return fmt.Errorf("%s's deployment branches: %w", name, err)
	}
	for _, p := range list.Policies {
		if p.Name == branch && p.Type != "tag" {
			return nil
		}
	}
	_, err = g.run(ctx, nil, "api", "--method", "POST", path+"/deployment-branch-policies", "-f", "name="+branch, "-f", "type=branch")
	return err
}

func (g GH) SetSecret(ctx context.Context, repo, env, name string, value []byte) error {
	args := []string{"secret", "set", name, "--repo", repo}
	if env != "" {
		args = append(args, "--env", env)
	}
	_, err := g.run(ctx, value, args...)
	return err
}

var (
	scpURL  = regexp.MustCompile(`^[\w.-]+@github\.com:([\w.-]+/[\w.-]+?)(?:\.git)?/?$`)
	repoArg = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
)

// RepoName is the OWNER/REPO of a github.com clone URL (ssh or https), or
// "" when it isn't one.
func RepoName(clone string) string {
	clone = strings.TrimSpace(clone)
	if m := scpURL.FindStringSubmatch(clone); m != nil {
		return m[1]
	}
	u, err := url.Parse(clone)
	if err != nil || u.Hostname() != "github.com" || (u.Scheme != "https" && u.Scheme != "ssh" && u.Scheme != "git") {
		return ""
	}
	name := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if !repoArg.MatchString(name) {
		return ""
	}
	return name
}

// IsRepoName reports whether s is OWNER/REPO.
func IsRepoName(s string) bool { return repoArg.MatchString(s) }
