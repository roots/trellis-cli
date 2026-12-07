package cli_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/cli"
	"github.com/roots/trellis-cli/v2/internal/devca"
	"github.com/roots/trellis-cli/v2/internal/github"
	"github.com/roots/trellis-cli/v2/internal/lock"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/remote/remotetest"
	"github.com/roots/trellis-cli/v2/internal/trellistest"
)

var update = flag.Bool("update", false, "rewrite golden files")

// env is a test run's world: a project, a fake server and captured output.
type env struct {
	t      *testing.T
	dir    string // the project (trellis/)
	ssh    *remotetest.FakeSSH
	host   *trellistest.Fake
	getenv map[string]string
	tty    bool
	stdin  string
	// exec replaces ssh (machine, for up and down); hosts is /etc/hosts.
	exec  remote.Exec
	hosts string
	// github, keys and tools stand in for the network (new and init).
	github github.Client
	keys   github.KeyFetcher
	tools  lock.ToolResolver
	// gh stands in for the GitHub CLI (ci github).
	gh github.CLI
	// trust stands in for the System keychain (up).
	trust fakeTrust
	// net and roots stand in for the network and the CAs this machine
	// trusts (status).
	net   *fakeNet
	roots *x509.CertPool
}

// newEnv copies a test project into site/trellis/ of a temporary
// directory, so the site is its parent (the default source).
func newEnv(t *testing.T, project string) *env {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "site", "trellis")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("..", "testdata", "projects", project))); err != nil {
		t.Fatal(err)
	}
	h := trellistest.New()
	// Your own Trellis settings and development CA stay out of tests.
	t.Setenv("TRELLIS_CONFIG_DIR", filepath.Join(root, "config"))
	return &env{t: t, dir: dir, host: h, ssh: remotetest.New(h, "root", "web"), getenv: map[string]string{}}
}

// fakeTrust stands in for the System keychain: it records what it was
// asked to trust.
type fakeTrust struct{ trusted map[string]bool }

func (f *fakeTrust) Trusted(ca *devca.CA) bool { return f.trusted[ca.CertPath()] }

func (f *fakeTrust) Trust(_ context.Context, ca *devca.CA) error {
	if f.trusted == nil {
		f.trusted = map[string]bool{}
	}
	f.trusted[ca.CertPath()] = true
	return nil
}

type run struct {
	out, err string
	code     int
}

func (e *env) run(args ...string) run {
	e.t.Helper()
	io, in, out, errOut := app.Test()
	io.SetTTY(e.tty)
	in.WriteString(e.stdin)
	bin := remotetest.Binary(e.t)
	var x remote.Exec = e.ssh
	if e.exec != nil {
		x = e.exec
	}
	f := &app.Factory{
		IO: io, Version: "test",
		Getenv:     func(k string) string { return e.getenv[k] },
		Now:        func() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) },
		Exec:       x,
		HostsFile:  e.hosts,
		GOOS:       "darwin",
		FindAgent:  func(string) (remote.Binary, error) { return bin, nil },
		GitHub:     e.github,
		KeyFetcher: e.keys,
		GH:         e.gh,
		Tools:      e.tools,
		CATrust:    &e.trust,
		Net:        e.net,
		Roots:      e.roots,
	}
	code := cli.Execute(f, append([]string{"-C", e.dir}, args...))
	return run{out.String(), errOut.String(), code}
}

func (r run) want(t *testing.T, code int, contains ...string) {
	t.Helper()
	if r.code != code {
		t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", r.code, code, r.out, r.err)
	}
	for _, c := range contains {
		if !strings.Contains(r.out+r.err, c) {
			t.Errorf("output lacks %q\nstdout:\n%s\nstderr:\n%s", c, r.out, r.err)
		}
	}
}

// TestHelp pins every command's help: it's product copy. Run
// `go test ./internal/cli -update` after changing it, and review the diff.
func TestHelp(t *testing.T) {
	e := newEnv(t, "minimal")
	for _, args := range [][]string{
		{}, {"new"}, {"init"}, {"up"}, {"down"}, {"open"}, {"wp"}, {"db"}, {"db", "export"}, {"db", "import"}, {"pull"}, {"logs"}, {"ssh"}, {"exec"}, {"status"}, {"deploy"}, {"rollback"}, {"plan"}, {"apply"}, {"server"}, {"server", "update"}, {"server", "reboot"},
		{"check"}, {"show"}, {"access"}, {"access", "list"}, {"access", "add"}, {"access", "remove"}, {"secrets"}, {"secrets", "set"}, {"ci"}, {"ci", "github"}, {"lock"}, {"eject"}, {"docs"},
	} {
		name := strings.Join(append([]string{"trellis"}, args...), "-")
		t.Run(name, func(t *testing.T) {
			r := e.run(append(args, "--help")...)
			if r.code != 0 || r.err != "" {
				t.Fatalf("exit %d: %s", r.code, r.err)
			}
			path := filepath.Join("testdata", "help", name+".golden")
			if *update {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(r.out), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update)", err)
			}
			if r.out != string(want) {
				t.Errorf("help differs from %s (run with -update and review):\n%s", path, r.out)
			}
		})
	}
}

