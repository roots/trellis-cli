package cli_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/roots/trellis-cli/v2/docs/guide"
	"github.com/roots/trellis-cli/v2/internal/access"
	"github.com/roots/trellis-cli/v2/internal/github"
	"github.com/roots/trellis-cli/v2/internal/lock"
)

// bedrockFiles are a release's files, enough to be detected as Bedrock.
var bedrockFiles = map[string]string{
	"composer.json":          `{"name": "roots/bedrock"}`,
	"config/application.php": "<?php",
	"web/wp-config.php":      "<?php",
	".gitignore":             ".env\n/vendor\n",
}

// fakeGitHub serves Bedrock 1.29.0 as GitHub would; fail makes the tarball
// download fail.
func fakeGitHub(t *testing.T, fail bool) github.Client {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range bedrockFiles {
		_ = tw.WriteHeader(&tar.Header{Name: "roots-bedrock-abc123/" + name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/roots/bedrock/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "1.29.0", "tarball_url": srv.URL + "/tarball"})
		case "/tarball":
			if fail {
				http.Error(w, "boom", http.StatusBadGateway)
				return
			}
			_, _ = w.Write(buf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return github.Client{BaseURL: srv.URL}
}

type fakeTools struct{}

func (fakeTools) Resolve(_ context.Context, name string) (lock.Tool, error) {
	if lock.ArchTool(name) {
		return lock.Tool{Version: "9.9.9", Arch: map[string]string{"amd64": strings.Repeat("b", 64), "arm64": strings.Repeat("c", 64)}}, nil
	}
	return lock.Tool{Version: "9.9.9", SHA256: strings.Repeat("a", 64)}, nil
}

type fakeKeys map[string]string

func (k fakeKeys) GitHubKeys(_ context.Context, user string) ([]string, error) {
	if key, ok := k[user]; ok {
		return []string{key}, nil
	}
	return nil, errors.New("no such user")
}

// sshMachine answers ssh -G and ssh-add -L, for finding your keys.
type sshMachine struct{ config, agent string }

func (m sshMachine) Run(_ context.Context, argv []string, _ io.Reader, stdout, _ io.Writer) error {
	switch {
	case argv[0] == "ssh" && argv[1] == "-G":
		_, err := io.WriteString(stdout, m.config)
		return err
	case slicesContain(argv, "ssh-add"):
		if m.agent == "" {
			return errors.New("exit status 1")
		}
		_, err := io.WriteString(stdout, m.agent)
		return err
	}
	return fmt.Errorf("unexpected %q", argv)
}

func slicesContain(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// newKeyPair makes an ed25519 key: its authorized_keys line and its
// OpenSSH private key.
func newKeyPair(t *testing.T, comment string) (string, []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := ssh.NewPublicKey(pub)
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(p))) + " " + comment, pem.EncodeToMemory(block)
}

// newWorld is an env with no project, and a home of its own: no SSH keys
// yet, its own Trellis config directory, and git configured to start
// repositories on trunk.
func newWorld(t *testing.T) (*env, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("TRELLIS_CONFIG_DIR", filepath.Join(home, ".config", "trellis"))
	t.Setenv("TRELLIS_AGE_KEY", "")
	t.Setenv("TRELLIS_AGE_KEY_FILE", "")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "init.defaultBranch")
	t.Setenv("GIT_CONFIG_VALUE_0", "trunk")
	work := filepath.Join(root, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, dir: work, getenv: map[string]string{"USER": "Scott W"}, exec: sshMachine{},
		github: fakeGitHub(t, false), tools: fakeTools{}, keys: fakeKeys{}}
	return e, home
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestNewWithYourSSHKeyFile(t *testing.T) {
	e, home := newWorld(t)
	pub, priv := newKeyPair(t, "scott@laptop")
	_ = os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), priv, 0o600)
	_ = os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519.pub"), []byte(pub+"\n"), 0o644)
	e.exec = sshMachine{config: "identityfile ~/.ssh/id_ed25519\n"}

	e.run("new", "example.com", "--yes").want(t, 0,
		"Your SSH key: ssh-ed25519 SHA256:", "(~/.ssh/id_ed25519)",
		"✓ Download    Bedrock 1.29.0",
		"Created example.com from Bedrock 1.29.0, with Trellis in example.com/trellis/.",
		"development  example.test", "production   example.com  no server yet",
		"Next: cd example.com && trellis up")

	site := filepath.Join(e.dir, "example.com")
	tdir := filepath.Join(site, "trellis")
	if readFile(t, filepath.Join(site, "composer.json")) != bedrockFiles["composer.json"] {
		t.Error("Bedrock wasn't extracted")
	}
	if _, err := os.Stat(filepath.Join(site, ".git")); err != nil {
		t.Error("no git repository")
	}
	yml := readFile(t, filepath.Join(tdir, "trellis.yml"))
	for _, want := range []string{"admins: [file:keys/scott-w.pub]", "branch: trunk", `version: "8.4"`, "domain: staging.example.com"} {
		if !strings.Contains(yml, want) {
			t.Errorf("trellis.yml lacks %q:\n%s", want, yml)
		}
	}
	if strings.Contains(yml, "deploy:") || strings.Contains(yml, "recipients:") {
		t.Errorf("trellis.yml:\n%s", yml)
	}
	if got := readFile(t, filepath.Join(tdir, "keys", "scott-w.pub")); got != pub+"\n" {
		t.Errorf("key file = %q", got)
	}
	if !strings.Contains(readFile(t, filepath.Join(tdir, "trellis.lock")), "version: 9.9.9") {
		t.Error("trellis.lock doesn't pin the tools")
	}
	if dev := readFile(t, filepath.Join(tdir, "secrets", "development.yml")); !strings.Contains(dev, "db_password") {
		t.Errorf("development secrets:\n%s", dev)
	}
	for _, env := range []string{"staging", "production"} {
		if b := readFile(t, filepath.Join(tdir, "secrets", env+".yml.age")); !strings.Contains(b, "AGE ENCRYPTED FILE") {
			t.Errorf("%s secrets aren't encrypted", env)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "trellis", "age-key.txt")); err == nil {
		t.Error("made a personal age key that isn't needed")
	}

	// It's a working project: everything compiles, decrypting secrets
	// with your key, and environments without servers say so.
	e.dir = tdir
	e.run("check").want(t, 0, "✓ development", "✓ staging", "✓ production", "no host yet")
	e.run("plan", "production").want(t, 1, "environment production has no host")
}

