package cli_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/roots/trellis-cli/v2/internal/access"
	"github.com/roots/trellis-cli/v2/internal/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/ops"
	"github.com/roots/trellis-cli/v2/internal/remote/remotetest"
	"github.com/roots/trellis-cli/v2/internal/secrets"
)

// team is a project of scott's, whose SSH key decrypts its secrets.
type team struct {
	*env
	home     string
	yml      string // trellis.yml as it started
	scottKey string
}

const teamYML = `# The team's project.
version: 1

# Who has access.
access:
  admins: [file:keys/scott.pub] # the team

sites:
  example.com:
    branch: main

environments:
  development:
    sites:
      example.com: { domain: example.test }

  # A copy of production.
  staging:
    host: 203.0.113.10
    sites:
      example.com: { domain: staging.example.com }

  production:
    host: 203.0.113.20
    sites:
      example.com: { domain: example.com }
`

func newTeam(t *testing.T, yml string) *team {
	t.Helper()
	e, home := newWorld(t)
	pub, priv := newKeyPair(t, "scott@laptop")
	write(t, filepath.Join(home, ".ssh", "id_ed25519"), string(priv))
	write(t, filepath.Join(home, ".ssh", "id_ed25519.pub"), pub)
	dir := filepath.Join(e.dir, "example.com", "trellis")
	write(t, filepath.Join(dir, "trellis.yml"), yml)
	write(t, filepath.Join(dir, "keys", "scott.pub"), pub+"\n")
	e.dir = dir
	e.host = hosttest.New()
	e.ssh = remotetest.New(e.host, "root", "web")
	tm := &team{env: e, home: home, yml: yml, scottKey: pub}
	for _, env := range []string{"staging", "production"} {
		e.run("secrets", "init", env).want(t, 0)
		e.run("secrets", "set", env, "mail/password", env+"-s3cret").want(t, 0)
	}
	return tm
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// file reads one of the project's files.
func (tm *team) file(name string) string {
	tm.t.Helper()
	return readFile(tm.t, filepath.Join(tm.dir, name))
}

func (tm *team) has(name string) bool {
	_, err := os.Stat(filepath.Join(tm.dir, name))
	return err == nil
}

// as runs f with someone else's SSH key (an OpenSSH private key) or age
// identity as the only key.
func (tm *team) as(key []byte, f func()) {
	tm.t.Helper()
	ssh := filepath.Join(tm.home, ".ssh", "id_ed25519")
	mine, err := os.ReadFile(ssh)
	if err != nil {
		tm.t.Fatal(err)
	}
	write(tm.t, ssh, string(key))
	f()
	write(tm.t, ssh, string(mine))
}

// decrypts checks who can decrypt an environment's secrets.
func (tm *team) decrypts(key []byte, env string, want bool) {
	tm.t.Helper()
	tm.as(key, func() {
		r := tm.run("secrets", "get", env, "mail/password")
		if got := r.code == 0 && strings.TrimSpace(r.out) == env+"-s3cret"; got != want {
			tm.t.Errorf("decrypts %s = %v, want %v: %s%s", env, got, want, r.out, r.err)
		}
	})
}

func TestAccessAddAndRemove(t *testing.T) {
	tm := newTeam(t, teamYML)
	alice, alicePriv := newKeyPair(t, "")
	alice = strings.TrimSpace(alice)
	tm.keys = fakeKeys{"Alice": alice}
	tm.decrypts(alicePriv, "production", false)

	r := tm.run("access", "add", "github:Alice")
	r.want(t, 0, "Added alice (admin, everywhere):", "  + ssh-ed25519 SHA256:", "github:alice",
		"Re-encrypted the secrets of staging and production.", "Servers change with: trellis apply staging production",
		"Commit trellis/secrets/staging.yml.age, trellis/secrets/production.yml.age, trellis/keys/alice.pub and trellis/trellis.yml.")
	// Only the line it's about changes.
	want := strings.Replace(tm.yml, "[file:keys/scott.pub]", "[file:keys/scott.pub, file:keys/alice.pub]", 1)
	if got := tm.file("trellis.yml"); got != want {
		t.Errorf("trellis.yml:\n%s", got)
	}
	if got := tm.file("keys/alice.pub"); got != access.Blob(alice)+" github:alice\n" {
		t.Errorf("key file = %q", got)
	}
	tm.decrypts(alicePriv, "production", true)
	tm.decrypts(alicePriv, "staging", true)
	tm.run("secrets", "get", "production", "mail/password").want(t, 0, "production-s3cret")
	// Servers get the key: root, admin and web.
	if r := tm.run("show", "production", "--content"); strings.Count(r.out, "github:alice") != 3 {
		t.Errorf("show has the key %d times:\n%s", strings.Count(r.out, "github:alice"), r.out)
	}

	// Again: nothing to do, and nothing rewritten.
	before := tm.file("secrets/production.yml.age")
	tm.keys = fakeKeys{"Alice": alice, "alice": alice}
	tm.run("access", "add", "github:alice").want(t, 0, "Nothing to change")
	tm.run("access", "add", "github:Alice").want(t, 0, "Nothing to change: alice has that access already (admin).")
	tm.run("access", "add", alice).want(t, 0, "Nothing to change: alice")
	if tm.file("secrets/production.yml.age") != before {
		t.Error("secrets were re-encrypted for nothing")
	}

	// A new laptop: adding Alice again fetches the keys, and the old one
	// stops working.
	alice2, alice2Priv := newKeyPair(t, "")
	tm.keys = fakeKeys{"Alice": strings.TrimSpace(alice2)}
	tm.run("access", "add", "github:Alice").want(t, 0, "  + ssh-ed25519", "  - ssh-ed25519", "Re-encrypted")
	tm.decrypts(alicePriv, "production", false)
	tm.decrypts(alice2Priv, "production", true)

	r = tm.run("access", "remove", "alice")
	r.want(t, 0, "Removed alice (everywhere).", "They may have seen the secrets of staging and production", "Re-encrypted", "trellis apply staging production")
	if got := tm.file("trellis.yml"); got != tm.yml {
		t.Errorf("trellis.yml isn't as it was:\n%s", got)
	}
	if tm.has("keys/alice.pub") {
		t.Error("keys/alice.pub is still there")
	}
	tm.decrypts(alice2Priv, "production", false)
	tm.run("secrets", "get", "staging", "mail/password").want(t, 0, "staging-s3cret")
	tm.run("access", "remove", "alice").want(t, 1, "nobody called alice has access", "people: scott")
}

// Someone with one environment keeps to it: a new key of theirs doesn't
// give them the others.
func TestAccessOneEnvironment(t *testing.T) {
	tm := newTeam(t, teamYML)
	bob, bobPriv := newKeyPair(t, "bob@desk")
	write(t, filepath.Join(tm.home, "bob.pub"), bob)

	r := tm.run("access", "add", filepath.Join(tm.home, "bob.pub"), "staging")
	r.want(t, 0, "Added bob (admin, staging):", "Re-encrypted the secrets of staging.", "trellis apply staging")
	if !strings.Contains(tm.file("trellis.yml"), "      example.com: { domain: staging.example.com }\n    access:\n      admins: [file:keys/scott.pub, file:keys/bob.pub]\n\n  production:") {
		t.Errorf("trellis.yml:\n%s", tm.file("trellis.yml"))
	}
	tm.decrypts(bobPriv, "staging", true)
	tm.decrypts(bobPriv, "production", false)

	yml := tm.file("trellis.yml")
	tm.run("access", "add", "bob", "staging").want(t, 0, "Nothing to change: bob has that access already (admin).")
	tm.run("access", "add", "bob", "staging", "--role", "deploy").want(t, 0, "Nothing to change")
	if tm.file("trellis.yml") != yml {
		t.Errorf("added bob twice:\n%s", tm.file("trellis.yml"))
	}

	// Another key.
	bob2, bob2Priv := newKeyPair(t, "work")
	tm.run("access", "add", bob2).want(t, 1, "whose key is it?", "--name <name>")
	tm.run("access", "add", bob2, "--name", "bob").want(t, 0, "Added bob (admin, staging):")
	tm.decrypts(bob2Priv, "staging", true)
	tm.decrypts(bob2Priv, "production", false)

	// Adding someone everywhere adds them to staging's own list too.
	carol, carolPriv := newKeyPair(t, "carol@x")
	tm.run("access", "add", carol).want(t, 0, "Added carol (admin, everywhere):")
	tm.decrypts(carolPriv, "staging", true)
	tm.decrypts(carolPriv, "production", true)

	// By name, in another environment: as what they are.
	tm.run("access", "add", "bob", "production").want(t, 0, "bob now has admin access to production.", "Re-encrypted the secrets of production.")
	tm.decrypts(bobPriv, "production", true)

	// One of two keys.
	tm.run("access", "remove", bob2).want(t, 0, "Removed bob (staging, production)", "  - ssh-ed25519")
	tm.decrypts(bob2Priv, "staging", false)
	tm.decrypts(bobPriv, "staging", true)

	// From one environment: the key file stays for the other.
	tm.run("access", "remove", "bob", "production").want(t, 0, "Removed bob (production).", "trellis apply production")
	tm.decrypts(bobPriv, "production", false)
	tm.decrypts(bobPriv, "staging", true)
	if !tm.has("keys/bob.pub") {
		t.Error("removed keys/bob.pub, which staging uses")
	}
	tm.run("access", "remove", "bob").want(t, 0, "Removed bob (staging).")
	if tm.has("keys/bob.pub") {
		t.Error("keys/bob.pub is still there")
	}
	tm.run("access", "add", "github:x", "qa").want(t, 1, `there's no environment "qa"`, "environments: development, staging, production")
}

// Deployers deploy: they get web, not root, and no secrets.
func TestAccessDeploy(t *testing.T) {
	tm := newTeam(t, teamYML)
	ci, ciPriv := newKeyPair(t, "ci@github")
	before := tm.file("secrets/production.yml.age")
	tm.run("access", "add", ci, "--role", "deploy").want(t, 0, "Added ci (deploy, everywhere):", "trellis apply staging production")
	if !strings.Contains(tm.file("trellis.yml"), "  admins: [file:keys/scott.pub] # the team\n  deploy: [file:keys/ci.pub]\n\nsites:") {
		t.Errorf("trellis.yml:\n%s", tm.file("trellis.yml"))
	}
	if tm.file("secrets/production.yml.age") != before {
		t.Error("re-encrypted secrets for a deployer")
	}
	tm.decrypts(ciPriv, "production", false)
	// web has both: admins can always deploy.
	r := tm.run("show", "production", "--content")
	if strings.Count(r.out, "ci@github") != 1 || strings.Count(r.out, "scott@laptop") != 3 {
		t.Errorf("authorized_keys:\n%s", r.out)
	}
	// An admin needs no more to deploy.
	tm.run("access", "add", "scott", "--role", "deploy").want(t, 0, "Nothing to change")
	// Promoted.
	tm.run("access", "add", "ci", "--role", "admin", "staging").want(t, 0, "ci now has admin access to staging.")
	tm.decrypts(ciPriv, "staging", true)
	tm.decrypts(ciPriv, "production", false)
	// Another environment, as what they can do most: not by accident.
	tm.run("access", "add", ci, "--role", "nope").want(t, 1, `there's no role "nope"`, "roles: admin, deploy, secrets")
}

// Keys age can't use: a warning, and an age key fixes it.
func TestAccessAgeKey(t *testing.T) {
	tm := newTeam(t, teamYML)
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub, _ := ssh.NewPublicKey(&priv.PublicKey)
	tm.keys = fakeKeys{"dana": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))}
	tm.run("access", "add", "github:dana").want(t, 0, "warning: dana can't decrypt secrets", "--name dana", "Added dana (admin, everywhere):")
	tm.run("access", "list").want(t, 0, "! can't decrypt secrets with these keys")

	identity, recipient, err := secrets.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	tm.run("access", "add", recipient).want(t, 1, "whose key is it?")
	tm.run("access", "add", recipient+"x", "--name", "dana").want(t, 1, "isn't an age public key")
	r := tm.run("access", "add", recipient, "--name", "dana")
	r.want(t, 0, "Added dana (admin,", "  + age "+recipient, "Re-encrypted the secrets of staging and production.")
	if strings.Contains(r.out, "trellis apply") {
		t.Error("an age key doesn't change servers")
	}
	if strings.Contains(tm.file("trellis.yml"), "recipients") {
		t.Errorf("dana's admin role decrypts already:\n%s", tm.file("trellis.yml"))
	}
	tm.getenvKey(t, identity, func() { tm.decrypts(nil, "production", true) })
	if r := tm.run("show", "production", "--content"); strings.Contains(r.out, "age1") {
		t.Error("an age key is in authorized_keys")
	}

	// Only an age key: it decrypts, and that's all.
	ci, ciPub, _ := secrets.NewIdentity()
	tm.run("access", "add", ciPub, "--name", "ci", "--role", "admin").want(t, 1, "ci only has an age key, which can't log in")
	if tm.has("keys/ci.pub") {
		t.Error("a refused add wrote keys/ci.pub")
	}
	tm.run("access", "add", ciPub, "staging", "--name", "ci").want(t, 0, "Added ci (secrets, staging):")
	if !strings.Contains(tm.file("trellis.yml"), "    access:\n      recipients: [file:keys/ci.pub]\n") {
		t.Errorf("trellis.yml:\n%s", tm.file("trellis.yml"))
	}
	tm.getenvKey(t, ci, func() {
		tm.decrypts(nil, "staging", true)
		tm.decrypts(nil, "production", false)
	})
}

