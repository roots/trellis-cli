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
	// Admin is access.admins (and access.deploy).
	Admin string `json:"admin"`
	// AgeKey is your personal age key's public key when your SSH key can't
	// decrypt secrets, so they're encrypted to it too; AgeKeyCreated says
	// whether it was made now.
	AgeKey        string `json:"age_key,omitempty"`
	AgeKeyCreated bool   `json:"age_key_created,omitempty"`
	// Files are what was written in trellis/, relative to the site.
	Files []string `json:"files"`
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
		keys = append(keys, KeyChoice{k, can[sshkey.Blob(k.Line)]})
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
			can[sshkey.Blob(k.Line)] = true
		}
	}
	return can
}

var githubUserRe = regexp.MustCompile(`^github:[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

// ResolveKey reads --key: github:<user>, a public key, or a file with one
// (a private key's path finds its .pub).
func ResolveKey(arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if strings.HasPrefix(arg, "github:") {
		if !githubUserRe.MatchString(arg) {
			return "", app.Errorf("--key %s: not a GitHub username", arg)
		}
		return arg, nil
	}
	if k, err := sshkey.Parse(arg); err == nil {
		return k.Line, nil
	}
	path := arg
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, rest)
	}
	b, err := os.ReadFile(path)
	if err == nil && bytes.Contains(b, []byte("PRIVATE KEY")) {
		b, err = os.ReadFile(path + ".pub")
	}
	if err != nil {
		return "", app.Errorf("--key %s: %v", arg, err).WithHint("pass a public key file, a public key, or github:<user>")
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	k, err := sshkey.Parse(line)
	if err != nil {
		return "", app.Errorf("--key %s: %v", arg, err)
	}
	return k.Line, nil
}

// New creates a Bedrock site in dir (from NewTarget) from Bedrock's latest
// release, as a git repository, and adds Trellis to it.
func New(ctx context.Context, f *app.Factory, dir string, o ProjectOptions, step func(string, ...any)) (res *NewResult, err error) {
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
	step("Downloading Bedrock %s, Composer and wp-cli…", rel.Tag)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	locked := pin(ctx, f, o.Key)
	if err := f.GitHub.Extract(ctx, rel, dir); err != nil {
		return nil, fmt.Errorf("download Bedrock %s: %w", rel.Tag, err)
	}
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
func Init(ctx context.Context, f *app.Factory, dir string, o ProjectOptions, step func(string, ...any)) (*NewResult, error) {
	step("Pinning Composer and wp-cli in trellis.lock…")
	locked := pin(ctx, f, o.Key)
	res := &NewResult{Dir: dir, Git: GitNone}
	if in, branch, repo := gitInfo(ctx, dir); in {
		res.Git, res.Branch, res.Repo = GitExisting, branch, repo
	}
	return res, addTrellis(f, dir, o, res, locked)
}

type pinned struct {
	lock *lock.Lock
	err  error
}

// pin resolves a new trellis.lock in the background: Composer, wp-cli and
// a github: key.
func pin(ctx context.Context, f *app.Factory, key string) <-chan pinned {
	c := make(chan pinned, 1)
	go func() {
		var refs []string
		if strings.HasPrefix(key, "github:") {
			refs = append(refs, key)
		}
		l, err := lock.Update(ctx, lock.New(), refs, f.KeyFetcher, lock.UpdateOptions{Tools: f.Tools})
		c <- pinned{l, err}
	}()
	return c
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
		return fmt.Errorf("trellis.lock: %w", p.err)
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

	// You're the admin and deployer, with your SSH key (a key file, so
	// teammates' trellis can read it offline) or your GitHub keys.
	res.Admin = o.Key
	keys := p.lock.SSHKeys[o.Key]
	if !strings.HasPrefix(o.Key, "github:") {
		name := "keys/" + userName(f) + ".pub"
		if err := write(name, []byte(o.Key+"\n"), 0o644); err != nil {
			return err
		}
		res.Admin, keys = "file:"+name, []string{o.Key}
	}
	spec := scaffold.Spec{Domains: o.Domains, Branch: res.Branch, Repo: res.Repo, PHP: o.PHP, Admin: res.Admin}

	// Secrets are encrypted to admins' SSH keys, but only a key with its
	// private key on disk decrypts (age can't use an agent): otherwise,
	// your personal age key decrypts them.
	home, _ := os.UserHomeDir()
	can := decrypting(home)
	if !slices.ContainsFunc(keys, func(k string) bool { return can[sshkey.Blob(k)] }) {
		res.AgeKey, res.AgeKeyCreated, err = secrets.PersonalKey(app.ConfigDir())
		if err != nil {
			return fmt.Errorf("your personal age key: %w", err)
		}
		spec.Recipient = res.AgeKey
		spec.RecipientNote = userName(f) + "'s personal age key (" + tilde(secrets.PersonalKeyFile(app.ConfigDir()), home) + "), to decrypt secrets"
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
			// A key age can't encrypt to (ECDSA) is why the age key is there.
			if res.AgeKey == "" || !strings.Contains(w, "can't decrypt secrets") {
				f.Warn("%s", w)
			}
		}
		if err != nil {
			return fmt.Errorf("%s secrets: %w", env, err)
		}
		rel, _ := filepath.Rel(dir, path)
		res.Files = append(res.Files, filepath.ToSlash(rel))
	}
	return nil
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

// tilde shortens a path in home to ~/….
func tilde(path, home string) string {
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok && home != "" {
		return "~/" + filepath.ToSlash(rest)
	}
	return path
}

func isDir(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

func removeContents(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}
