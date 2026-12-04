package ops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/docs/guide"
	"github.com/roots/trellis-cli/v2/internal/access"
	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/lock"
	"github.com/roots/trellis-cli/v2/internal/project"
	"github.com/roots/trellis-cli/v2/internal/scaffold"
	"github.com/roots/trellis-cli/v2/internal/secrets"
	"github.com/roots/trellis-cli/v2/internal/sshkey"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

// bedrockRepo is where new gets Bedrock.
const bedrockRepo = "roots/bedrock"

// ProjectOptions are new's and init's answers.
type ProjectOptions struct {
	Domains scaffold.Domains
	PHP     string
	// Key is your SSH key: a public key, or github:<user>.
	Key string
}

// NewResult is what new and init made.
type NewResult struct {
	Dir     string `json:"dir"` // the site
	Site    string `json:"site"`
	Bedrock string `json:"bedrock,omitempty"` // the release new started from
	// Git is initialized (new ran git init), existing (the site is in a
	// repository already) or none.
	Git    string `json:"git"`
	Branch string `json:"branch"`
	Repo   string `json:"repo,omitempty"`
	// Domains are the site's domain in each environment.
	Domains map[string]string `json:"domains"`
	// Admin is access.admins.
	Admin string `json:"admin"`
	// AgeKey is your personal age key's public key when your SSH key can't
	// decrypt secrets, so they're encrypted to it too; AgeKeyCreated says
	// whether it was made now.
	AgeKey        string `json:"age_key,omitempty"`
	AgeKeyCreated bool   `json:"age_key_created,omitempty"`
	// Files are what was written, relative to the site.
	Files []string `json:"files"`
	// Agents is what happened to the site's AGENTS.md: written, or kept
	// (it had one already).
	Agents string `json:"agents_md"`
}

// Git states in NewResult.
const (
	GitInitialized = "initialized"
	GitExisting    = "existing"
	GitNone        = "none"
)

