package remote

import (
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/roots/trellis-cli/pkg/converge/engine"
	"github.com/roots/trellis-cli/pkg/converge/manifest"
)

func testPlan() *engine.Plan {
	return &engine.Plan{Actions: []engine.Action{
		{Op: engine.OpCreate, Resource: manifest.Resource{Kind: manifest.KindPackage, Name: "nginx", Phase: manifest.PhasePackages, Package: &manifest.Package{Name: "nginx"}}},
		{Op: engine.OpCreate, Resource: manifest.Resource{Kind: manifest.KindPackage, Name: "mariadb-server", Phase: manifest.PhasePackages, Package: &manifest.Package{Name: "mariadb-server"}}},
		{Op: engine.OpCreate, Resource: manifest.Resource{Kind: manifest.KindFile, Name: "/etc/nginx/nginx.conf", Phase: manifest.PhaseFiles, File: &manifest.File{Path: "/etc/nginx/nginx.conf"}}},
		{Op: engine.OpUpdate, Resource: manifest.Resource{Kind: manifest.KindFile, Name: "/etc/nftables.conf", Phase: manifest.PhaseFiles, File: &manifest.File{Path: "/etc/nftables.conf"}}},
		{Op: engine.OpCreate, Resource: manifest.Resource{Kind: manifest.KindDatabase, Name: "example_com_production", Phase: manifest.PhaseData, Database: &manifest.Database{}}},
	}}
}

// fakeClock only moves when a test advances it.
type fakeClock struct{ t time.Time }

func newClock() *fakeClock                   { return &fakeClock{t: time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)} }
func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// run feeds events to pr, advancing clk by a second before each stage
// change and at the end.
func run(pr *progress, clk *fakeClock, events ...engine.Event) {
	for i, e := range events {
		if e.Op == engine.OpStage && i > 0 {
			clk.advance(time.Second)
		}
		pr.event(e)
	}
	clk.advance(time.Second)
}

func stage(name string) engine.Event { return engine.Event{Op: engine.OpStage, Target: name} }

// lastFrame returns the live block as last drawn.
func lastFrame(out string, lines int) []string {
	parts := strings.Split(out, "\r\x1b[2K")
	frame := parts[len(parts)-lines:]
	for i, l := range frame {
		frame[i] = strings.TrimSuffix(strings.TrimSuffix(l, "\x1b[?25h"), "\n")
	}
	return frame
}

var spaces = regexp.MustCompile(` {2,}`)

func squash(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(strings.TrimSpace(spaces.ReplaceAllString(l, "  ")) + "\n")
	}
	return b.String()
}

func TestLiveProgress(t *testing.T) {
	var out strings.Builder
	clk := newClock()
	pr := newProgress(&out, testPlan(), true, false, style(false), clk.now, nil)
	run(pr, clk,
		stage("packages"),
		engine.Event{Op: "fetch", Target: "108 packages (65.1 MB)"},
		engine.Event{Op: "install", Target: "nginx mariadb-server", Message: "daemons start after configuration"},
		stage("files"),
		engine.Event{Op: "create", Target: "/etc/nginx/nginx.conf 0644 root:root"},
		stage("services"), // not in the plan: starting daemons a package install deferred
		engine.Event{Op: "start", Target: "nginx.service", Message: "deferred from package install"},
		engine.Event{Op: "start", Target: "mariadb.service", Message: "deferred from package install"},
		stage("data"),
		engine.Event{Op: "create", Target: "example_com_production"},
	)
	pr.finish(nil)

	if !strings.HasPrefix(out.String(), "\x1b[?25l") || !strings.HasSuffix(out.String(), "\x1b[?25h") {
		t.Errorf("cursor not hidden and restored: %q", out.String())
	}
	got := squash(lastFrame(out.String(), 4))
	want := `✓ Packages  2 installed · 65.1 MB downloaded  1.0s
✓ Files  1 created, 1 updated  1.0s
✓ Services  2 started · nginx, mariadb  1.0s
✓ Databases  1 created · example_com_production  1.0s
`
	if got != want {
		t.Errorf("final frame:\n%s\nwant:\n%s", got, want)
	}
}

func TestLiveProgressFailure(t *testing.T) {
	var out strings.Builder
	clk := newClock()
	pr := newProgress(&out, testPlan(), true, false, style(false), clk.now, nil)
	run(pr, clk,
		stage("packages"),
		engine.Event{Op: "install", Target: "nginx mariadb-server"},
		stage("files"),
		engine.Event{Op: "rollback", Target: "/etc/nginx/nginx.conf"},
	)
	pr.finish(errors.New("nginx -t failed"))

	got := squash(lastFrame(out.String(), 3))
	want := `✓ Packages  2 installed · nginx, mariadb-server  1.0s
✗ Files  restoring /etc/nginx/nginx.conf  1.0s
○ Databases  1 to create · example_com_production
`
	if got != want {
		t.Errorf("final frame:\n%s\nwant:\n%s", got, want)
	}
	// The rollback is printed above the block, so it stays on screen.
	if !strings.Contains(out.String(), "! rollback /etc/nginx/nginx.conf\n") {
		t.Errorf("rollback not shown: %q", out.String())
	}
}