// getenvKey runs f with an age identity in $TRELLIS_AGE_KEY.
func (tm *team) getenvKey(t *testing.T, identity string, f func()) {
	t.Helper()
	if err := os.Setenv("TRELLIS_AGE_KEY", identity); err != nil {
		t.Fatal(err)
	}
	f()
	_ = os.Setenv("TRELLIS_AGE_KEY", "")
}

// Refusals change nothing.
func TestAccessRefusals(t *testing.T) {
	tm := newTeam(t, teamYML)
	snapshot := func() string {
		var b strings.Builder
		_ = filepath.WalkDir(tm.dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b.WriteString(p + "\n" + readFile(t, p))
			}
			return err
		})
		return b.String()
	}
	before := snapshot()
	other, otherPriv := newKeyPair(t, "scott@other")
	tm.keys = fakeKeys{"scott": other}

	// github:scott may not be keys/scott.pub's scott.
	tm.run("access", "add", "github:scott").want(t, 1, "keys/scott.pub is there already, with other keys", "if it's the same person, pass --name scott")
	tm.run("access", "add", other).want(t, 1, "keys/scott.pub is there already")
	tm.run("access", "add", "github:nobody").want(t, 1, "github:nobody: no such user")
	tm.run("access", "add", "zed").want(t, 1, "zed", "github:<user>")
	tm.run("access", "add", other, "--name", "../x").want(t, 1, "--name ../x")
	tm.run("access", "remove", "scott").want(t, 1, "access.admins must list at least one key")
	tm.run("access", "remove", "scott", "production").want(t, 1, "access.admins must list at least one key")
	tm.run("access", "add").want(t, 1, "usage: trellis access add <who> [env]...")

	// Someone who can't decrypt can't re-encrypt.
	new, _ := newKeyPair(t, "new@x")
	tm.as(otherPriv, func() {
		tm.run("access", "add", new).want(t, 1, "staging's secrets need re-encrypting, and you can't decrypt them", "nothing was changed")
	})
	if snapshot() != before {
		t.Error("a refusal changed the project")
	}
	// The same person, then.
	tm.run("access", "add", "github:scott", "--name", "scott").want(t, 0, "Added scott (admin, everywhere)")
	if got := tm.file("keys/scott.pub"); got != tm.scottKey+"\n"+access.Blob(other)+" github:scott\n" {
		t.Errorf("key file = %q", got)
	}

	// Removing yourself asks: you couldn't undo it.
	tm.run("access", "add", new).want(t, 0, "Added new")
	before = snapshot()
	tm.run("access", "remove", "scott").want(t, 3, "You won't be able to decrypt staging and production's secrets after this", "pass --yes")
	if snapshot() != before {
		t.Error("removed without a yes")
	}
	tm.run("access", "remove", "scott", "--yes").want(t, 0, "Removed scott (everywhere).")
	tm.run("secrets", "get", "production", "mail/password").want(t, 1, "someone who can must add one")
}

