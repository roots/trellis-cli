package cli_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
)

// journalServer stands in for ssh to a server with a journal and an
// access log: it answers journalctl with JSON entries and the access-log
// script with lines, and records what it ran.
type journalServer struct {
	mu      sync.Mutex
	argv    [][]string
	journal []string // JSON lines
	access  []string
	// follow is what following prints: journal lines, then access lines.
	followJournal, followAccess []string
}

func (s *journalServer) Run(_ context.Context, argv []string, _ io.Reader, stdout, _ io.Writer) error {
	s.mu.Lock()
	s.argv = append(s.argv, argv)
	s.mu.Unlock()
	cmd := argv[len(argv)-1]
	switch {
	case strings.Contains(cmd, "'journalctl'") && strings.Contains(cmd, "'-f'"):
		for _, l := range s.followJournal {
			fmt.Fprintln(stdout, l)
		}
	case strings.Contains(cmd, "'journalctl'"):
		for _, l := range s.journal {
			fmt.Fprintln(stdout, l)
		}
	case strings.Contains(cmd, "#trellis-offset"):
		for _, l := range s.access {
			fmt.Fprintln(stdout, l)
		}
		fmt.Fprintln(stdout, "#trellis-offset 4096")
	case strings.Contains(cmd, "tail $from -F"):
		for _, l := range s.followAccess {
			fmt.Fprintln(stdout, l)
		}
	}
	return nil
}

func (s *journalServer) ran(prefix string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.argv) - 1; i >= 0; i-- { // the latest
		if c := s.argv[i][len(s.argv[i])-1]; strings.Contains(c, prefix) {
			return c
		}
	}
	return ""
}

func entry(sec int, fields map[string]string) string {
	j := map[string]string{"__REALTIME_TIMESTAMP": fmt.Sprint(int64(1764720000+sec) * 1e6), "__CURSOR": fmt.Sprint("c", sec), "PRIORITY": "6"}
	for k, v := range fields {
		j[k] = v
	}
	b, _ := json.Marshal(j)
	return string(b)
}

func accessLine(sec int, status int, path string) string {
	return fmt.Sprintf(`203.0.113.9 - - [02/Dec/2026:23:00:00 +0000] "GET %s HTTP/2.0" %d 512 "-" "curl/8" "-" %d.123`, path, status, 1764720000+sec)
}

func logsServer() *journalServer {
	return &journalServer{
		journal: []string{
			entry(1, map[string]string{"SYSLOG_IDENTIFIER": "example_com_php", "PRIORITY": "4", "MESSAGE": "PHP Warning:  Undefined variable $x"}),
			entry(3, map[string]string{"SYSLOG_IDENTIFIER": "systemd", "UNIT": "wp-cron-example-com.service", "TRELLIS_SITE": "example.com", "MESSAGE": "Finished wp-cron-example-com.service"}),
			entry(4, map[string]string{"SYSLOG_IDENTIFIER": "php-fpm", "PRIORITY": "4", "MESSAGE": "[pool shop.example.com] server reached pm.max_children"}),
			entry(5, map[string]string{"SYSLOG_IDENTIFIER": "php-fpm", "PRIORITY": "4", "MESSAGE": "[pool example.com] server reached pm.max_children"}),
			entry(6, map[string]string{"SYSLOG_IDENTIFIER": "example_com_nginx", "PRIORITY": "3", "MESSAGE": `upstream timed out, server: example.com`}),
		},
		access: []string{accessLine(2, 200, "/"), accessLine(7, 502, "/checkout/")},
	}
}

