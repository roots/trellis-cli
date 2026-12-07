package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/ui"
)

func TestFileArea(t *testing.T) {
	for p, want := range map[string][2]string{
		"/etc/nginx/sites/example.com.conf":        {"nginx", "sites/example.com.conf"},
		"/etc/php/8.4/fpm/pool.d/example.com.conf": {"php", "fpm/pool.d/example.com.conf"},
		"/home/web/.ssh/authorized_keys":           {"keys", "web"},
		"/root/.ssh/authorized_keys":               {"keys", "root"},
		"/srv/www/example.com/current/.env":        {"example.com", ".env"},
		"/etc/nftables.conf":                       {"firewall", "nftables.conf"},
		"/etc/letsencrypt/renewal-hooks/deploy/x":  {"certbot", "renewal-hooks/deploy/x"},
		"/etc/msmtprc.d/mailpit":                   {"msmtprc", "mailpit"},
		"/usr/local/bin/wp":                        {"tools", "wp"},
		"/opt/thing/bin":                           {"/opt/thing", "bin"},
	} {
		if a, n := fileArea(p); a != want[0] || n != want[1] {
			t.Errorf("fileArea(%s) = %s %s, want %s %s", p, a, n, want[0], want[1])
		}
	}
}

func file(path string, notify ...manifest.Notify) manifest.Resource {
	return manifest.Resource{Kind: manifest.KindFile, Name: path, File: &manifest.File{Path: path, Mode: "0644"}, Notify: notify}
}

func TestPlanView(t *testing.T) {
	nginx := manifest.Notify{Unit: "nginx.service", Action: manifest.Reload}
	fpm := manifest.Notify{Unit: "php8.4-fpm.service", Action: manifest.Restart}
	maria := manifest.Notify{Unit: "mariadb.service", Action: manifest.Restart}
	p := &engine.Plan{Actions: []engine.Action{
		{Op: engine.OpCreate, Resource: manifest.Resource{Kind: manifest.KindPackage, Name: "php8.4-redis", Package: &manifest.Package{Name: "php8.4-redis"}}},
		{Op: engine.OpUpdate, Resource: file("/etc/nginx/sites/example.com.conf", nginx), Reasons: []string{"content"}},
		{Op: engine.OpUpdate, Resource: file("/etc/php/8.4/fpm/conf.d/90-trellis.ini", fpm, nginx), Reasons: []string{"content", "mode"}},
		{Op: engine.OpPrune, Resource: file("/etc/nginx/sites/old.conf", nginx)},
		// mariadb starts in this run: its config change doesn't restart it.
		{Op: engine.OpCreate, Resource: file("/etc/mysql/mariadb.conf.d/90-trellis.cnf", maria)},
		{Op: engine.OpUpdate, Resource: manifest.Resource{Kind: manifest.KindUnit, Name: "mariadb.service", Unit: &manifest.Unit{Unit: "mariadb.service"}}, Reasons: []string{"enable", "start"}},
		{Op: engine.OpUpdate, Resource: manifest.Resource{Kind: manifest.KindUnit, Name: "nftables.service", Unit: &manifest.Unit{Unit: "nftables.service"}}, Reasons: []string{"enable", "start"}},
		{Op: engine.OpRun, Resource: manifest.Resource{Kind: manifest.KindExec, Name: "timezone", Exec: &manifest.Exec{Command: []string{"timedatectl"}}}},
		{Op: engine.OpRun, Resource: manifest.Resource{Kind: manifest.KindExec, Name: "swapfile", Exec: &manifest.Exec{Command: []string{"sh"}}}},
	}}
	g := planView(p)
	files := g["Files"]
	if len(files) != 4 || files[0] != (planItem{op: "~", area: "nginx", name: "sites/example.com.conf"}) || files[1].note != "mode" || files[2].op != "-" {
		t.Errorf("files %+v", files)
	}
	services := merge(g["Services"])
	if len(services) != 2 || services[0].name != "mariadb, nftables" || services[0].note != "enable, start" ||
		services[1] != (planItem{op: "↻", name: "restarts php8.4-fpm · reloads nginx"}) {
		t.Errorf("services %+v", services)
	}
	if c := merge(g["Commands"]); len(c) != 1 || c[0].name != "timezone, swapfile" {
		t.Errorf("commands %+v", c)
	}
	if got := planSummary(p); got != "1 package · 4 files · 2 services · 2 commands · restarted php8.4-fpm · reloaded nginx" {
		t.Errorf("summary %q", got)
	}
}

