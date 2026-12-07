package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/trellistest"
)

const pullYML = `version: 1
server:
  mail: {smtp: smtp.example.net}
access:
  admins: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGZvb2Jhcl90ZXN0X2tleV9mb3JfdHJlbGxpc190ZXN0cw a"]
sites:
  example.com:
    redirects: [www.example.com]
    pull: {skip: [wp_orders], after: "wp option update blog_public 0"}
environments:
  development:
    host: 203.0.113.1
    sites: {example.com: {domain: example.test, redirects: []}}
  staging:
    host: 203.0.113.2
    sites: {example.com: {domain: staging.example.com, redirects: []}}
  production:
    host: 203.0.113.3
    sites: {example.com: {domain: example.com}}
`

// newPullEnv is a project with three servers, whose sites have content in
// production and development.
func newPullEnv(t *testing.T) (e *env, servers map[string]*trellistest.Fake) {
	t.Helper()
	e = newEnv(t, "minimal")
	writeYML(t, e, pullYML)
	servers = map[string]*trellistest.Fake{}
	e.ssh.Hosts = map[string]*trellistest.Fake{}
	for name, addr := range map[string]string{"development": "203.0.113.1", "staging": "203.0.113.2", "production": "203.0.113.3"} {
		h := trellistest.New()
		h.Files["/srv/www/example.com/current"] = &trellistest.File{}
		h.SetTables("example_com_"+name, nil)
		servers[name], e.ssh.Hosts[addr] = h, h
	}
	servers["production"].SetTables("example_com_production", map[string]string{
		"wp_options": "INSERT INTO `wp_options` VALUES ('https://www.example.com/');",
		"wp_orders":  "INSERT INTO `wp_orders` VALUES ('jane@example.com');",
	})
	servers["development"].SetTables("example_com_development", map[string]string{"wp_options": "INSERT INTO `wp_options` VALUES ('mine');"})
	return e, servers
}

func writeYML(t *testing.T, e *env, yml string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, "trellis.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPull(t *testing.T) {
	e, servers := newPullEnv(t)
	e.run("pull", "--undo").want(t, 1, "nothing to go back to")

	r := e.run("pull")
	r.want(t, 0, "Pulled example.com from production to development: 2 tables, ", "1 URLs changed", "Without the rows of: wp_orders", "Undo: trellis pull --undo\n")
	dev := servers["development"]
	if got := dev.Tables["example_com_development"]; got["wp_options"] != "INSERT INTO `wp_options` VALUES ('https://example.test/');" || got["wp_orders"] != "" {
		t.Errorf("development has %v", got)
	}
	// pull.after ran on the copy, after WordPress's own.
	ran := dev.Commands("unshare")
	if len(ran) != 3 || !strings.HasSuffix(ran[0], "wp core update-db") || !strings.HasSuffix(ran[2], "wp option update blog_public 0") {
		t.Errorf("ran %q", ran)
	}
	// Nothing was written to production.
	for _, c := range servers["production"].Log {
		if !strings.HasPrefix(c, "mariadb --batch") && !strings.HasPrefix(c, "mariadb-dump") && !strings.HasPrefix(c, "zstd") {
			t.Errorf("production ran %s", c)
		}
	}
	if diff := len(servers["production"].Tables); diff != 1 {
		t.Errorf("production's databases: %v", servers["production"].Tables)
	}

	e.run("pull", "--undo").want(t, 0, "has the database from before the last pull or import again")
	if got := dev.Tables["example_com_development"]; got["wp_options"] != "INSERT INTO `wp_options` VALUES ('mine');" || len(got) != 1 {
		t.Errorf("after undoing, development has %v", got)
	}

	r = e.run("pull", "production", "example.com", "--json")
	var j struct {
		Version, Tables, URLs int
		From, To, Site        string
		Skipped               []string
		Undo                  bool
	}
	if err := json.Unmarshal([]byte(r.out), &j); err != nil || j.Version != 1 || j.Tables != 2 || j.URLs != 1 || j.From != "production" || j.To != "development" || !j.Undo || len(j.Skipped) != 1 {
		t.Errorf("%v: %s", err, r.out)
	}
}