func TestCheck(t *testing.T) {
	e := newEnv(t, "minimal")
	e.run("check").want(t, 0, "✓ development", "✓ production", "warning: ")
	r := e.run("check", "production", "--json")
	r.want(t, 0)
	var res struct {
		Version      int  `json:"version"`
		OK           bool `json:"ok"`
		Environments []struct {
			Environment string `json:"environment"`
		} `json:"environments"`
	}
	if err := json.Unmarshal([]byte(r.out), &res); err != nil || res.Version != 1 || !res.OK || res.Environments[0].Environment != "production" {
		t.Errorf("json: %v %+v\n%s", err, res, r.out)
	}
}

func TestErrors(t *testing.T) {
	e := newEnv(t, "minimal")
	e.run("plan").want(t, 1, "Error: plan needs an environment", "usage: trellis plan <env>...")
	e.run("deploy", "staging").want(t, 1, `there's no environment "staging"`, "environments: development, production")
	e.run("deploy", "production", "shop.example.com").want(t, 1, `production has no site "shop.example.com"`, "sites: example.com")
	e.run("plan", "production", "--bogus").want(t, 1, "unknown flag: --bogus", "see `trellis plan --help`")
	e.run("exec", "production", "wp").want(t, 1, "exec needs a command after --")

	ansible := t.TempDir()
	for _, p := range []string{"trellis/group_vars/all", "site/web"} {
		if err := os.MkdirAll(filepath.Join(ansible, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ansible, "trellis", "server.yml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.dir = filepath.Join(ansible, "site", "web")
	e.run("check").want(t, 1, "is a Trellis project that uses Ansible", "trellis-cli 1.x")
}

func TestPlanAndApply(t *testing.T) {
	e := newEnv(t, "minimal")
	e.run("plan", "production").want(t, 0, "production · 203.0.113.10 · first apply", "→ trellis apply production")
	e.run("plan", "production", "--exit-code").want(t, 2)

	r := e.run("plan", "production", "--json")
	r.want(t, 0)
	var plan struct {
		Version      int `json:"version"`
		Environments []struct {
			Server string          `json:"server"`
			Plan   json.RawMessage `json:"plan"`
		} `json:"environments"`
	}
	if err := json.Unmarshal([]byte(r.out), &plan); err != nil || plan.Version != 1 || plan.Environments[0].Server != "203.0.113.10" || len(plan.Environments[0].Plan) < 100 {
		t.Fatalf("json: %v\n%s", err, r.out)
	}

	// No terminal and no --yes: it doesn't guess.
	e.run("apply", "production").want(t, 3, "Apply these changes to production? (no terminal to ask in)", "pass --yes")
	e.tty, e.stdin = true, "n\n"
	e.run("apply", "production").want(t, 1)
	if e.host.Packages["nginx"] != "" {
		t.Fatal("applied after a no")
	}
	e.stdin = "y\n"
	e.run("apply", "production").want(t, 0, "Apply these changes to production? [y/N]", "Applied production: generation 1 on 203.0.113.10.")
	if e.host.Packages["nginx"] == "" || e.host.Packages["php8.4-fpm"] == "" {
		t.Error("not applied")
	}
	e.tty = false
	e.run("plan", "production", "--exit-code").want(t, 0, "No changes: servers match trellis.yml.")
	e.run("apply", "production").want(t, 0, "No changes")
}

// git runs git in dir.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestDeployAndRollback(t *testing.T) {
	e := newEnv(t, "minimal")
	site := filepath.Dir(e.dir)
	write := func(p, s string, mode os.FileMode) {
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(site, "composer.json"), "{}", 0o644)
	write(filepath.Join(site, "composer.lock"), "{}", 0o644)
	git(t, site, "init", "-q", "-b", "main")
	git(t, site, "add", ".")
	git(t, site, "commit", "-qm", "init")
	// A fake Composer on PATH: the WordPress build runs `composer install`.
	bin := t.TempDir()
	write(filepath.Join(bin, "composer"), "#!/bin/sh\nmkdir -p vendor && echo '<?php' > vendor/autoload.php\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	r := e.run("deploy", "production")
	r.want(t, 0, "Deploying example.com to production\n  main ", `"init"`, "the clone has no git remote",
		"✓ Build       3 files", "✓ Release     switched to 20261201120000-", "kept 5 releases",
		"✓ Deployed example.com to production", "https://example.com", "Undo: trellis rollback production")
	if len(e.host.Commands("tar -xzf /home/web/.cache/trellis/")) != 1 {
		t.Error("release not unpacked")
	}
	for _, u := range e.ssh.AgentUsers {
		if u != "web" {
			t.Errorf("deploy ran the agent as %s", u)
		}
	}

	// Another deploy says what's new since the one it replaces, and in
	// GitHub Actions adds itself to the job summary.
	first, _ := exec.Command("git", "-C", site, "rev-parse", "--short=7", "HEAD").Output()
	e.host.Outputs = map[string]string{"readlink -- /srv/www/example.com/current": "releases/20261201120000-" + strings.TrimSpace(string(first)) + "\n"}
	write(filepath.Join(site, "index.php"), "<?php\n", 0o644)
	git(t, site, "add", ".")
	git(t, site, "commit", "-qm", "Fix checkout totals")
	summary := filepath.Join(t.TempDir(), "summary.md")
	e.getenv["GITHUB_STEP_SUMMARY"] = summary
	e.run("deploy", "production").want(t, 0, `"Fix checkout totals"`, "1 new commit since the release before (20261201120000-")
	delete(e.getenv, "GITHUB_STEP_SUMMARY")
	b, err := os.ReadFile(summary)
	if err != nil || !strings.Contains(string(b), "### ✓ Deployed example.com to production") ||
		!strings.Contains(string(b), "Fix checkout totals · t") || !strings.Contains(string(b), "- **Undo** `trellis rollback production`") {
		t.Errorf("job summary (%v):\n%s", err, b)
	}

	e.host.Outputs = map[string]string{
		"readlink -- /srv/www/example.com/current": "releases/20261201120000-bbbbbbb\n",
		"ls -1 -- /srv/www/example.com/releases":   "20261130000000-aaaaaaa\n20261201120000-bbbbbbb\n",
	}
	r = e.run("rollback", "production", "--json")
	r.want(t, 0, `"to": "20261130000000-aaaaaaa"`, `"version": 1`)
	if len(e.host.Commands("sudo -n /usr/bin/systemctl reload php8.4-fpm.service")) < 2 {
		t.Error("PHP-FPM not reloaded after the deploy and the rollback")
	}
}

func TestShow(t *testing.T) {
	e := newEnv(t, "minimal")
	r := e.run("show", "production")
	r.want(t, 0, "# node 203.0.113.10", "/etc/nginx/sites/example.com.http.conf", "/etc/nginx/sites-available/example.com.https.conf")
	r = e.run("show", "production", "--json")
	r.want(t, 0, `"version": 1`, `"node": "203.0.113.10"`)
	if strings.Contains(r.out, "DB_PASSWORD='") {
		t.Error("show --json printed secrets")
	}
}

func TestPlanDiffAndApplyExpect(t *testing.T) {
	e := newEnv(t, "minimal")
	// Initial apply so generation 1 exists.
	e.run("apply", "production", "--yes").want(t, 0, "Applied production: generation 1")

	// Drift a non-sensitive config file on the fake host.
	orig := string(e.host.Files["/etc/nginx/nginx.conf"].Data)
	e.host.Files["/etc/nginx/nginx.conf"].Data = []byte(strings.Replace(orig, "worker_processes auto;", "worker_processes 1;", 1))

	// plan --diff prints the unified diff inline.
	r := e.run("plan", "production", "--diff")
	r.want(t, 0, "plan ", "│ -worker_processes 1;", "│ +worker_processes auto;")

	// plan --json exposes plan_hash for two-step workflows.
	jr := e.run("plan", "production", "--json")
	jr.want(t, 0, `"plan_hash":`)
	var parsed struct {
		Environments []struct {
			PlanHash string `json:"plan_hash"`
		} `json:"environments"`
	}
	if err := json.Unmarshal([]byte(jr.out), &parsed); err != nil || len(parsed.Environments) != 1 || parsed.Environments[0].PlanHash == "" {
		t.Fatalf("unexpected plan --json output: %v\n%s", err, jr.out)
	}
	hash := parsed.Environments[0].PlanHash

	// Wrong --expect is rejected with an actionable hint.
	e.run("apply", "production", "--expect", "0000000000000000", "--yes").want(t, 1, "plan changed", "trellis plan production")

	// Matching --expect applies cleanly.
	e.run("apply", "production", "--expect", hash, "--yes").want(t, 0, "Applied production: generation 2")
}

func TestExec(t *testing.T) {
	e := newEnv(t, "minimal")
	e.run("exec", "production", "--", "wp", "plugin", "list", "--status=active")
	last := e.ssh.Calls[len(e.ssh.Calls)-1]
	if !strings.Contains(last, "cd '/srv/www/example.com/current' && runuser -u web -- 'wp' 'plugin' 'list' '--status=active'") {
		t.Errorf("ran %s", last)
	}
}

var _ = bytes.NewBuffer