// Environments with lists of their own, and lists people wrote by hand.
func TestAccessByHand(t *testing.T) {
	tm := newTeam(t, strings.Replace(teamYML, "  admins: [file:keys/scott.pub] # the team\n", `  admins:
    # Always.
    - file:keys/scott.pub # the boss
`, 1)+`    access:
      admins:
        - file:keys/scott.pub
      deploy: []
`)
	alice, alicePriv := newKeyPair(t, "alice@x")
	tm.run("access", "add", alice).want(t, 0, "Added alice (admin, everywhere)")
	yml := tm.file("trellis.yml")
	for _, want := range []string{"    - file:keys/scott.pub # the boss\n    - file:keys/alice.pub\n", "        - file:keys/scott.pub\n        - file:keys/alice.pub\n      deploy: []\n"} {
		if !strings.Contains(yml, want) {
			t.Errorf("trellis.yml lacks %q:\n%s", want, yml)
		}
	}
	tm.decrypts(alicePriv, "production", true)
	tm.run("access", "remove", "alice").want(t, 0)
	if got := tm.file("trellis.yml"); got != tm.yml {
		t.Errorf("trellis.yml isn't as it was:\n%s", got)
	}
}

// trellis.yml takes keys, not GitHub users. access add is the way out, even
// when that leaves no admin.
func TestAccessGitHubUsers(t *testing.T) {
	byHand := strings.Replace(teamYML, "[file:keys/scott.pub]", "[file:keys/scott.pub, github:alice]", 1)
	tm := newTeam(t, teamYML)
	alice, alicePriv := newKeyPair(t, "")
	tm.keys = fakeKeys{"alice": strings.TrimSpace(alice)}

	write(t, filepath.Join(tm.dir, "trellis.yml"), byHand)
	hint := "github:alice: trellis.yml doesn't take GitHub users: remove it there, then run `trellis access add github:alice`"
	tm.run("plan", "production").want(t, 1, hint)
	r := tm.run("check", "production")
	r.want(t, 1, hint)
	if strings.Count(r.out, hint) != 1 {
		t.Errorf("said more than once:\n%s", r.out)
	}
	tm.run("access", "list").want(t, 0, "! "+hint)
	tm.run("access", "add", "github:alice").want(t, 1, hint)
	if tm.has("keys/alice.pub") {
		t.Error("a refused add wrote keys/alice.pub")
	}
	tm.run("access", "remove", "github:alice").want(t, 0, "Removed github:alice")
	if got := tm.file("trellis.yml"); got != teamYML {
		t.Errorf("trellis.yml:\n%s", got)
	}

	// The only admin.
	write(t, filepath.Join(tm.dir, "trellis.yml"), strings.Replace(teamYML, "access:\n  admins: [file:keys/scott.pub] # the team\n\n", "", 1))
	tm.run("plan", "production").want(t, 1, "access.admins must list at least one key")
	tm.run("access", "add", "github:alice").want(t, 3, "You won't be able to decrypt staging and production's secrets")
	tm.run("access", "add", "scott").want(t, 0, "scott now has admin access to development, staging, production.")
	tm.run("access", "add", "github:alice").want(t, 0, "Added alice (admin, everywhere)")
	tm.decrypts(alicePriv, "production", true)
	tm.run("check", "production").want(t, 0, "✓ production")
}

func TestAccessList(t *testing.T) {
	tm := newTeam(t, teamYML)
	ci, _ := newKeyPair(t, "ci@github")
	tm.run("access", "add", ci, "production", "--role", "deploy").want(t, 0)
	r := tm.run("access", "list")
	r.want(t, 0, "scott  admin\n       ssh-ed25519 SHA256:", "scott@laptop", "ci     deploy (production)\n")
	r = tm.run("access", "list", "--json")
	var res struct{ People []ops.Person }
	if err := json.Unmarshal([]byte(r.out), &res); err != nil || len(res.People) != 2 {
		t.Fatalf("%v %s", err, r.out)
	}
	if p := res.People[0]; p.Name != "scott" || !p.Decrypts || len(p.Roles["admin"]) != 3 || len(p.Keys) != 1 {
		t.Errorf("%+v", p)
	}
	if p := res.People[1]; p.Ref != "file:keys/ci.pub" || len(p.Roles["deploy"]) != 1 || len(p.Roles["admin"]) != 0 {
		t.Errorf("%+v", p)
	}
}