func TestPullRefuses(t *testing.T) {
	e, servers := newPullEnv(t)
	e.run("pull", "staging", "--to", "production").want(t, 1, "pull doesn't replace production's database", "trellis db import production")
	e.run("pull", "--to", "production").want(t, 1, "can't be pulled into itself")
	e.run("pull", "nowhere").want(t, 1, `development has no site "nowhere"`)
	e.run("pull", "--to", "nowhere").want(t, 1, `there's no environment "nowhere"`)
	e.run("pull", "staging", "--undo").want(t, 1, "--undo goes back")
	e.run("pull", "production", "example.com", "x").want(t, 1, "too many arguments: x")
	e.run("pull", "staging").want(t, 1, "staging has no database to export")

	servers["staging"].ResetLog()
	servers["staging"].SetTables("example_com_staging", map[string]string{"wp_options": ""})

	// Staging would mail production's customers.
	e.run("pull", "--to", "staging", "--yes").want(t, 1, "staging sends real mail (through smtp.example.net)", "environments.staging.server.mail: null", "--allow-mail")
	// Only who asks for it replaces it.
	e.run("pull", "--to", "staging", "--allow-mail").want(t, 3, "This replaces example.com's database on staging with a copy of production's.", "--yes")
	e.tty, e.stdin = true, "yes\n"
	e.run("pull", "--to", "staging", "--allow-mail").want(t, 1)
	if len(servers["staging"].Log) != 0 {
		t.Errorf("staging ran %q", servers["staging"].Log)
	}
	e.stdin = "staging\n"
	e.run("pull", "--to", "staging", "--allow-mail").want(t, 0, "Undo: trellis pull --undo --to staging")
	if got := servers["staging"].Tables["example_com_staging"]["wp_options"]; got != "INSERT INTO `wp_options` VALUES ('https://staging.example.com/');" {
		t.Errorf("staging has %s", got)
	}
	e.tty, e.stdin = false, ""
	writeYML(t, e, strings.Replace(pullYML, "    host: 203.0.113.2\n", "    host: 203.0.113.2\n    server: {mail: null}\n", 1))
	e.run("pull", "--to", "staging", "--yes").want(t, 0, "Pulled example.com from production to staging")

	// So would a development with a server.mail of its own.
	writeYML(t, e, strings.Replace(pullYML, "    host: 203.0.113.1\n", "    host: 203.0.113.1\n    server: {mail: {smtp: smtp.other.net}}\n", 1))
	e.run("pull").want(t, 1, "development sends real mail (through smtp.other.net)")

	// Undoing there asks too.
	writeYML(t, e, pullYML)
	e.run("pull", "--undo", "--to", "staging").want(t, 3, "This puts back example.com's database on staging")
	e.run("db", "import", "staging", "--undo").want(t, 3, "This puts back example.com's database on staging")
	e.run("pull", "--undo", "--to", "staging", "--yes").want(t, 0, "example.com on staging has the database from before")

	// A multisite can't become a single site.
	writeYML(t, e, strings.Replace(pullYML, "{domain: example.com}", "{domain: example.com, multisite: subdomains}", 1))
	e.run("pull").want(t, 1, "from a multisite (subdomains), and example.com in development is a single site")

	// A table that isn't there: its rows could be in another.
	writeYML(t, e, strings.Replace(pullYML, "wp_orders", "wp_ordres", 1))
	e.run("pull").want(t, 1, `pull.skip: no table matches "wp_ordres"`)

	writeYML(t, e, strings.ReplaceAll(pullYML, "  production:", "  live:"))
	e.run("pull").want(t, 1, "there's no environment production in trellis.yml to pull from", "trellis pull <from>")
	e.run("pull", "live").want(t, 1, "live has no database to export")
}

// When either side fails, the target keeps what it had, and the error is
// the side's that failed.
func TestPullFails(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(servers map[string]*trellistest.Fake)
		want  string
	}{
		"dump fails":  {func(s map[string]*trellistest.Fake) { s["production"].DumpFails = true }, "Error: 203.0.113.3: the dump failed: mariadb-dump: Lost connection"},
		"dump is cut": {func(s map[string]*trellistest.Fake) { s["production"].DumpCut = true }, "the dump is cut off"},
		"import fails": {func(s map[string]*trellistest.Fake) {
			s["development"].Fail["mariadb --sandbox"] = "ERROR 1114: the table is full"
		}, "ERROR 1114"},
		"after fails": {func(s map[string]*trellistest.Fake) {
			s["development"].Fail["unshare"] = "exit status 1"
		}, "pull.after: "},
		"swap fails": {func(s map[string]*trellistest.Fake) { s["development"].RenameFails = "ERROR 1205" }, "was busy"},
	} {
		t.Run(name, func(t *testing.T) {
			e, servers := newPullEnv(t)
			c.setup(servers)
			e.run("pull").want(t, 1, c.want)
			dev := servers["development"]
			if got := dev.Tables["example_com_development"]; len(got) != 1 || got["wp_options"] != "INSERT INTO `wp_options` VALUES ('mine');" {
				t.Errorf("development has %v", got)
			}
			if dev.Databases["example_com_development__incoming"] {
				t.Error("the incoming database is left")
			}
		})
	}
}