func TestPlanViewHidesSecrets(t *testing.T) {
	env := manifest.NewFile("/srv/www/a/shared/.env", "DB_PASSWORD='hunter2'", 0o640, "web", "www-data").AsSensitive()
	p := &engine.Plan{Generation: 3, Actions: []engine.Action{{Op: engine.OpUpdate, Resource: env, Reasons: []string{"content"}}}}
	if out := fmt.Sprintf("%+v %s", planView(p), planSummary(p)); strings.Contains(out, "hunter2") {
		t.Fatalf("the plan view shows a secret: %s", out)
	}
}

func TestEventText(t *testing.T) {
	for _, c := range []struct {
		e    engine.Event
		want string
		n    int
	}{
		{engine.Event{Op: "install", Target: "nginx php8.4-fpm"}, "installing 2 packages", 2},
		{engine.Event{Op: "create", Target: "/etc/nginx/sites/example.com.conf 0644 root:root", Message: "missing"}, "writing nginx sites/example.com.conf", 1},
		{engine.Event{Op: "notify", Target: "php8.4-fpm.service", Message: "restart"}, "restarting php8.4-fpm", 0},
		{engine.Event{Op: "run", Target: "swapfile: /bin/sh -c set -e"}, "running swapfile", 1},
		{engine.Event{Op: "run", Target: "apt-get update"}, "running apt-get", 1},
		{engine.Event{Op: "fetch", Target: "100 packages (71.5 MB)"}, "downloading 100 packages (71.5 MB)", 0},
	} {
		if got := eventText(c.e); got != c.want || actionEvents(c.e) != c.n {
			t.Errorf("%+v: %q (%d), want %q (%d)", c.e, got, actionEvents(c.e), c.want, c.n)
		}
	}
}

func TestWrapJoin(t *testing.T) {
	got := wrapJoin([]string{"apt 8", "systemd 7", "fail2ban 4", "example.com"}, " · ", 22)
	if len(got) != 3 || got[0] != "apt 8 · systemd 7 ·" || got[2] != "example.com" {
		t.Errorf("%q", got)
	}
}

func TestPlanViewExtensionGroupsAndDiffRender(t *testing.T) {
	pgDB, _ := manifest.NewExtension("postgres/database", "api_prod", manifest.PhasePost, map[string]string{"name": "api_prod"}, nil)
	pgDB = pgDB.InGroup("database")
	bucket, _ := manifest.NewExtension("minio/bucket", "uploads", manifest.PhasePost, map[string]string{"name": "uploads"}, nil)
	bucket = bucket.InGroup("storage")

	p := &engine.Plan{Actions: []engine.Action{
		{Op: engine.OpCreate, Resource: pgDB},
		{Op: engine.OpCreate, Resource: bucket},
		{
			Op:       engine.OpUpdate,
			Resource: file("/etc/nginx/nginx.conf"),
			Reasons:  []string{"content"},
			Diff:     "--- a/etc/nginx/nginx.conf\n+++ b/etc/nginx/nginx.conf\n@@ -1,2 +1,2 @@\n worker_processes 1;\n-keepalive_timeout 65;\n+keepalive_timeout 300;\n",
		},
	}}
	g := planView(p)
	if len(g["Databases"]) != 1 || g["Databases"][0].area != "postgres" || g["Databases"][0].name != "api_prod" {
		t.Errorf("Databases = %+v", g["Databases"])
	}
	if len(g["Storage"]) != 1 || g["Storage"][0].area != "minio" || g["Storage"][0].name != "uploads" {
		t.Errorf("Storage = %+v", g["Storage"])
	}
	if !strings.Contains(planSummary(p), "1 storage") {
		t.Errorf("planSummary missing extra group: %q", planSummary(p))
	}

	diffLines := renderDiffLines(ui.Theme{Caps: ui.Caps{Unicode: true}}, p.Actions[2].Diff)
	joined := strings.Join(diffLines, "\n")
	if strings.Contains(joined, "--- a/") || !strings.Contains(joined, "│ @@ -1,2 +1,2 @@") ||
		!strings.Contains(joined, "│ -keepalive_timeout 65;") || !strings.Contains(joined, "│ +keepalive_timeout 300;") {
		t.Errorf("unexpected diff rendering:\n%s", joined)
	}
}

func TestPrintErrorShowsWireErrorHint(t *testing.T) {
	ioStreams, _, _, errOut := app.Test()
	f := &app.Factory{IO: ioStreams}
	printError(f, fmt.Errorf("203.0.113.10: %w", agent.NewError(agent.CodePlanChanged, "host changed", "Run plan again.")))
	got := errOut.String()
	if !strings.Contains(got, "Error: 203.0.113.10: host changed") || !strings.Contains(got, "  Run plan again.") {
		t.Errorf("unexpected error output:\n%s", got)
	}
}