// NewTarget checks where new creates a site: a directory that doesn't
// exist yet, or an empty one. A relative path is from f.Dir (-C). It
// returns the absolute path.
func NewTarget(f *app.Factory, path string) (string, error) {
	if !filepath.IsAbs(path) && f.Dir != "" {
		path = filepath.Join(f.Dir, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return abs, nil
	case err != nil:
		return "", err
	case len(entries) > 0:
		return "", app.Errorf("%s isn't empty", abs).WithHint("to add Trellis to a site you have, run `trellis init` in it")
	}
	return abs, nil
}

// InitTarget checks the site init adds Trellis to (f's directory): one
// its stack recognizes (Bedrock), not in a Trellis project already.
func InitTarget(f *app.Factory) (string, error) {
	dir := f.Dir
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if path, err := config.Find(abs); err == nil {
		return "", app.Errorf("%s is already in a Trellis project: %s", abs, path).WithHint("to add another site, add it to that trellis.yml")
	}
	for _, t := range config.SiteTypes {
		if d, ok := stacks.Get(t).(stack.Detector); ok && d.Detect(os.DirFS(abs)) {
			return abs, nil
		}
	}
	return "", app.Errorf("%s isn't a Bedrock site (no composer.json, config/application.php and web/wp-config.php)", abs).
		WithHint("run trellis init in the site's root directory, or create a site with `trellis new <name>`")
}

// KeyChoice is one of your SSH keys.
type KeyChoice struct {
	sshkey.Key
	// Decrypts reports whether the key can decrypt secrets: its private
	// key is one Trellis reads (an agent's keys can't).
	Decrypts bool `json:"decrypts"`
}

// FindKeys lists your SSH keys, those that can decrypt secrets first.
func FindKeys(ctx context.Context, f *app.Factory) []KeyChoice {
	home, _ := os.UserHomeDir()
	can := decrypting(home)
	var keys []KeyChoice
	for _, k := range sshkey.Find(ctx, f.Exec, home) {
		keys = append(keys, KeyChoice{k, can[access.Blob(k.Line)]})
	}
	rank := func(k KeyChoice) int {
		switch {
		case k.Decrypts:
			return 0
		case k.Type == "ssh-ed25519" || k.Type == "ssh-rsa":
			return 1
		}
		return 2
	}
	slices.SortStableFunc(keys, func(a, b KeyChoice) int { return rank(a) - rank(b) })
	return keys
}

// decrypting is the keys secrets can be decrypted with: the SSH private
// keys Trellis reads, by their public key.
func decrypting(home string) map[string]bool {
	can := map[string]bool{}
	for _, p := range secrets.SSHKeyFiles(home) {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		b, err := os.ReadFile(p + ".pub")
		if err != nil {
			continue
		}
		if k, err := sshkey.Parse(strings.TrimSpace(string(b))); err == nil {
			can[access.Blob(k.Line)] = true
		}
	}
	return can
}

var githubUserRe = regexp.MustCompile(`^github:[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// ResolveKey reads a key someone gave (--key, or access add's): github:<user>,
// a public SSH key, or a file with one (a private key's path finds its .pub).
// Errors name it with prefix.
func ResolveKey(prefix, key string) (string, error) {
	key = strings.TrimSpace(key)
	if strings.HasPrefix(key, "github:") {
		if !githubUserRe.MatchString(key) {
			return "", app.Errorf("%s%s: not a GitHub username", prefix, key)
		}
		return key, nil
	}
	if k, err := sshkey.Parse(key); err == nil {
		return k.Line, nil
	}
	path := key
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, rest)
	}
	b, err := os.ReadFile(path)
	if err == nil && bytes.Contains(b, []byte("PRIVATE KEY")) {
		b, err = os.ReadFile(path + ".pub")
	}
	if err != nil {
		return "", app.Errorf("%s%s: %v", prefix, key, err).WithHint("give a public key file, a public key, or github:<user>")
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	k, err := sshkey.Parse(line)
	if err != nil {
		return "", app.Errorf("%s%s: %v", prefix, key, err)
	}
	return k.Line, nil
}

// New creates a Bedrock site in dir (from NewTarget) from Bedrock's latest
// release, as a git repository, and adds Trellis to it.
func New(ctx context.Context, f *app.Factory, dir string, o ProjectOptions) (res *NewResult, err error) {
	existed := isDir(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil { // leave nothing half-made behind
			if existed {
				removeContents(dir)
			} else {
				_ = os.RemoveAll(dir)
			}
		}
	}()
	rel, err := f.GitHub.LatestRelease(ctx, bedrockRepo)
	if err != nil {
		return nil, fmt.Errorf("Bedrock's latest release: %w", err)
	}
	// trellis.lock pins Composer and wp-cli by downloading them: at the
	// same time as Bedrock.
	st := f.IO.UI.Start("Download", "Bedrock "+rel.Tag+", Composer and wp-cli")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	locked := pin(ctx, f, o.Key)
	if err := f.GitHub.Extract(ctx, rel, dir); err != nil {
		st.Fail("Bedrock " + rel.Tag + " didn't download")
		return nil, fmt.Errorf("download Bedrock %s: %w", rel.Tag, err)
	}
	st.Done("Bedrock " + rel.Tag)
	res = &NewResult{Dir: dir, Bedrock: rel.Tag}
	if _, err := exec.LookPath("git"); err != nil {
		res.Git = GitNone
	} else if in, _, _ := gitInfo(ctx, dir); in {
		res.Git = GitExisting // e.g. new inside a repository of several sites
	} else if _, err := git(ctx, dir, "init", "--quiet"); err != nil {
		f.Warn("git init: %v", err)
		res.Git = GitNone
	} else {
		res.Git = GitInitialized
	}
	_, res.Branch, res.Repo = gitInfo(ctx, dir)
	return res, addTrellis(f, dir, o, res, locked)
}

// Init adds Trellis to the site in dir (from InitTarget).
func Init(ctx context.Context, f *app.Factory, dir string, o ProjectOptions) (*NewResult, error) {
	st := f.IO.UI.Start("Lock", "pinning Composer and wp-cli")
	locked := pin(ctx, f, o.Key)
	res := &NewResult{Dir: dir, Git: GitNone}
	if in, branch, repo := gitInfo(ctx, dir); in {
		res.Git, res.Branch, res.Repo = GitExisting, branch, repo
	}
	if err := addTrellis(f, dir, o, res, locked); err != nil {
		st.Fail("Trellis wasn't added")
		return res, err
	}
	st.Done("Composer and wp-cli pinned in trellis.lock")
	return res, nil
}

type pinned struct {
	lock *lock.Lock
	keys []string // o.Key's
	err  error
}

// pin resolves a new trellis.lock in the background (Composer and wp-cli)
// and fetches a github: key.
func pin(ctx context.Context, f *app.Factory, key string) <-chan pinned {
	c := make(chan pinned, 1)
	go func() {
		keys := []string{key}
		if strings.HasPrefix(key, "github:") {
			var err error
			if keys, err = githubKeys(ctx, f, key); err != nil {
				c <- pinned{err: err}
				return
			}
		}
		l, err := lock.Update(ctx, lock.New(), lock.UpdateOptions{Tools: f.Tools})
		if err != nil {
			err = fmt.Errorf("trellis.lock: %w", err)
		}
		c <- pinned{l, keys, err}
	}()
	return c
}

// githubKeys fetches github:<user>'s public SSH keys.
func githubKeys(ctx context.Context, f *app.Factory, ref string) ([]string, error) {
	user := strings.TrimPrefix(ref, "github:")
	lines, err := f.KeyFetcher.GitHubKeys(ctx, user)
	if err != nil {
		return nil, app.Errorf("%s: %v", ref, err)
	}
	var keys []string
	for _, l := range lines {
		k, err := sshkey.Parse(l)
		if err != nil {
			return nil, app.Errorf("%s: %v", ref, err)
		}
		keys = append(keys, k.Line)
	}
	if len(keys) == 0 {
		return nil, app.Errorf("%s has no public SSH keys on GitHub", ref).WithHint("they'd be at https://github.com/%s.keys", user)
	}
	return keys, nil
}

// addTrellis writes the site's trellis/: trellis.yml, your key, the lock
// file and every environment's generated secrets.
func addTrellis(f *app.Factory, dir string, o ProjectOptions, res *NewResult, locked <-chan pinned) (err error) {
	if res.Branch == "" {
		res.Branch = "main"
	}
	res.Site = o.Domains.Site
	res.Domains = map[string]string{}
	for _, env := range scaffold.Environments {
		res.Domains[env] = o.Domains.ForEnv(env)
	}
	p := <-locked
	if p.err != nil {
		return p.err
	}

	tdir := filepath.Join(dir, config.Dir)
	if err := os.Mkdir(tdir, 0o755); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tdir)
		}
	}()
	write := func(name string, b []byte, mode os.FileMode) error {
		path := filepath.Join(tdir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		res.Files = append(res.Files, filepath.ToSlash(filepath.Join(config.Dir, name)))
		return os.WriteFile(path, b, mode)
	}

	// You're the admin, with your SSH key or your GitHub keys, in a key
	// file: compiling, here and for teammates, is offline.
	name, source := userName(f), ""
	if user, ok := strings.CutPrefix(o.Key, "github:"); ok {
		name, source = strings.ToLower(user), strings.ToLower(o.Key)
	}
	keys := p.keys
	res.Admin = access.FileRef(name)
	spec := scaffold.Spec{Domains: o.Domains, Branch: res.Branch, Repo: res.Repo, PHP: o.PHP, Admin: res.Admin}

	// Secrets are encrypted to admins' SSH keys, but only a key with its
	// private key on disk decrypts (age can't use an agent): otherwise,
	// your personal age key decrypts them.
	home, _ := os.UserHomeDir()
	can := decrypting(home)
	if !slices.ContainsFunc(keys, func(k string) bool { return can[access.Blob(k)] }) {
		res.AgeKey, res.AgeKeyCreated, err = secrets.PersonalKey(app.ConfigDir())
		if err != nil {
			return fmt.Errorf("your personal age key: %w", err)
		}
		keys = append(slices.Clone(keys), res.AgeKey)
	}
	file, _, _ := access.AddKeys(nil, source, keys)
	if err := write(access.FilePath(name), file, 0o644); err != nil {
		return err
	}

	if err := write(config.FileName, scaffold.TrellisYML(spec), 0o644); err != nil {
		return err
	}
	b, err := p.lock.Marshal()
	if err != nil {
		return err
	}
	if err := write(lock.FileName, b, 0o644); err != nil {
		return err
	}

	proj, err := project.Open(tdir)
	if err != nil {
		return err
	}
	for _, env := range proj.Config.EnvironmentNames() {
		e, err := proj.Config.Resolve(env)
		if err != nil {
			return err
		}
		doc, err := secrets.ParseDoc(nil)
		if err != nil {
			return err
		}
		if _, err := doc.Ensure(project.GeneratedSecrets(e)); err != nil {
			return err
		}
		b, err := doc.Marshal()
		if err != nil {
			return err
		}
		path, warnings, err := proj.SaveSecrets(env, b)
		for _, w := range warnings {
			f.Warn("%s", w)
		}
		if err != nil {
			return fmt.Errorf("%s secrets: %w", env, err)
		}
		rel, _ := filepath.Rel(dir, path)
		res.Files = append(res.Files, filepath.ToSlash(rel))
	}
	return writeAgentsMD(dir, res)
}

// AgentsFile is the file coding agents read for a repository's
// instructions.
const AgentsFile = "AGENTS.md"

// writeAgentsMD gives the site an AGENTS.md about Trellis, unless it has
// one: then it's the site's own, and Trellis leaves it alone. It's the same
// in every project (trellis docs agents): what's specific to one comes from
// the CLI.
func writeAgentsMD(dir string, res *NewResult) error {
	path := filepath.Join(dir, AgentsFile)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		res.Agents = "kept"
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(guide.AgentsMD()); err != nil {
		_ = f.Close()
		return err
	}
	res.Agents = "written"
	res.Files = append(res.Files, AgentsFile)
	return f.Close()
}

var unsafeName = regexp.MustCompile(`[^a-z0-9._-]+`)

// userName names your key file: your login name.
func userName(f *app.Factory) string {
	n := strings.Trim(unsafeName.ReplaceAllString(strings.ToLower(f.Getenv("USER")), "-"), "-.")
	if n == "" {
		return "admin"
	}
	return n
}

// gitInfo reports whether dir is in a git work tree, its branch and its
// origin (without credentials).
func gitInfo(ctx context.Context, dir string) (in bool, branch, repo string) {
	if out, err := git(ctx, dir, "rev-parse", "--is-inside-work-tree"); err != nil || out != "true" {
		return false, "", ""
	}
	branch, _ = git(ctx, dir, "symbolic-ref", "--short", "HEAD")
	repo, _ = git(ctx, dir, "remote", "get-url", "origin")
	return true, branch, cleanRepoURL(repo)
}

// cleanRepoURL drops credentials from a remote's URL: trellis.yml is
// committed.
func cleanRepoURL(s string) string {
	if !strings.Contains(s, "://") {
		return s // scp-like: git@github.com:owner/repo.git
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	u.User = nil
	return u.String()
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return "", errors.New(strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func isDir(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

func removeContents(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}