func TestLogs(t *testing.T) {
	e := newEnv(t, "minimal")
	srv := logsServer()
	e.exec = srv

	// The site's journal entries, labelled, in time order; PHP-FPM's
	// messages about other pools left out.
	r := e.run("logs", "production")
	r.want(t, 0, "php     PHP Warning", "cron    Finished wp-cron", "fpm     [pool example.com]", "nginx   upstream timed out")
	if strings.Contains(r.out, "shop.example.com") || strings.Contains(r.out, "access") {
		t.Errorf("another pool's or requests' lines:\n%s", r.out)
	}
	if i, j := strings.Index(r.out, "PHP Warning"), strings.Index(r.out, "upstream"); i > j {
		t.Errorf("out of order:\n%s", r.out)
	}
	q := srv.ran("'journalctl'")
	for _, want := range []string{"'-n' '100'", "'TRELLIS_SITE=example.com' '+' 'SYSLOG_IDENTIFIER=example_com_nginx' '+' 'SYSLOG_IDENTIFIER=example_com_php' '+' 'SYSLOG_IDENTIFIER=php-fpm'"} {
		if !strings.Contains(q, want) {
			t.Errorf("journalctl lacks %s: %s", want, q)
		}
	}

	// With requests: in the same timeline, and the last -n of all of it.
	r = e.run("logs", "production", "--access", "-n", "3")
	lines := strings.Split(strings.TrimSpace(r.out), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "fpm") || !strings.Contains(lines[1], "nginx") || !strings.Contains(lines[2], "access  ") || !strings.Contains(lines[2], "/checkout/") {
		t.Errorf("merged:\n%s", r.out)
	}
	if strings.Contains(lines[2], ".123") {
		t.Errorf("the $msec field is shown: %s", lines[2])
	}

	// Filters reach the server; levels apply to requests too (5xx is err).
	r = e.run("logs", "production", "--access", "--level", "err", "--grep", "time.?out", "--since", "2h")
	q = srv.ran("'journalctl'")
	for _, want := range []string{"'-p' 'err'", "'--grep' 'time.?out'", "'--since' '-7200s'"} {
		if !strings.Contains(q, want) {
			t.Errorf("journalctl lacks %s: %s", want, q)
		}
	}
	if strings.Contains(r.out, "200 512") {
		t.Errorf("a 200 at --level err:\n%s", r.out)
	}

	// JSON: one object per line.
	r = e.run("logs", "production", "--json")
	var got []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(r.out), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%v: %s", err, l)
		}
		got = append(got, m)
	}
	if len(got) != 4 || got[0]["version"] != float64(1) || got[0]["source"] != "php" || got[0]["level"] != "warning" || got[3]["level"] != "err" {
		t.Errorf("json: %v", got)
	}

	// The whole server: no site matches.
	srv.journal = []string{entry(1, map[string]string{"SYSLOG_IDENTIFIER": "sshd", "MESSAGE": "Accepted publickey for admin"})}
	r = e.run("logs", "production", "--server")
	r.want(t, 0, "sshd    Accepted publickey")
	if q := srv.ran("'journalctl'"); strings.Contains(q, "'TRELLIS_SITE=") || strings.Contains(q, "SYSLOG_IDENTIFIER=") {
		t.Errorf("--server matched a site: %s", q)
	}

	e.run("logs", "production", "--since", "yesterday").want(t, 1, "give a span like 30m")
	e.run("logs", "production", "--level", "loud").want(t, 1, "--level loud: one of emerg")
	e.run("logs", "production", "-n", "0").want(t, 1, "-n must be at least 1")
}

// Following: the history, then the journal from its last cursor and the
// access log from the byte where the history ended.
func TestLogsFollow(t *testing.T) {
	e := newEnv(t, "minimal")
	srv := logsServer()
	srv.followJournal = []string{entry(9, map[string]string{"SYSLOG_IDENTIFIER": "example_com_php", "PRIORITY": "3", "MESSAGE": "PHP Fatal error: boom"})}
	srv.followAccess = []string{accessLine(8, 500, "/boom/")}
	e.exec = srv
	r := e.run("logs", "production", "--access", "-f")
	r.want(t, 0, "PHP Warning", "PHP Fatal error: boom", "/boom/")
	if q := srv.ran("'-f'"); !strings.Contains(q, "'--after-cursor' 'c6'") {
		t.Errorf("didn't follow from the last cursor: %s", q)
	}
	if q := srv.ran("tail $from -F"); !strings.Contains(q, "'4096'") {
		t.Errorf("didn't follow the access log from where its history ended: %s", q)
	}

	// -n 0 -f: only what's new, from the end of the access log.
	srv.argv = nil
	r = e.run("logs", "production", "--access", "-f", "-n", "0")
	if strings.Contains(r.out, "PHP Warning") || !strings.Contains(r.out, "boom") {
		t.Errorf("-n 0 -f:\n%s", r.out)
	}
	if q := srv.ran("'-f'"); !strings.Contains(q, "'-n' '0'") || srv.ran("#trellis-offset") != "" {
		t.Errorf("-n 0 read history: %v", srv.argv)
	}
	if q := srv.ran("tail $from -F"); !strings.Contains(q, "'-2'") {
		t.Errorf("didn't follow from the end of the access log: %s", q)
	}
}