// A key only in an SSH agent (1Password's) can't decrypt: new adds your
// personal age key, making it the first time.
func TestNewWithAnAgentKey(t *testing.T) {
	e, home := newWorld(t)
	agentKey, _ := newKeyPair(t, "1Password: Laptop")
	e.exec = sshMachine{config: "identityfile ~/.ssh/id_ed25519\n", agent: agentKey + "\n"}

	r := e.run("new", "example.com", "--yes", "--json")
	r.want(t, 0)
	var res struct {
		Site          string            `json:"site"`
		Git           string            `json:"git"`
		Admin         string            `json:"admin"`
		AgeKey        string            `json:"age_key"`
		AgeKeyCreated bool              `json:"age_key_created"`
		Domains       map[string]string `json:"domains"`
		Files         []string          `json:"files"`
	}
	if err := json.Unmarshal([]byte(r.out), &res); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if res.Site != "example.com" || res.Git != "initialized" || res.Admin != "file:keys/scott-w.pub" ||
		!strings.HasPrefix(res.AgeKey, "age1") || !res.AgeKeyCreated || res.Domains["development"] != "example.test" || len(res.Files) != 7 || res.Files[6] != "AGENTS.md" {
		t.Errorf("%+v", res)
	}
	// AGENTS.md is the same in every project: nothing generated in it.
	if got := readFile(t, filepath.Join(e.dir, "example.com", "AGENTS.md")); got != string(guide.AgentsMD()) {
		t.Errorf("AGENTS.md:\n%s", got)
	}
	tdir := filepath.Join(e.dir, "example.com", "trellis")
	if got := readFile(t, filepath.Join(tdir, "keys", "scott-w.pub")); got != agentKey+"\n"+res.AgeKey+"\n" {
		t.Errorf("key file = %q", got)
	}
	// The age key decrypts staging and production.
	e.dir = tdir
	e.run("check", "production").want(t, 0, "✓ production")

	// A second project reuses the age key.
	e.dir = filepath.Dir(filepath.Dir(tdir))
	r = e.run("new", "two.example.com", "--yes", "--json")
	r.want(t, 0)
	if !strings.Contains(r.out, `"age_key": "`+res.AgeKey) || strings.Contains(r.out, "age_key_created") {
		t.Errorf("second project:\n%s", r.out)
	}
	_ = home
}

