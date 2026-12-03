package cli_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOpen(t *testing.T) {
	e := newEnv(t, "minimal")
	yml := filepath.Join(e.dir, "trellis.yml")
	b, _ := os.ReadFile(yml)
	b = append(b, "open:\n  analytics: https://analytics.google.com/p123\n  shop: /shop/\n"...)
	if err := os.WriteFile(yml, b, 0o644); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	e.exec = rec
	for args, want := range map[string]string{
		"":                 "https://example.test/",
		"admin":            "https://example.test/wp/wp-admin/",
		"production":       "https://example.com/",
		"production admin": "https://example.com/wp/wp-admin/",
		"production shop":  "https://example.com/shop/",
		"shop":             "https://example.test/shop/",
		"analytics":        "https://analytics.google.com/p123",
	} {
		r := e.run(append([]string{"open"}, strings.Fields(args)...)...)
		r.want(t, 0, want)
		if got := rec.last(); got != "open "+want {
			t.Errorf("open %s ran %q", args, got)
		}
	}
	e.run("open", "nope").want(t, 1, `there's no "nope" to open`, "site, admin, mail, analytics, shop")
	e.run("open", "mail", "--json").want(t, 0, `"url": "https://mail.example.test/"`)
	e.run("open", "production", "mail").want(t, 1, "production sends real mail")
	e.run("open", "production", "admin", "extra").want(t, 1, "too many arguments: extra")

	// --json prints the URL and opens nothing.
	n := len(rec.argv)
	r := e.run("open", "production", "--json")
	r.want(t, 0, `"url": "https://example.com/"`)
	if len(rec.argv) != n {
		t.Errorf("--json opened %v", rec.argv[n:])
	}
}

// tunnelSSH stands in for ssh -N -L: it listens on the forwarded port,
// accepts one connection (trellis checking the tunnel is up), then closes
// as a server going away would.
type tunnelSSH struct{ argv []string }

func (s *tunnelSSH) Run(_ context.Context, argv []string, _ io.Reader, _, _ io.Writer) error {
	s.argv = argv
	spec := argv[slices.Index(argv, "-L")+1] // 127.0.0.1:3307:/run/mysqld/mysqld.sock
	local := strings.Join(strings.SplitN(spec, ":", 3)[:2], ":")
	l, err := net.Listen("tcp", local)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	c, err := l.Accept()
	if err == nil {
		_ = c.Close()
	}
	return nil
}

func TestDB(t *testing.T) {
	e := newEnv(t, "minimal")
	rec := &recorder{}
	e.exec = rec
	// The prompt: as root, over MariaDB's socket, in the site's database.
	e.run("db", "production").want(t, 0)
	if got := rec.last(); !strings.HasSuffix(got, "root@203.0.113.10 -- cd '/' && 'mariadb' 'example_com_production'") {
		t.Errorf("ran %s", got)
	}
	e.run("db", "production", "nope").want(t, 1, "nope isn't an environment or one of production's sites")
	e.run("db", "production", "--port", "3310").want(t, 1, "--port is for --tunnel")

	// The tunnel: development's database, through a host given with --host.
	ssh := &tunnelSSH{}
	e.exec = ssh
	r := e.run("db", "--tunnel", "--host", "10.0.0.9", "--json")
	r.want(t, 0)
	var tun struct {
		Host, User, Password, Database string
		Port                           int
	}
	if err := json.Unmarshal([]byte(r.out), &tun); err != nil {
		t.Fatalf("%v\n%s", err, r.out)
	}
	if tun.Host != "127.0.0.1" || tun.Port < 3307 || tun.User != "example_com" || tun.Database != "example_com_development" || tun.Password == "" {
		t.Errorf("tunnel = %+v", tun)
	}
	got := strings.Join(ssh.argv, " ")
	for _, want := range []string{"-N", "ControlMaster=no", "ExitOnForwardFailure=yes", "-L 127.0.0.1:", ":/run/mysqld/mysqld.sock root@10.0.0.9"} {
		if !strings.Contains(got, want) {
			t.Errorf("ssh lacks %q: %s", want, got)
		}
	}

	// A port that's taken.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	e.run("db", "--tunnel", "--host", "10.0.0.9", "--port", strings.TrimPrefix(l.Addr().String(), "127.0.0.1:")).want(t, 1, "is in use")
}

func TestDBExternal(t *testing.T) {
	e := newEnv(t, "external-db")
	e.exec = &recorder{}
	r := e.run("db", "production")
	r.want(t, 1, "database is external", "--tunnel")
}