func TestPlainProgress(t *testing.T) {
	var out strings.Builder
	clk := newClock()
	pr := newProgress(&out, testPlan(), false, false, style(false), clk.now, nil)
	// The engine comes back to services: daemons start before databases
	// are created, and reload at the end. Each stage is printed once.
	run(pr, clk,
		stage("packages"),
		engine.Event{Op: "install", Target: "nginx mariadb-server"},
		stage("files"),
		engine.Event{Op: "create", Target: "/etc/nginx/nginx.conf 0644 root:root"},
		engine.Event{Op: "remove", Target: "/etc/nginx/conf.d/default.conf (absent)", Message: "created by package install"},
		stage("services"),
		engine.Event{Op: "start", Target: "nginx.service", Message: "deferred from package install"},
		stage("data"),
		engine.Event{Op: "create", Target: "example_com_production"},
		stage("services"),
		engine.Event{Op: "notify", Target: "ssh.service", Message: "reload"},
	)
	pr.finish(nil)

	// Stages that can't come back print as soon as they're done; services
	// once the run is over.
	want := `✓ Packages  2 installed · nginx, mariadb-server  1.0s
✓ Files  1 created, 1 updated, 1 removed  1.0s
✓ Databases  1 created · example_com_production  1.0s
✓ Services  1 started, 1 reloaded · nginx, ssh  2.0s
`
	if n := pr.extraChanges(); n != 1 {
		t.Errorf("extra changes = %d, want the 1 removal", n)
	}
	if got := squash(strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")); got != want {
		t.Errorf("output:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("escape codes in plain output: %q", out.String())
	}
}

func TestVerboseProgressListsEvents(t *testing.T) {
	var out strings.Builder
	pr := newProgress(&out, testPlan(), true, true, style(false), newClock().now, nil)
	pr.event(stage("files"))
	pr.event(engine.Event{Op: "create", Target: "/etc/nginx/nginx.conf 0644 root:root"})
	pr.finish(nil)
	if !strings.Contains(out.String(), "  create   /etc/nginx/nginx.conf 0644 root:root\n") {
		t.Errorf("verbose output lacks the event:\n%s", out.String())
	}
	if strings.Contains(out.String(), "\x1b[") {
		t.Errorf("verbose output is never live: %q", out.String())
	}
}

func TestActivity(t *testing.T) {
	for _, c := range []struct {
		e    engine.Event
		want string
	}{
		{engine.Event{Op: "fetch", Target: "108 packages (65.1 MB)"}, "downloading 108 packages (65.1 MB)"},
		{engine.Event{Op: "install", Target: "nginx php8.4-fpm"}, "installing 2 packages"},
		{engine.Event{Op: "start", Target: "nginx.service"}, "starting nginx"},
		{engine.Event{Op: "notify", Target: "ssh.service", Message: "reload"}, "reloading ssh"},
		{engine.Event{Op: "notify", Target: "systemd-journald.service", Message: "restart"}, "restarting systemd-journald"},
		{engine.Event{Op: "run", Target: "swapfile: /bin/sh -c set -e\nif [ ! -e /swapfile ]"}, "running swapfile"},
		{engine.Event{Op: "run", Target: "skel:admin: runuser -u admin"}, "running skel:admin"},
		{engine.Event{Op: "run", Target: "apt-get update"}, "running apt-get update"},
		{engine.Event{Op: "create", Target: "/etc/nginx/nginx.conf 0644 root:root"}, "creating /etc/nginx/nginx.conf"},
		{engine.Event{Op: "issue", Target: "example.com"}, "requesting a certificate for example.com"},
	} {
		if got := activity(c.e); got != c.want {
			t.Errorf("activity(%+v) = %q, want %q", c.e, got, c.want)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		12 * time.Millisecond:   "12ms",
		999 * time.Millisecond:  "999ms",
		1500 * time.Millisecond: "1.5s",
		234 * time.Second:       "3m 54s",
		125 * time.Minute:       "2h 05m",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestOSName(t *testing.T) {
	for in, want := range map[string]string{"ubuntu-26.04": "Ubuntu 26.04", "debian-13": "Debian 13", "": ""} {
		if got := osName(in); got != want {
			t.Errorf("osName(%q) = %q, want %q", in, got, want)
		}
	}
}

// The spinner redraws from its own goroutine while events arrive from the
// agent's (run with -race).
func TestAnimatedProgressIsRaceFree(t *testing.T) {
	var out syncBuffer
	pr := newProgress(&out, testPlan(), true, false, style(true), time.Now, nil)
	pr.animate(time.Millisecond)
	for _, e := range []engine.Event{stage("packages"), {Op: "install", Target: "nginx"}, stage("files")} {
		pr.event(e)
		time.Sleep(5 * time.Millisecond)
	}
	pr.finish(nil)
	if !strings.HasSuffix(out.String(), "\x1b[?25h") {
		t.Error("cursor not restored")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Live lines must never wrap: the redraw moves the cursor up one row per line.
func TestLiveProgressFitsTheTerminal(t *testing.T) {
	p := testPlan()
	for _, db := range []string{"example_org_production", "example_net_production", "example_dev_production"} {
		p.Actions = append(p.Actions, engine.Action{Op: engine.OpCreate, Resource: manifest.Resource{
			Kind: manifest.KindDatabase, Name: db, Phase: manifest.PhaseData, Database: &manifest.Database{}}})
	}
	for _, width := range []int{120, 80, 60, 30, 10} {
		var out strings.Builder
		clk := newClock()
		pr := newProgress(&out, p, true, false, style(false), clk.now, func() int { return width })
		run(pr, clk, stage("packages"), engine.Event{Op: "fetch", Target: "108 packages (65.1 MB)"})
		for _, l := range lastFrame(out.String(), len(pr.lines)) {
			if n := len([]rune(l)); n >= width {
				t.Errorf("width %d: %d-column line %q", width, n, l)
			}
		}
		pr.finish(nil)
	}
}

func TestStageSummaries(t *testing.T) {
	file := func(phase manifest.Phase, path, content string) engine.Action {
		return engine.Action{Op: engine.OpCreate, Resource: manifest.Resource{Kind: manifest.KindFile, Name: path, Phase: phase,
			File: &manifest.File{Path: path, Content: content}}}
	}
	exec := func(phase manifest.Phase, name string) engine.Action {
		return engine.Action{Op: engine.OpRun, Resource: manifest.Resource{Kind: manifest.KindExec, Name: name, Phase: phase, Exec: &manifest.Exec{}}}
	}
	p := &engine.Plan{Actions: []engine.Action{
		file(manifest.PhaseRepos, "/etc/apt/sources.list.d/trellis-nginx.sources", ""),
		file(manifest.PhaseRepos, "/etc/apt/keyrings/nginx.asc", ""),
		exec(manifest.PhaseRepos, "timezone"), // on a fresh server too
		file(manifest.PhaseIdentity, "/etc/sysusers.d/trellis.conf", "# Managed by Trellis.\nu admin - \"Trellis admin\" /home/admin /bin/bash\nm admin sudo\nu web -:www-data \"Trellis web\" /home/web /bin/bash\n"),
		file(manifest.PhaseIdentity, "/etc/tmpfiles.d/trellis.conf", ""),
		file(manifest.PhaseFiles, "/etc/nginx/nginx.conf", ""),
		exec(manifest.PhaseFiles, "admin-password"),
	}}
	want := map[string]string{
		"repos":    "1 to add · nginx · timezone",
		"identity": "admin, web",
		"files":    "1 to create, 1 to run · admin-password",
	}
	for _, v := range planStages(p) {
		if got := v.summary(false); got != want[v.key] {
			t.Errorf("%s: %q, want %q", v.key, got, want[v.key])
		}
	}
	// A timezone change runs a command in the repos stage: nothing is added.
	tz := &engine.Plan{Actions: []engine.Action{exec(manifest.PhaseRepos, "timezone")}}
	if got := planStages(tz)[0].summary(true); got != "1 ran · timezone" {
		t.Errorf("timezone-only repos stage: %q", got)
	}
}

// Logs keep every detail: only a live block has to fit the terminal.
func TestPlainProgressIsNotTruncated(t *testing.T) {
	p := &engine.Plan{}
	for _, name := range []string{"admin-password", "skel:admin", "skel:web", "a-very-long-command-name-for-testing"} {
		p.Actions = append(p.Actions, engine.Action{Op: engine.OpRun, Resource: manifest.Resource{
			Kind: manifest.KindExec, Name: name, Phase: manifest.PhaseFiles, Exec: &manifest.Exec{}}})
	}
	var out strings.Builder
	clk := newClock()
	pr := newProgress(&out, p, false, false, style(false), clk.now, nil)
	run(pr, clk, stage("files"))
	pr.finish(nil)
	if !strings.Contains(out.String(), "a-very-long-command-name-for-testing") {
		t.Errorf("detail cut off: %q", out.String())
	}
}
