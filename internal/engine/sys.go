package engine

import (
	"bufio"
	"bytes"
	"fmt"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/mariadb"
	"github.com/roots/trellis-cli/v2/internal/state"
)

// This file holds the command builders and output parsers for the system
// tools the engine drives (dpkg, apt, systemctl, mariadb, openssl,
// certbot). They are pure, so they are unit tested without a host.

var aptEnv = []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=a"}

func dpkgQueryCmd(names []string) host.Cmd {
	argv := append([]string{"dpkg-query", "-W", "-f", "${Package}\t${Version}\t${db:Status-Abbrev}\n", "--"}, names...)
	return host.Cmd{Argv: argv}
}

// parseDpkg returns installed packages. Lines for packages that are known
// but not installed (status other than "ii") are skipped.
func parseDpkg(out []byte) map[string]string {
	pkgs := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 3 {
			continue
		}
		if strings.HasPrefix(f[2], "ii") || strings.HasPrefix(f[2], "hi") {
			pkgs[f[0]] = f[1]
		}
	}
	return pkgs
}

func aptRemoveCmd(names []string) host.Cmd {
	return host.Cmd{Argv: append([]string{"apt-get", "remove", "-y", "-q", "--"}, names...), Env: aptEnv}
}

var unitProps = "Id,LoadState,ActiveState,UnitFileState"

func systemctlShowCmd(units []string) host.Cmd {
	return host.Cmd{Argv: append([]string{"systemctl", "show", "--property=" + unitProps, "--"}, units...)}
}

// parseSystemctlShow parses `systemctl show` output: one block of
// Key=Value lines per unit, separated by blank lines, in argument order.
func parseSystemctlShow(out []byte) map[string]state.Unit {
	units := map[string]state.Unit{}
	var id string
	var u state.Unit
	flush := func() {
		if id != "" {
			units[id] = u
		}
		id, u = "", state.Unit{}
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "Id":
			id = v
		case "LoadState":
			u.LoadState = v
		case "ActiveState":
			u.ActiveState = v
		case "UnitFileState":
			u.UnitFileState = v
		}
	}
	flush()
	return units
}

func account(u *manifest.DatabaseUser) string {
	return mariadb.String(u.User) + "@" + mariadb.String(u.Host)
}

func userSQL(u *manifest.DatabaseUser) string {
	var b strings.Builder
	acct := account(u)
	pw := mariadb.String(u.Password)
	fmt.Fprintf(&b, "CREATE USER IF NOT EXISTS %s IDENTIFIED BY %s;\n", acct, pw)
	fmt.Fprintf(&b, "ALTER USER %s IDENTIFIED BY %s;\n", acct, pw)
	for _, db := range u.Databases {
		fmt.Fprintf(&b, "GRANT ALL PRIVILEGES ON %s.* TO %s;\n", mariadb.Ident(db), acct)
	}
	return b.String()
}

func dropUserSQL(u *manifest.DatabaseUser) string {
	return "DROP USER IF EXISTS " + account(u) + ";\n"
}

const (
	// selectSchemasAndUsersSQL lists databases and users in one client
	// run (a client start is most of the cost), each row tagged.
	selectSchemasAndUsersSQL = "SELECT CONCAT('db ', SCHEMA_NAME) FROM information_schema.SCHEMATA;\n" +
		"SELECT CONCAT('user ', User, '@', Host) FROM mysql.user;\n"
)

// serverKey groups database resources by the server they live on.
func serverKey(s *manifest.DBServer) string {
	if s == nil {
		return ""
	}
	return s.Host
}

// dbResourceName rebuilds a database resource name from an observed name.
func dbResourceName(s *manifest.DBServer, name string) string {
	if s == nil {
		return name
	}
	return s.Host + "/" + name
}

// letsEncryptLive is where certbot keeps a lineage's current certificate.
func letsEncryptLive(name string) string { return "/etc/letsencrypt/live/" + name + "/fullchain.pem" }

func certbotCmd(name string, c *manifest.Cert) host.Cmd {
	argv := []string{"certbot", "certonly", "--non-interactive", "--agree-tos",
		"--webroot", "--webroot-path", "/srv/www/acme",
		"--cert-name", name, "--keep-until-expiring", "--expand"}
	if c.Email != "" {
		argv = append(argv, "--email", c.Email)
	} else {
		argv = append(argv, "--register-unsafely-without-email")
	}
	for _, d := range c.Domains {
		argv = append(argv, "-d", d)
	}
	return host.Cmd{Argv: argv}
}