func TestDBExportImport(t *testing.T) {
	e, servers := newPullEnv(t)
	plain := e.run("db", "export", "production", "--plain")
	plain.want(t, 0, "✓ Export      2 tables")
	if !strings.HasPrefix(plain.out, `-- Trellis: {"format":1,"site":"example.com","environment":"production"`) || !strings.Contains(plain.out, "jane@example.com") {
		t.Errorf("exported %s", plain.out)
	}
	packed := e.run("db", "export", "production")
	if !bytes.HasPrefix([]byte(packed.out), []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		t.Errorf("exported %q", packed.out)
	}
	e.tty = true
	e.run("db", "export", "production").want(t, 1, "isn't for a terminal")
	e.tty = false
	e.run("db", "export").want(t, 1, "export needs an environment")
	e.run("db", "export", "production", "--json").want(t, 1, "no --json")
	servers["production"].DumpFails = true
	// Compressed, nothing was written yet: there's no partial database to
	// warn about. Plain, its first line was.
	failed := e.run("db", "export", "production")
	failed.want(t, 1, "Lost connection")
	if failed.out != "" || strings.Contains(failed.err, "isn't the whole database") {
		t.Errorf("%q\n%s", failed.out, failed.err)
	}
	e.run("db", "export", "production", "--plain").want(t, 1, "Lost connection", "isn't the whole database")

	file := filepath.Join(t.TempDir(), "db.sql.zst")
	if err := os.WriteFile(file, []byte(packed.out), 0o600); err != nil {
		t.Fatal(err)
	}
	// Into another environment, URLs change; pull's settings don't apply.
	e.run("db", "import", "development", file).want(t, 0, "Imported example.com on development: 2 tables", "1 URLs changed", "Undo: trellis db import development --undo")
	dev := servers["development"]
	if got := dev.Tables["example_com_development"]; got["wp_options"] != "INSERT INTO `wp_options` VALUES ('https://example.test/');" || !strings.Contains(got["wp_orders"], "jane") {
		t.Errorf("development has %v", got)
	}
	for _, c := range dev.Commands("unshare") {
		if strings.Contains(c, "blog_public") {
			t.Errorf("ran pull.after: %s", c)
		}
	}
	e.run("db", "import", "development", "--undo").want(t, 0, "from before the last pull or import")

	// Back into production, as it was.
	e.run("db", "import", "production", file).want(t, 3, "This replaces example.com's database on production.")
	e.tty, e.stdin = true, "production\n"
	r := e.run("db", "import", "production", file)
	r.want(t, 0, "Imported example.com on production: 2 tables")
	if strings.Contains(r.out, "URLs changed") {
		t.Errorf("a restore changed URLs: %s", r.out)
	}
	e.tty = false

	// Another tool's dump, from stdin.
	e.stdin = "CREATE TABLE `wp_options` ();\nINSERT INTO `wp_options` VALUES ('https://old.com/');"
	e.run("db", "import", "development", "-", "--from-domain", "old.com").want(t, 0, "1 URLs changed")
	e.run("db", "import", "development", "example.com", "-").want(t, 0, "the dump doesn't say which domain it's from")
	e.stdin = ""
	e.run("db", "import", "development", "-").want(t, 1, "the dump is empty")
	e.run("db", "import", "development").want(t, 1, "db import needs a file")
	e.run("db", "import", "development", "nope.sql").want(t, 1, "nope.sql: no such file")
}

// An external database: exports log in as the site, and imports need its
// admin.
func TestPullExternalDatabase(t *testing.T) {
	e, servers := newPullEnv(t)
	external := strings.Replace(pullYML, "    host: 203.0.113.3\n", "    host: 203.0.113.3\n    database: {host: db.example.net}\n", 1)
	writeYML(t, e, external)
	e.run("secrets", "init", "production").want(t, 0)
	e.run("pull").want(t, 0)
	dump := servers["production"].Commands("mariadb-dump")
	if len(dump) != 1 || !strings.Contains(dump[0], "--host=db.example.net --port=3306 --user=example_com --ssl") {
		t.Errorf("ran %q", dump)
	}
	e.run("db", "import", "production", "--undo", "--yes").want(t, 1, "production's database is external (db.example.net)", "environments.production.database.admin")
}
