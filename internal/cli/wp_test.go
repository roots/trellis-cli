package cli_test

import (
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
)

// recorder stands in for ssh: it records each command and exits with
// code (a real exit status, as ssh passes on the remote command's).
type recorder struct {
	argv [][]string
	code int
}

func (r *recorder) Run(_ context.Context, argv []string, _ io.Reader, _, _ io.Writer) error {
	r.argv = append(r.argv, argv)
	if r.code != 0 {
		return exec.Command("sh", "-c", "exit "+string(rune('0'+r.code))).Run()
	}
	return nil
}

func (r *recorder) last() string { return strings.Join(r.argv[len(r.argv)-1], " ") }

func TestWP(t *testing.T) {
	e := newEnv(t, "minimal")
	rec := &recorder{}
	e.exec = rec

	// WP-CLI's flags are passed on, not read as trellis's.
	e.run("wp", "production", "plugin", "list", "--status=active").want(t, 0)
	if got := rec.last(); !strings.HasSuffix(got, "root@203.0.113.10 -- cd '/srv/www/example.com/current' && runuser -u web -- 'wp' 'plugin' 'list' '--status=active'") {
		t.Errorf("ran %s", got)
	}
	// The site by name, and -- before a command that starts with a flag.
	e.run("wp", "production", "example.com", "--", "--info").want(t, 0)
	if got := rec.last(); !strings.HasSuffix(got, "runuser -u web -- 'wp' '--info'") {
		t.Errorf("ran %s", got)
	}
	// Without an environment, development: its VM, which isn't running.
	e.run("wp", "plugin", "list").want(t, 1, "trellis up")

	e.run("wp", "production").want(t, 1, "wp needs a WP-CLI command")
	// Not one of production's sites: it's WP-CLI's.
	e.run("wp", "production", "nope.com", "plugin", "list").want(t, 0)
	if got := rec.last(); !strings.Contains(got, "'wp' 'nope.com' 'plugin'") {
		t.Errorf("ran %s", got)
	}

	// WP-CLI's exit status is trellis's, without another error message.
	rec.code = 3
	r := e.run("wp", "production", "plugin", "is-installed", "akismet")
	if r.code != 3 || strings.Contains(r.err, "Error:") {
		t.Errorf("exit %d, stderr %q", r.code, r.err)
	}
}

func TestSSH(t *testing.T) {
	e := newEnv(t, "minimal")
	rec := &recorder{}
	e.exec = rec
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"production"}, "admin@203.0.113.10"},
		{[]string{"production", "--as", "root"}, "root@203.0.113.10"},
		{[]string{"production", "--as", "web"}, "admin@203.0.113.10 -- 'sudo' '-iu' 'web'"},
		{[]string{"production", "--", "df", "-h"}, "admin@203.0.113.10 -- 'df' '-h'"},
		{[]string{"production", "--as", "web", "--", "wp", "cli", "info"}, "admin@203.0.113.10 -- 'sudo' '-iu' 'web' 'wp' 'cli' 'info'"},
	} {
		e.run(append([]string{"ssh"}, c.args...)...).want(t, 0)
		if got := rec.last(); !strings.HasSuffix(got, c.want) {
			t.Errorf("ssh %v ran %s", c.args, got)
		}
	}
	e.run("ssh", "production", "--as", "nobody").want(t, 1, "--as must be admin, web or root")
	e.run("ssh", "nowhere").want(t, 1, `there's no environment "nowhere"`)
}
