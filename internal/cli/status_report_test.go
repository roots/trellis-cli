package cli_test

import (
	"encoding/base64"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	reportRe = regexp.MustCompile("\x1b\\]7501;([^\x1b]*)\x1b\\\\")
	pairRe   = regexp.MustCompile(`(state|kind|msg)=([^:]*)`)
)

// reported are the statuses in a run's stderr, as "state kind message".
func reported(r run) []string {
	var got []string
	for _, m := range reportRe.FindAllStringSubmatch(r.err, -1) {
		var parts []string
		for _, p := range pairRe.FindAllStringSubmatch(m[1], -1) {
			v := p[2]
			if p[1] == "msg" {
				b, _ := base64.StdEncoding.DecodeString(v)
				v = string(b)
			}
			parts = append(parts, v)
		}
		got = append(got, strings.Join(parts, " "))
	}
	return got
}

// Commands people wait for tell the terminal what they're doing.
func TestReportsStatus(t *testing.T) {
	e, servers := newPullEnv(t)
	servers["staging"].SetTables("example_com_staging", map[string]string{"wp_options": ""})
	e.tty, e.stdin = true, "staging\n"
	r := e.run("pull", "--to", "staging", "--allow-mail")
	r.want(t, 0)
	got := reported(r)
	want := []string{
		"working trellis pull",
		"blocked permission This replaces example.com's database on staging with a copy of production's.",
		"working trellis pull",
		"working Pull: example.com from production to staging",
		"working Pull: update database",
		"working Pull: clear theme roots cache",
		"working Pull: pull.after",
		"working Pull: swap (2 tables)",
		"working Pull: flush the object cache",
	}
	if len(got) != len(want)+1 || !slices.Equal(got[:len(want)], want) || !strings.HasPrefix(got[len(want)], "done Pulled example.com from production to staging: 2 tables") {
		t.Errorf("reported\n%s", strings.Join(got, "\n"))
	}
	if strings.Contains(r.out, "\x1b]") {
		t.Errorf("stdout has reports: %q", r.out)
	}

	last := func(args ...string) string {
		t.Helper()
		got := reported(e.run(args...))
		if len(got) == 0 {
			return ""
		}
		return got[len(got)-1]
	}
	// Answering no isn't a failure, and nothing to come back for.
	e.stdin = "no\n"
	if got := last("pull", "--to", "staging", "--allow-mail"); got != "idle" {
		t.Errorf("cancelled: %q", got)
	}
	e.stdin = ""
	servers["production"].DumpFails = true
	if got := last("pull"); got != "error 203.0.113.3: the dump failed: mariadb-dump: Lost connection" {
		t.Errorf("failed: %q", got)
	}
	servers["production"].DumpFails = false
	if got := last("pull", "--json"); got != "done trellis pull" {
		t.Errorf("--json: %q", got)
	}
	// The database goes to stdout, reports don't.
	r = e.run("db", "export", "production", "--plain")
	if got := reported(r); !strings.HasPrefix(got[len(got)-1], "done Exported example.com from production") || strings.Contains(r.out, "7501") {
		t.Errorf("db export: %q", got)
	}

	// Those that are done at once say nothing, nor do mistakes.
	for _, args := range [][]string{{"check"}, {"show", "production"}, {"plan", "production"}, {"pull", "--help"}, {"apply"}, {"pull", "--nope"}} {
		if got := last(args...); got != "" {
			t.Errorf("%v reported %q", args, got)
		}
	}
	// Nor does anything without a terminal.
	e.tty = false
	if r := e.run("pull"); strings.Contains(r.err+r.out, "\x1b") {
		t.Errorf("without a terminal: %q", r.err)
	}
}

// What apply asks is what the terminal shows.
func TestReportsApply(t *testing.T) {
	e := newEnv(t, "minimal")
	e.tty, e.stdin = true, "n\n"
	got := reported(e.run("apply", "production"))
	if want := []string{"working trellis apply production", "blocked permission Apply these changes to production?", "working trellis apply production", "idle"}; !slices.Equal(got, want) {
		t.Errorf("reported %q", got)
	}
	e.stdin = "y\n"
	got = reported(e.run("apply", "production"))
	if !slices.ContainsFunc(got, func(s string) bool {
		return strings.HasPrefix(s, "working production: ") && strings.HasSuffix(s, " changes to 203.0.113.10")
	}) ||
		!strings.HasPrefix(got[len(got)-1], "done Applied production: generation 1 on ") {
		t.Errorf("reported\n%s", strings.Join(got, "\n"))
	}
	e.stdin = ""
	if got = reported(e.run("apply", "production")); got[len(got)-1] != "done No changes: servers match trellis.yml." {
		t.Errorf("reported %q", got)
	}
}
