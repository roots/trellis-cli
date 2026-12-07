package content

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/providers/mariadb"
	"github.com/roots/trellis-cli/v2/internal/rewrite"
	"github.com/roots/trellis-cli/v2/internal/trellistest"
)

func TestRules(t *testing.T) {
	prod := Origin{Type: "wordpress", Domain: "www.example.com", Redirects: []string{"example.com", "*.old.com", "old.com"}}
	dev := Place{Site: "example.com", Environment: "development", Type: "wordpress", Domain: "example.test", Scheme: "https"}
	with := func(o Origin, p Place, mode string) (Origin, Place) {
		o.Multisite, p.Multisite = mode, mode
		return o, p
	}

	r, err := Rules(prod, dev)
	want := rewrite.Rules{Hosts: map[string]string{"www.example.com": "example.test", "example.com": "example.test", "old.com": "example.test"}, Scheme: "https"}
	if diff := cmp.Diff(want, r); err != nil || diff != "" {
		t.Error(err, diff)
	}
	r, _ = Rules(with(prod, dev, "subdirectories"))
	if want.Network = true; cmp.Diff(want, r) != "" {
		t.Error(cmp.Diff(want, r))
	}
	// A network's sites are beside www.
	r, _ = Rules(with(prod, dev, "subdomains"))
	if want.Under = map[string]string{"example.com": "example.test"}; cmp.Diff(want, r) != "" {
		t.Error(cmp.Diff(want, r))
	}
	// Back where it's from, nothing changes: not the redirects either.
	p := dev
	p.Domain = prod.Domain
	if r, err = Rules(prod, p); err != nil || !r.Empty() {
		t.Error(r, err)
	}
	for name, change := range map[string]func(*Origin, *Place){
		"a single site, and example.com in development is a multisite (subdomains)": func(_ *Origin, p *Place) { p.Multisite = "subdomains" },
		"a multisite (subdirectories)":                                              func(o *Origin, p *Place) { o.Multisite, p.Multisite = "subdirectories", "subdomains" },
		"a static site's":                                                           func(o *Origin, _ *Place) { o.Type = "static" },
	} {
		o, p := prod, dev
		change(&o, &p)
		if _, err := Rules(o, p); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNames(t *testing.T) {
	if Incoming("example_com_production") != "example_com_production__incoming" || Previous("a") != "a__previous" {
		t.Error("names changed")
	}
	long := strings.Repeat("a", 64)
	other := strings.Repeat("a", 63) + "b"
	names := []string{Incoming(long), Previous(long), Incoming(other), Previous(other)}
	for i, n := range names {
		if len(n) > 64 || slices.Contains(names[:i], n) {
			t.Errorf("%s: %d characters, or not its own", n, len(n))
		}
	}
}

const live, in, prev = "site_dev", "site_dev__incoming", "site_dev__previous"

var origin = Origin{Site: "example.com", Environment: "production", Type: "wordpress", Domain: "example.com"}

func importing(commands ...release.Command) ImportRequest {
	return ImportRequest{Database: live, Commands: commands, Uses: "print the database", Hide: []string{"web/app/object-cache.php"},
		Flush: []release.Command{{Name: "flush", Argv: []string{"wp", "cache", "flush"}}},
		To:    Place{Site: "example.com", Environment: "development", Type: "wordpress", Domain: "example.test", Scheme: "https"}}
}

// newHost is a server whose site has wp_posts ("ours") and wp_gone, and
// whose production database has wp_posts and wp_new.
func newHost() *trellistest.Fake {
	h := trellistest.New()
	h.Files["/srv/www/example.com/current"] = &trellistest.File{}
	h.SetTables(live, map[string]string{"wp_posts": "INSERT INTO `wp_posts` VALUES ('ours');", "wp_gone": ""})
	h.SetTables("site_prod", map[string]string{
		"wp_posts": "INSERT INTO `wp_posts` VALUES ('https://example.com/a');",
		"wp_new":   "INSERT INTO `wp_new` VALUES ('a:1:{i:0;s:19:\\\"https://example.com\\\";}');",
	})
	return h
}

func export(t *testing.T, h *trellistest.Fake, plain bool) []byte {
	t.Helper()
	var out bytes.Buffer
	if _, err := Export(context.Background(), h, ExportRequest{Database: "site_prod", Origin: origin, Plain: plain}, &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func quiet(string, string) {}

// unchanged checks that the site's database is as newHost made it, and
// nothing of an import is left.
func unchanged(t *testing.T, h *trellistest.Fake) {
	t.Helper()
	if diff := cmp.Diff(newHost().Tables[live], h.Tables[live]); diff != "" {
		t.Errorf("the live database changed: %s", diff)
	}
	for _, db := range []string{in, prev} {
		if h.Databases[db] {
			t.Errorf("%s is left", db)
		}
	}
	if _, ok := h.DBUsers["trellis_import@localhost"]; ok {
		t.Error("the import's user is left")
	}
}

func TestExport(t *testing.T) {
	h := newHost()
	sql := string(export(t, h, true))
	if !strings.HasPrefix(sql, `-- Trellis: {"format":1,"site":"example.com","environment":"production","type":"wordpress","domain":"example.com","bytes":2000}`+"\n/*M!") {
		t.Errorf("export starts %.200q", sql)
	}
	if dump := h.Commands("mariadb-dump"); len(dump) != 1 || !strings.Contains(dump[0], "--single-transaction") || !strings.HasSuffix(dump[0], "-- site_prod") {
		t.Errorf("ran %q", dump)
	}

	var out bytes.Buffer
	r := ExportRequest{Database: "site_prod", Origin: origin, Plain: true, Skip: []string{"wp_n*"}}
	res, err := Export(context.Background(), h, r, &out)
	if err != nil || !slices.Equal(res.Skipped, []string{"wp_new"}) || !strings.Contains(out.String(), "CREATE TABLE `wp_new`") || strings.Contains(out.String(), "INSERT INTO `wp_new`") {
		t.Errorf("%v %+v %s", err, res, out.String())
	}
	// A pattern that matches nothing would leave private rows in.
	r.Skip = []string{"wp_nwe"}
	if _, err := Export(context.Background(), h, r, &out); err == nil || !strings.Contains(err.Error(), `no table matches "wp_nwe"`) {
		t.Error(err)
	}
	r.Skip, r.Database = nil, "nope"
	if _, err := Export(context.Background(), h, r, &out); err == nil || !strings.Contains(err.Error(), "nope is empty") {
		t.Error(err)
	}
	// A dump that fails in the middle is an error, compressed or not.
	h.DumpFails = true
	for _, plain := range []bool{true, false} {
		if _, err := Export(context.Background(), h, ExportRequest{Database: "site_prod", Origin: origin, Plain: plain}, &out); err == nil || !strings.Contains(err.Error(), "Lost connection") {
			t.Error(err)
		}
	}
	// An external database's password stays out of the command line.
	h = newHost()
	_, err = Export(context.Background(), h, ExportRequest{Database: "site_prod", Origin: origin, Server: &mariadb.Server{Host: "db.example.net", User: "site", Password: "hunter2", TLS: true}}, &out)
	if dump := h.Commands("mariadb-dump"); err != nil || len(dump) != 1 || strings.Contains(dump[0], "hunter2") || !strings.Contains(dump[0], "--host=db.example.net --port=3306 --user=site --ssl") {
		t.Errorf("%v: ran %q", err, dump)
	}
}

func TestImport(t *testing.T) {
	h := newHost()
	gz := func(b []byte) []byte {
		var out bytes.Buffer
		w := gzip.NewWriter(&out)
		_, _ = w.Write(b)
		_ = w.Close()
		return out.Bytes()
	}
	plain := export(t, h, true)
	for name, dump := range map[string][]byte{"zstd": export(t, h, false), "gzip": gz(plain), "plain": plain} {
		t.Run(name, func(t *testing.T) {
			h := newHost()
			var steps []string
			res, err := Import(context.Background(), h, importing(release.Command{Name: "update database", Argv: []string{"wp", "core", "update-db"}}), bytes.NewReader(dump),
				func(step, _ string) { steps = append(steps, step) })
			if err != nil {
				t.Fatal(err)
			}
			if res.Tables != 2 || res.URLs != 2 || !res.Undo || res.From.Environment != "production" {
				t.Errorf("%+v", res)
			}
			want := map[string]string{
				"wp_posts": "INSERT INTO `wp_posts` VALUES ('https://example.test/a');",
				"wp_new":   "INSERT INTO `wp_new` VALUES ('a:1:{i:0;s:20:\\\"https://example.test\\\";}');",
			}
			if diff := cmp.Diff(want, h.Tables[live]); diff != "" {
				t.Error(diff)
			}
			// What it replaced is all there, also what the copy doesn't have.
			if diff := cmp.Diff(newHost().Tables[live], h.Tables[prev]); diff != "" {
				t.Error(diff)
			}
			if h.Databases[in] {
				t.Error("the incoming database is left")
			}
			if _, ok := h.DBUsers["trellis_import@localhost"]; ok {
				t.Error("the import's user is left")
			}
			if !slices.Equal(steps, []string{"update database", "swap", "flush"}) {
				t.Errorf("steps %v", steps)
			}
		})
	}
}

// The dump is loaded as a user who can only reach the incoming database,
// and the client runs nothing but SQL.
func TestImportIsConfined(t *testing.T) {
	h := newHost()
	var sql []string
	watch := &sqlWatcher{Fake: h, sql: &sql}
	if _, err := Import(context.Background(), watch, importing(), bytes.NewReader(export(t, h, false)), quiet); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(sql, "\n")
	if !strings.Contains(all, "GRANT ALL PRIVILEGES ON `site\\_dev\\_\\_incoming`.* TO 'trellis_import'@'localhost';") || strings.Count(all, "GRANT") != 1 {
		t.Errorf("SQL:\n%s", all)
	}
	load := h.Commands("mariadb --sandbox --binary-mode")
	if len(load) != 1 || !strings.HasSuffix(load[0], "--user=trellis_import -- "+in) {
		t.Errorf("loaded with %q", load)
	}
	if env := strings.Join(h.Envs[load[0]], " "); !strings.HasPrefix(env, "MYSQL_PWD=") || len(env) < 30 {
		t.Errorf("env %q", env)
	}
}

// sqlWatcher records the SQL a host runs.
type sqlWatcher struct {
	*trellistest.Fake
	sql *[]string
}

func (w *sqlWatcher) Run(ctx context.Context, c host.Cmd) ([]byte, error) {
	if c.Argv[0] == "mariadb" && c.In == nil {
		*w.sql = append(*w.sql, string(c.Stdin))
	}
	return w.Fake.Run(ctx, c)
}

// The site's commands run in its code, as web, on the copy, without its
// object cache.
func TestImportCommands(t *testing.T) {
	h := newHost()
	r := importing(
		release.Command{Name: "update database", Argv: []string{"wp", "core", "update-db"}, Optional: true},
		release.Command{Name: "pull.after", Script: "wp user list"},
	)
	r.Env = []string{"TRELLIS_FROM=production"}
	if _, err := Import(context.Background(), h, r, bytes.NewReader(export(t, h, false)), quiet); err != nil {
		t.Fatal(err)
	}
	ran := h.Commands("unshare")
	if len(ran) != 2 || !strings.Contains(ran[0], `exec runuser -u web -- "$@" sh web/app/object-cache.php -- /bin/sh -c `) ||
		!strings.HasSuffix(ran[0], "sh "+in+" print the database wp core update-db") || !strings.HasSuffix(ran[1], "print the database /bin/sh -ec wp user list") {
		t.Fatalf("ran %q", ran)
	}
	env := h.Envs[ran[1]]
	for _, want := range []string{"DB_NAME=" + in, "DB_USER=trellis_import", "DATABASE_URL=", "TRELLIS_SITE=example.com", "TRELLIS_ENV=development", "TRELLIS_FROM=production"} {
		if !slices.Contains(env, want) {
			t.Errorf("no %s in %v", want, env)
		}
	}
	if flush := h.Commands("runuser"); len(flush) != 1 || flush[0] != "runuser -u web -- wp cache flush" {
		t.Errorf("flushed with %q", flush)
	}

	// An optional one's failure is a warning; the site's own stops it.
	h = newHost()
	h.Fail["unshare --mount --pid --fork --kill-child --mount-proc -- /bin/sh -c "+hide+" sh web/app/object-cache.php -- /bin/sh -c "+check+" sh "+in+" print the database wp core"] = "exit status 1"
	res, err := Import(context.Background(), h, r, bytes.NewReader(export(t, h, false)), quiet)
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "update database: ") {
		t.Errorf("%v %+v", err, res)
	}
	h = newHost()
	dump := export(t, h, false)
	h.Fail["unshare --mount --pid --fork --kill-child --mount-proc -- /bin/sh -c "+hide+" sh web/app/object-cache.php -- /bin/sh -c "+check+" sh "+in+" print the database /bin/sh"] = "exit status 1"
	if _, err := Import(context.Background(), h, r, bytes.NewReader(dump), quiet); err == nil || !strings.Contains(err.Error(), "pull.after: ") {
		t.Error(err)
	}
	unchanged(t, h)

	// No release yet: nothing to run them in.
	h = newHost()
	delete(h.Files, "/srv/www/example.com/current")
	if _, err := Import(context.Background(), h, r, bytes.NewReader(dump), quiet); err == nil || !strings.Contains(err.Error(), "pull.after needs the site's code, and development has no release yet") {
		t.Error(err)
	}
	unchanged(t, h)
	r.Commands = r.Commands[:1]
	if _, err := Import(context.Background(), h, r, bytes.NewReader(dump), quiet); err != nil || len(h.Commands("unshare")) != 0 || len(h.Commands("runuser")) != 0 {
		t.Error(err, h.Commands("unshare"))
	}
}

// An import that fails anywhere leaves the site as it was.
func TestImportFails(t *testing.T) {
	good := export(t, newHost(), true)
	views := func(h *trellistest.Fake) { h.Tables[live]["v"] = "VIEW" }
	for _, c := range []struct {
		name  string
		setup func(*trellistest.Fake)
		dump  []byte
		want  string
	}{
		{"empty", nil, nil, "the dump is empty"},
		{"no tables", nil, []byte("SELECT 1;\n"), "the dump has no tables"},
		{"cut off", nil, good[:len(good)-30], "the dump is cut off"},
		{"another tool's, cut off", nil, []byte("-- MySQL dump 10.13\nCREATE TABLE `a` ();\n"), "the dump is cut off"},
		{"cut off in the first line", nil, good[:40], "the dump is cut off"},
		{"bad SQL", nil, []byte("CREATE TABLE `a` ();\nSYNTAX ERROR"), "ERROR 1064"},
		{"damaged", nil, []byte{0x1f, 0x8b, 0, 0, 0}, "the dump is cut off or damaged"},
		{"a newer trellis's", nil, []byte(headerPrefix + `{"format":2}` + "\n"), "use a newer trellis"},
		{"another type of site", nil, []byte(headerPrefix + `{"format":1,"type":"static","domain":"a.com"}` + "\n"), "a static site's"},
		{"a view in the dump", nil, []byte("CREATE TABLE `v` ();\nVIEW"), "the dump has triggers or views (v)"},
		{"swap fails", func(h *trellistest.Fake) { h.RenameFails = "ERROR 1205 (HY000): Lock wait timeout exceeded" }, good, "was busy for 10 seconds"},
		{"not enough disk", func(h *trellistest.Fake) { h.Outputs = map[string]string{"df ": " Avail\n1000\n"} }, good, "not enough disk"},
		{"not applied yet", func(h *trellistest.Fake) { delete(h.Databases, live); delete(h.Tables, live) }, good, "apply development first"},
		{"a view in the site", views, good, "the database " + live + " has triggers or views (v)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHost()
			if c.setup != nil {
				c.setup(h)
			}
			before := maps.Clone(h.Tables[live])
			_, err := Import(context.Background(), h, importing(), bytes.NewReader(c.dump), quiet)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %s", err, c.want)
			}
			if diff := cmp.Diff(before, h.Tables[live]); diff != "" {
				t.Error(diff)
			}
			if h.Databases[in] {
				t.Error("the incoming database is left")
			}
			if _, ok := h.DBUsers["trellis_import@localhost"]; ok {
				t.Error("the import's user is left")
			}
		})
	}
}

// A connection that's lost isn't the end of the dump.
func TestImportCutByTheConnection(t *testing.T) {
	h := newHost()
	lost := errors.New("connection lost")
	_, err := Import(context.Background(), h, importing(), io.MultiReader(bytes.NewReader([]byte("CREATE TABLE `a` ();\n")), failing{lost}), quiet)
	if !errors.Is(err, lost) {
		t.Error(err)
	}
	unchanged(t, h)

	// Nor is being cancelled while the commands run.
	h = newHost()
	ctx, cancel := context.WithCancel(context.Background())
	_, err = Import(ctx, h, importing(release.Command{Name: "stop", Argv: []string{"true"}}), bytes.NewReader(export(t, h, true)), func(step, _ string) {
		if step == "stop" {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	unchanged(t, h)
}

// Once it's going live, it's finished: half of it would be worse.
func TestImportFinishesTheSwap(t *testing.T) {
	h := newHost()
	ctx, cancel := context.WithCancel(context.Background())
	_, err := Import(ctx, h, importing(), bytes.NewReader(export(t, h, true)), func(step, _ string) {
		if step == SwapStep {
			cancel()
		}
	})
	if err != nil || len(h.Tables[prev]) != 2 || h.Databases[in] || len(h.Commands("runuser")) != 1 {
		t.Errorf("%v: %v", err, h.Tables)
	}
}

type failing struct{ err error }

func (f failing) Read([]byte) (int, error) { return 0, f.err }

func TestImportOtherDumps(t *testing.T) {
	dump := "CREATE TABLE `wp_posts` ();\nINSERT INTO `wp_posts` VALUES ('https://old.com/');"
	for domain, want := range map[string]string{"": "https://old.com/", "old.com": "https://example.test/"} {
		h := newHost()
		r := importing()
		r.Domain = domain
		res, err := Import(context.Background(), h, r, strings.NewReader(dump), quiet)
		if err != nil || res.From != nil || !strings.Contains(h.Tables[live]["wp_posts"], want) {
			t.Errorf("%v %+v %v", err, res, h.Tables[live])
		}
	}
}

// The first import of a new site has nothing to go back to.
func TestImportIntoEmpty(t *testing.T) {
	h := newHost()
	dump := export(t, h, true)
	h.SetTables(live, nil)
	h.SetTables(prev, map[string]string{"older": ""})
	res, err := Import(context.Background(), h, importing(), bytes.NewReader(dump), quiet)
	if err != nil || res.Undo || len(h.Tables[live]) != 2 || h.Databases[prev] {
		t.Errorf("%v %+v", err, res)
	}
}

func TestUndo(t *testing.T) {
	h := newHost()
	undo := func() error {
		_, err := Undo(context.Background(), h, UndoRequest{Database: live, Site: "example.com", Flush: importing().Flush}, quiet)
		return err
	}
	if err := undo(); err == nil || !strings.Contains(err.Error(), "nothing to go back to") {
		t.Error(err)
	}
	if _, err := Import(context.Background(), h, importing(), bytes.NewReader(export(t, h, true)), quiet); err != nil {
		t.Fatal(err)
	}
	pulled := maps.Clone(h.Tables[live])
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(newHost().Tables[live], h.Tables[live]); diff != "" {
		t.Error(diff)
	}
	if h.Databases[in] {
		t.Error("the scratch database is left")
	}
	// And back.
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(pulled, h.Tables[live]); diff != "" {
		t.Error(diff)
	}
	if n := len(h.Commands("runuser -u web -- wp cache flush")); n != 3 {
		t.Errorf("flushed %d times", n)
	}
	h.RenameFails = "ERROR 1205"
	if err := undo(); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Error(err)
	}
	if diff := cmp.Diff(pulled, h.Tables[live]); diff != "" {
		t.Error(diff)
	}
}
