package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func load(t *testing.T, project string) *Config {
	t.Helper()
	c, err := Load(filepath.Join("..", "testdata", "projects", project, FileName))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func resolve(t *testing.T, project, env string) *Environment {
	t.Helper()
	e, err := load(t, project).Resolve(env)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestMinimalDefaults(t *testing.T) {
	e := resolve(t, "minimal", "production")

	if got := e.Server.PHP.Version; got != "8.4" {
		t.Errorf("php version = %q", got)
	}
	if e.Host != "203.0.113.10" || e.Port != 22 || !e.LocalDB() || e.ServerName() != "203.0.113.10" {
		t.Fatalf("server = %s:%d local db %v", e.Host, e.Port, e.LocalDB())
	}
	s := e.Sites[0]
	if s.HTTPS.Mode != HTTPSLetsEncrypt || s.Branch != "main" || s.Source != ".." || s.Cache || s.ObjectCache != Off {
		t.Errorf("site defaults not applied: %+v", s)
	}
	if diff := cmp.Diff([]string{"example.com", "www.example.com"}, s.Domains()); diff != "" {
		t.Error(diff)
	}
	if s.DBName() != "example_com_production" || s.DBUser() != "example_com" {
		t.Errorf("db name = %q", s.DBName())
	}
}

func TestDevelopmentNeedsNoHostAndIsSelfSigned(t *testing.T) {
	e := resolve(t, "minimal", "development")
	if e.Host != "" || e.ServerName() != DevelopmentEnv {
		t.Fatalf("host = %q, name = %q", e.Host, e.ServerName())
	}
	if e.Sites[0].HTTPS.Mode != HTTPSSelfSigned {
		t.Errorf("https = %q", e.Sites[0].HTTPS.Mode)
	}
}

// An environment can be declared before its server exists (trellis new
// writes staging and production without hosts).
func TestEnvironmentWithoutHostYet(t *testing.T) {
	c, err := Parse([]byte(`
version: 1
access: { admins: [k] }
sites: { a.com: { domain: a.com } }
environments:
  production: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	e, err := c.Resolve("production")
	if err != nil {
		t.Fatal(err)
	}
	if e.Host != "" || e.ServerName() != "production" {
		t.Errorf("host = %q, name = %q", e.Host, e.ServerName())
	}
}

func TestMergeRule(t *testing.T) {
	prod := resolve(t, "full", "production")
	staging := resolve(t, "full", "staging")

	// Maps deep-merge: env overrides max_children but keeps pm from defaults.
	if prod.Server.PHP.FPM.MaxChildren != 40 || prod.Server.PHP.FPM.PM != "dynamic" {
		t.Errorf("fpm = %+v", prod.Server.PHP.FPM)
	}
	if staging.Server.PHP.FPM.MaxChildren != 20 {
		t.Errorf("staging fpm = %+v", staging.Server.PHP.FPM)
	}
	// Defaults map keys survive.
	if prod.Server.PHP.INI["memory_limit"] != "256M" {
		t.Errorf("ini = %v", prod.Server.PHP.INI)
	}
	// null excludes a site from an environment.
	if len(staging.Sites) != 1 || staging.Sites[0].Name != "example.com" {
		t.Errorf("staging sites = %v", siteNames(staging))
	}
	if len(prod.Sites) != 2 {
		t.Errorf("prod sites = %v", siteNames(prod))
	}
	// Site fields merge with env overrides.
	if staging.Sites[0].Branch != "develop" || !staging.Sites[0].Cache {
		t.Errorf("staging site = %+v", staging.Sites[0])
	}
	// multisite: subdomains.
	shop := prod.Sites[1]
	if !shop.Multisite.Enabled || shop.Multisite.Mode != "subdomains" {
		t.Errorf("multisite = %+v", shop.Multisite)
	}
	// Scalars of any YAML type decode into string maps.
	if prod.Sites[0].PHP.INI["max_execution_time"] != "120" {
		t.Errorf("site ini = %v", prod.Sites[0].PHP.INI)
	}
}

func TestMergeFunction(t *testing.T) {
	base := map[string]any{
		"a": map[string]any{"x": 1, "y": 2},
		"l": []any{1, 2},
		"k": "keep",
		"d": "drop",
	}
	over := map[string]any{
		"a": map[string]any{"y": 3},
		"l": []any{9},
		"d": nil,
	}
	got := merge(base, over)
	want := map[string]any{
		"a": map[string]any{"x": 1, "y": 3},
		"l": []any{9},
		"k": "keep",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Error(diff)
	}
	// Inputs are not mutated.
	if _, ok := base["d"]; !ok {
		t.Error("merge mutated base")
	}
}

func TestExternalDatabase(t *testing.T) {
	ext := resolve(t, "external-db", "production")
	if ext.Database == nil || ext.Database.Port != 3306 || ext.LocalDB() {
		t.Fatalf("database = %+v", ext.Database)
	}
}

func TestStrictUnknownKeys(t *testing.T) {
	_, err := Parse([]byte("version: 1\nsites:\n  a.com:\n    domian: a.com\n"))
	if err == nil || !strings.Contains(err.Error(), "domian") || !strings.Contains(err.Error(), "line 4") {
		t.Fatalf("expected unknown field error with line, got %v", err)
	}
}

func TestValidationErrors(t *testing.T) {
	cases := map[string]struct {
		yaml string
		want []string
	}{
		"missing domain and admins": {
			yaml: `
version: 1
sites: { a.com: { repo: r } }
environments:
  production:
    host: 1.2.3.4
`,
			want: []string{"domain is required", "access.admins"},
		},
		"undefined env site": {
			yaml: `
version: 1
access: { admins: [k] }
sites: { a.com: { repo: r } }
environments:
  production:
    host: 1.2.3.4
    sites: { a.com: { domain: a.com }, b.com: { domain: b.com } }
`,
			want: []string{"b.com: site is not defined"},
		},
		"unsafe site name and unknown time zone": {
			yaml: `
version: 1
access: { admins: [k] }
sites: { "../../etc/evil": { repo: r, domain: a.com } }
environments:
  production:
    host: 1.2.3.4
    server: { timezone: Mars/Olympus }
`,
			want: []string{"site name must be lowercase", `timezone "Mars/Olympus" is not a known time zone`},
		},
		"unsupported os": {
			yaml: `
version: 1
access: { admins: [k] }
sites: { a.com: { repo: r } }
environments:
  production:
    host: 1.2.3.4
    server: { os: debian-12 }
    sites: { a.com: { domain: a.com } }
`,
			want: []string{`os "debian-12" is not supported (supported: ubuntu-24.04, ubuntu-26.04, debian-13)`},
		},
		"duplicate domains and bad values": {
			yaml: `
version: 1
access: { admins: [k] }
sites:
  a.com: { repo: r, object_cache: memcache }
  b.com: { repo: r, https: { certificate: certs/b.pem, key: plain-key } }
environments:
  production:
    host: 1.2.3.4
    server: { php: { version: eight } }
    sites:
      a.com: { domain: a.com }
      b.com: { domain: a.com }
`,
			want: []string{`domain "a.com" is also used by a.com`, "object_cache must be redis, memcached or false", "https.certificate must be file:", "https.key must be secret:", "php.version"},
		},
		"database users cut to the same 32 characters": {
			yaml: `
version: 1
access: { admins: [k] }
sites:
  a-very-long-site-name-for-a-client.com: { repo: r, domain: a.com }
  a-very-long-site-name-for-a-client.org: { repo: r, domain: b.com }
environments:
  production: { host: 1.2.3.4 }
`,
			want: []string{`database user "a_very_long_site_name_for_a_clie" collides with a-very-long-site-name-for-a-client.com; set db.user`},
		},
		"two sites deploying the same code": {
			yaml: `
version: 1
access: { admins: [k] }
sites:
  a.com: { repo: r, domain: a.com }
  b.com: { repo: r, domain: b.com }
  c.com: { repo: r, domain: c.com, source: .., branch: legacy }
environments:
  production: { host: 1.2.3.4 }
`,
			want: []string{"sites.b.com: deploys the same code as a.com (source .., branch main); set source"},
		},
		"per-site fpm": {
			yaml: `
version: 1
access: { admins: [k] }
sites:
  a.com: { repo: r, domain: a.com, php: { fpm: { pm: lazy } } }
environments:
  production: { host: 1.2.3.4 }
`,
			want: []string{"sites.a.com: php.fpm.pm must be"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := Parse([]byte(tc.yaml))
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Resolve("production")
			if err == nil {
				t.Fatal("expected error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error missing %q:\n%v", w, err)
				}
			}
		})
	}
}

// https: accepts true, false, self-signed or the site's own certificate.
func TestHTTPSForms(t *testing.T) {
	for in, want := range map[string]HTTPS{
		"":                   {Mode: HTTPSLetsEncrypt},
		"https: true":        {Mode: HTTPSLetsEncrypt},
		"https: false":       {Mode: HTTPSOff},
		"https: self-signed": {Mode: HTTPSSelfSigned},
		"https: { certificate: file:certs/a.pem, key: secret:certs/a_key }": {Mode: HTTPSCustom, Certificate: "file:certs/a.pem", Key: "secret:certs/a_key"},
	} {
		c, err := Parse([]byte("version: 1\naccess: { admins: [k] }\nsites: { a.com: { repo: r, " + strings.TrimSpace(in+" ") + " } }\nenvironments: { production: { host: 1.2.3.4, sites: { a.com: { domain: a.com } } } }\n"))
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		e, err := c.Resolve("production")
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got := e.Sites[0].HTTPS; got != want {
			t.Errorf("%q: got %+v, want %+v", in, got, want)
		}
	}
	for _, bad := range []string{"https: letsencrypt", "https: none"} {
		if _, err := Parse([]byte("version: 1\nsites: { a.com: { repo: r, " + bad + " } }\n")); err == nil || !strings.Contains(err.Error(), "https must be true, false, self-signed") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func siteNames(e *Environment) []string {
	var n []string
	for _, s := range e.Sites {
		n = append(n, s.Name)
	}
	return n
}

func TestSiteDeploySettings(t *testing.T) {
	c, err := Parse([]byte(`version: 1
sites:
  a.com: { repo: git@github.com:x/a.git, domain: a.com }
  b.com:
    source: ../../b
    repo: git@github.com:x/b.git
    domain: b.com
    deploy: { keep: 2, update_db: false, exclude: ["*.map"] }
access: { admins: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleKey me"] }
environments:
  production:
    host: 203.0.113.10
`))
	if err != nil {
		t.Fatal(err)
	}
	e, err := c.Resolve("production")
	if err != nil {
		t.Fatal(err)
	}
	a, b := e.Sites[0], e.Sites[1]
	if a.Deploy.Keep != 5 || !a.Deploy.UpdatesDB() {
		t.Errorf("defaults: %+v", a.Deploy)
	}
	if b.Deploy.Keep != 2 || b.Deploy.UpdatesDB() || len(b.Deploy.Exclude) != 1 {
		t.Errorf("b.com: %+v", b.Deploy)
	}

	for _, bad := range []string{`deploy: { keep: -1 }`, `deploy: { exclude: ["[oops"] }`, `deploy: { bogus: 1 }`} {
		c, err := Parse([]byte("version: 1\nsites:\n  a.com: { repo: git@github.com:x/a.git, domain: a.com, " + strings.TrimSuffix(strings.TrimPrefix(bad, "deploy: "), "") + " }\naccess: { admins: [\"ssh-ed25519 AAAA me\"] }\nenvironments:\n  production:\n    host: 203.0.113.10\n"))
		if err == nil {
			_, err = c.Resolve("production")
		}
		if err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// A site's php.fpm overrides the server's field by field, and wp_login
// bans are on unless turned off.
func TestPerSiteFPMAndFail2ban(t *testing.T) {
	c, err := Parse([]byte(`
version: 1
access: { admins: [k] }
server:
  php: { fpm: { max_children: 20, max_requests: 300 } }
sites:
  a.com: { repo: r, domain: a.com, php: { fpm: { max_children: 4 } } }
  b.com: { repo: r, domain: b.com, source: ../../b }
environments:
  production: { host: 1.2.3.4 }
  staging:
    host: 1.2.3.5
    server: { fail2ban: { wp_login: false } }
`))
	if err != nil {
		t.Fatal(err)
	}
	e, err := c.Resolve("production")
	if err != nil {
		t.Fatal(err)
	}
	a, b := e.Sites[0].PHP.FPM, e.Sites[1].PHP.FPM
	if a.MaxChildren != 4 || a.MaxRequests != 300 || a.PM != "dynamic" || b.MaxChildren != 20 {
		t.Errorf("fpm: a %+v, b %+v", a, b)
	}
	if !*e.Server.Fail2ban.WPLogin {
		t.Error("wp_login bans are off by default")
	}
	st, err := c.Resolve("staging")
	if err != nil || *st.Server.Fail2ban.WPLogin {
		t.Errorf("wp_login: false ignored: %v", err)
	}
}

// Anything that can be turned off takes false, and only false.
func TestOffIsFalse(t *testing.T) {
	c, err := Parse([]byte(`
version: 1
access: { admins: [k] }
server: { swap: false, auto_updates: false }
sites:
  a.com: { repo: r, domain: a.com, object_cache: false, multisite: subdomains, cache: true }
environments:
  production:
    host: 1.2.3.4
    database: { host: db.internal }
`))
	if err != nil {
		t.Fatal(err)
	}
	e, err := c.Resolve("production")
	if err != nil {
		t.Fatal(err)
	}
	a := e.Sites[0]
	if e.Server.Swap != Off || e.Server.AutoUpdates != UpdatesOff || a.ObjectCache != Off || !a.Cache ||
		a.Multisite.Mode != "subdomains" || !e.Database.UsesTLS() {
		t.Errorf("server %+v, site %+v", e.Server, a)
	}
	for _, bad := range []string{"swap: off", "auto_updates: none", "swap: true"} {
		_, err := Parse([]byte("version: 1\nserver: { " + bad + " }\n"))
		if err == nil || !strings.Contains(err.Error(), "false") {
			t.Errorf("%s: err = %v", bad, err)
		}
	}
}

func TestFirewallAllow(t *testing.T) {
	for in, want := range map[string]Port{
		"41641/udp": {"udp", "41641"}, "8443": {"tcp", "8443"}, "60000-61000/udp": {"udp", "60000-61000"},
	} {
		if got, err := ParsePort(in); err != nil || got != want {
			t.Errorf("%s: %+v %v", in, got, err)
		}
	}
	for _, bad := range []string{"22", "20-30/tcp", "0", "70000", "9-8", "80/sctp", "http"} {
		if _, err := ParsePort(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	if _, err := ParsePort("22/udp"); err != nil {
		t.Errorf("22/udp isn't SSH: %v", err)
	}
}

// trellis.yml is found from anywhere in the site that holds trellis/, and
// in the older layout with the site beside trellis/.
func TestFind(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"site/trellis/trellis.yml", "site/web/app/themes/t/style.css", "old/trellis/trellis.yml", "old/site/composer.json"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for from, want := range map[string]string{
		"site":                  "site/trellis/trellis.yml",
		"site/web/app/themes/t": "site/trellis/trellis.yml",
		"site/trellis":          "site/trellis/trellis.yml",
		"old/site":              "old/trellis/trellis.yml",
	} {
		got, err := Find(filepath.Join(dir, from))
		if err != nil || got != filepath.Join(dir, want) {
			t.Errorf("from %s: %q %v, want %s", from, got, err, want)
		}
	}
	if _, err := Find(t.TempDir()); err == nil || !strings.Contains(err.Error(), "trellis/ directory") {
		t.Errorf("no project: %v", err)
	}
}

func TestSiteTypes(t *testing.T) {
	e := resolve(t, "minimal", "production")
	if got := e.Sites[0].Type; got != TypeWordPress {
		t.Errorf("default type = %q, want %q", got, TypeWordPress)
	}
	c, err := Parse([]byte(`version: 1
sites:
  a.com: { type: rails, domain: a.com }
access: { admins: ["ssh-ed25519 AAAA me"] }
environments:
  production: { host: 203.0.113.10 }
`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Resolve("production")
	if err == nil || !strings.Contains(err.Error(), `type "rails" is not a site type (types: wordpress)`) {
		t.Errorf("unknown type: %v", err)
	}
}

func TestDeployCommands(t *testing.T) {
	parse := func(deploy string) (*Environment, error) {
		c, err := Parse([]byte("version: 1\nsites:\n  a.com:\n    domain: a.com\n    deploy:\n" + deploy +
			"access: { admins: [\"ssh-ed25519 AAAA me\"] }\nenvironments:\n  production: { host: 203.0.113.10 }\n"))
		if err != nil {
			return nil, err
		}
		return c.Resolve("production")
	}
	e, err := parse("      build: npm ci && npm run build\n      release: file:deploy-hooks/release.sh\n")
	if err != nil {
		t.Fatal(err)
	}
	d := e.Sites[0].Deploy
	if d.Build != "npm ci && npm run build" {
		t.Errorf("build = %q", d.Build)
	}
	if f, ok := d.Release.File(); !ok || f != "deploy-hooks/release.sh" {
		t.Errorf("release file = %q %v", f, ok)
	}
	if _, ok := d.Build.File(); ok {
		t.Error("a command is not a file")
	}

	for deploy, want := range map[string]string{
		"      build: |\n        npm ci\n        npm run build\n": "deploy.build must be one line",
		"      after: file:/etc/hook.sh\n":                        "deploy.after file:/etc/hook.sh must be a clean path inside the project",
		"      done: file:../outside.sh\n":                        "deploy.done file:../outside.sh must be a clean path",
		"      release: file:a/../b.sh\n":                         "deploy.release file:a/../b.sh must be a clean path",
	} {
		if _, err := parse(deploy); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", deploy, err, want)
		}
	}
}

func TestPullSettings(t *testing.T) {
	parse := func(pull string) (*Environment, error) {
		c, err := Parse([]byte("version: 1\nsites: { a.com: { domain: a.com, pull: " + pull + " } }\naccess: { admins: [\"ssh-ed25519 AAAA me\"] }\n" +
			"environments: { staging: { host: 203.0.113.10, sites: { a.com: { pull: { after: file:pull/staging.sh } } } } }\n"))
		if err != nil {
			return nil, err
		}
		return c.Resolve("staging")
	}
	// Each environment can add its own to what every copy gets.
	e, err := parse("{ skip: [wp_wc_orders*, wp_sessions], after: wp option update blog_public 0 }")
	if err != nil {
		t.Fatal(err)
	}
	if p := e.Sites[0].Pull; len(p.Skip) != 2 || p.After != "file:pull/staging.sh" {
		t.Errorf("%+v", p)
	}
	for pull, want := range map[string]string{
		"{ skip: ['[wp'] }":   `pull.skip pattern "[wp" is invalid`,
		"{ skip: [''] }":      `pull.skip pattern "" is invalid`,
		"{ anonymize: true }": "field anonymize not found",
	} {
		if _, err := parse(pull); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", pull, err, want)
		}
	}
	e.Sites[0].Pull.After = "file:../out.sh"
	if err := validate(e); err == nil || !strings.Contains(err.Error(), "a.com: pull.after file:../out.sh must be a clean path inside the project") {
		t.Error(err)
	}
}

func TestOpenShortcuts(t *testing.T) {
	base := `
version: 1
access: { admins: [k] }
sites: { a.com: { domain: a.com } }
environments: { production: { host: 1.2.3.4 } }
open:
`
	c, err := Parse([]byte(base + "  analytics: https://analytics.google.com/x\n  shop: /shop/\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Resolve("production"); err != nil {
		t.Fatal(err)
	}
	for entry, want := range map[string]string{
		"admin: /x":               "admin is built in",
		"production: https://x.y": "an environment is called production",
		"a.com: https://x.y":      "names are lowercase",
		"docs: ftp://x.y":         "must be an http(s) URL",
		"docs: example.com":       "must be an http(s) URL",
	} {
		c, err := Parse([]byte(base + "  " + entry + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Resolve("production"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", entry, err, want)
		}
	}
}

// Development catches mail: it doesn't inherit production's relay, only
// sends real mail with a server.mail of its own.
func TestDevelopmentDoesntInheritMail(t *testing.T) {
	yml := `
version: 1
access: { admins: [k] }
server:
  mail: { smtp: smtp.example.com:587, from: wp@example.com }
sites: { a.com: { domain: a.com } }
environments:
  production: { host: 1.2.3.4 }
  development: { sites: { a.com: { domain: a.test } } }
`
	c, err := Parse([]byte(yml))
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := c.Resolve("production"); e.Server.Mail == nil {
		t.Error("production lost its mail")
	}
	if e, _ := c.Resolve("development"); e.Server.Mail != nil {
		t.Errorf("development inherited mail: %+v", e.Server.Mail)
	}
	c, _ = Parse([]byte(strings.Replace(yml, "development: {", "development: { server: { mail: { smtp: sandbox.example.com:2525 } },", 1)))
	if e, err := c.Resolve("development"); err != nil || e.Server.Mail == nil || e.Server.Mail.SMTP != "sandbox.example.com:2525" {
		t.Errorf("development's own mail: %+v %v", e, err)
	}
}

// Log tags are what nginx allows: letters, digits and underscores, at
// most 32 characters, and distinct for distinct sites.
func TestLogTag(t *testing.T) {
	short := Site{Name: "shop.example-store.co.uk"}
	if got := short.LogTag("nginx"); got != "shop_example_store_co_uk_nginx" {
		t.Errorf("tag = %q", got)
	}
	a := Site{Name: "a-very-long-subdomain.of-a-very-long-domain.example.com"}
	b := Site{Name: "a-very-long-subdomain.of-a-very-long-domain.example.org"}
	ta, tb := a.LogTag("nginx"), b.LogTag("nginx")
	if len(ta) > 32 || ta == tb || !regexp.MustCompile(`^[a-z0-9_]+$`).MatchString(ta) || !strings.HasSuffix(ta, "_nginx") {
		t.Errorf("long tags = %q, %q", ta, tb)
	}
}

// Environments come in trellis.yml's order: staging before production.
func TestEnvironmentNames(t *testing.T) {
	c, err := Parse([]byte("version: 1\nenvironments:\n  development: {}\n  staging: &s { host: 1.2.3.4 }\n  production: *s\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.EnvironmentNames(), " "); got != "development staging production" {
		t.Error(got)
	}
}