func TestNewAsks(t *testing.T) {
	e, home := newWorld(t)
	pub, priv := newKeyPair(t, "file key")
	_ = os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), priv, 0o600)
	_ = os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519.pub"), []byte(pub), 0o644)
	other, _ := newKeyPair(t, "agent key")
	e.exec = sshMachine{config: "identityfile ~/.ssh/id_ed25519\n", agent: other + "\n"}
	e.tty = true
	// A directory that isn't a domain: the domain has no default. Then the
	// second key, and PHP 8.3.
	e.stdin = "www.example.co.uk\n2\n8.3\n"
	e.run("new", "mysite").want(t, 0,
		"The site's domain: ", "1) ssh-ed25519", "file key (~/.ssh/id_ed25519)", "2) ssh-ed25519", "agent key (SSH agent), decrypts with a personal age key",
		"PHP version [8.4]: ", "production   www.example.co.uk", "development  example.test")
	yml := readFile(t, filepath.Join(e.dir, "mysite", "trellis", "trellis.yml"))
	for _, want := range []string{"  example.co.uk:\n", `version: "8.3"`, "admins: [file:keys/scott-w.pub]"} {
		if !strings.Contains(yml, want) {
			t.Errorf("trellis.yml lacks %q:\n%s", want, yml)
		}
	}
	if got := readFile(t, filepath.Join(e.dir, "mysite", "trellis", "keys", "scott-w.pub")); !strings.HasPrefix(got, other+"\nage1") {
		t.Errorf("key = %q", got)
	}
}

func TestNewRefusals(t *testing.T) {
	e, _ := newWorld(t)
	key, _ := newKeyPair(t, "k")

	// Not empty.
	_ = os.MkdirAll(filepath.Join(e.dir, "taken.com"), 0o755)
	_ = os.WriteFile(filepath.Join(e.dir, "taken.com", "x"), nil, 0o644)
	e.run("new", "taken.com", "--yes", "--key", key).want(t, 1, "isn't empty", "trellis init")

	// No key found, none given.
	e.run("new", "nokey.com", "--yes").want(t, 1, "no SSH key found", "--key github:<user>")
	e.run("new", "mysite", "--yes", "--key", key).want(t, 1, "--yes takes defaults, and there's none", "pass --domain")
	// No domain to suggest, and no terminal to ask in.
	e.run("new", "mysite", "--key", key).want(t, 1, "The site's domain: no answer", "pass --domain")
	e.run("new", "x.com", "--yes", "--key", key, "--php", "eight").want(t, 1, "not a PHP version")
	e.run("new", "x.com", "--yes", "--key", "github:not_a user").want(t, 1, "not a GitHub username")

	// A failed download leaves nothing behind.
	e.github = fakeGitHub(t, true)
	e.run("new", "broken.com", "--yes", "--key", key).want(t, 1, "download Bedrock 1.29.0", "502")
	if _, err := os.Stat(filepath.Join(e.dir, "broken.com")); !os.IsNotExist(err) {
		t.Errorf("broken.com is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "taken.com", "x")); err != nil {
		t.Error("removed a file new didn't make")
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestInit(t *testing.T) {
	e, _ := newWorld(t)
	site := filepath.Join(e.dir, "example.com")
	for name, body := range bedrockFiles {
		p := filepath.Join(site, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	// The site's own AGENTS.md is left alone.
	_ = os.WriteFile(filepath.Join(site, "AGENTS.md"), []byte("# Our site\n"), 0o644)
	gitIn(t, site, "init", "--quiet")
	gitIn(t, site, "symbolic-ref", "HEAD", "refs/heads/develop")
	gitIn(t, site, "remote", "add", "origin", "https://scott:ghp_secret@github.com/example/example.com.git")
	key, _ := newKeyPair(t, "k")
	e.keys = fakeKeys{"scott": key}
	e.dir = site

	e.run("init", "--yes", "--key", "github:scott").want(t, 0,
		"Added Trellis to example.com, in its trellis/ directory.", "staging      staging.example.com", "Next: trellis up",
		"The site's AGENTS.md is unchanged: `trellis docs agents`")
	if got := readFile(t, filepath.Join(site, "AGENTS.md")); got != "# Our site\n" {
		t.Errorf("AGENTS.md changed: %q", got)
	}
	yml := readFile(t, filepath.Join(site, "trellis", "trellis.yml"))
	for _, want := range []string{"branch: develop", "repo: https://github.com/example/example.com.git", "admins: [file:keys/scott.pub]"} {
		if !strings.Contains(yml, want) {
			t.Errorf("trellis.yml lacks %q:\n%s", want, yml)
		}
	}
	if strings.Contains(yml, "ghp_secret") {
		t.Error("trellis.yml has the remote's credentials")
	}
	if got := readFile(t, filepath.Join(site, "trellis", "keys", "scott.pub")); !strings.HasPrefix(got, access.Blob(key)+" github:scott\nage1") {
		t.Errorf("key file = %q", got)
	}

	// Again, from anywhere in the site.
	e.dir = filepath.Join(site, "web")
	e.run("init", "--yes", "--key", "github:scott").want(t, 1, "already in a Trellis project")
}

func TestInitNeedsBedrock(t *testing.T) {
	e, _ := newWorld(t)
	e.run("init", "--yes").want(t, 1, "isn't a Bedrock site", "trellis new <name>")
}
