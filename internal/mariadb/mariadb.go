// Package mariadb builds commands and SQL for the MariaDB client. It's
// pure: what runs them is a host.
package mariadb

import (
	"strconv"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/manifest"
)

// Ident quotes an identifier.
func Ident(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// String quotes a string literal.
func String(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\x00", `\0`, "\n", `\n`, "\r", `\r`).Replace(s) + "'"
}

// CreateDatabase creates a database, if there's none.
func CreateDatabase(name string) string {
	return "CREATE DATABASE IF NOT EXISTS " + Ident(name) + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;\n"
}

// Login is the client options, and the environment, that log in to
// server, or to the local server as root over the unix socket (nil). The
// password is never in argv.
func Login(server *manifest.DBServer) (args, env []string) {
	if server == nil {
		return nil, nil
	}
	port := server.Port
	if port == 0 {
		port = 3306
	}
	args = []string{"--host=" + server.Host, "--port=" + strconv.Itoa(port), "--user=" + server.User}
	if server.TLS {
		args = append(args, "--ssl", "--ssl-verify-server-cert")
	}
	return args, []string{"MYSQL_PWD=" + server.Password}
}

// Cmd runs SQL on server (nil: the local one), on stdin, so passwords
// never appear in argv. Rows are printed one per line, without names.
func Cmd(server *manifest.DBServer, sql string) host.Cmd {
	args, env := Login(server)
	return host.Cmd{Argv: append([]string{"mariadb", "--batch", "--skip-column-names"}, args...), Stdin: []byte(sql), Env: env}
}

// Lines are the non-empty lines of a client's output.
func Lines(out []byte) []string {
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}
