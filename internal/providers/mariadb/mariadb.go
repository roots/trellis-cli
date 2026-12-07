// Package mariadb implements the optional core/v1 Provider for MariaDB/MySQL
// databases and users (docs/spec/03-apps.md Appendix A.2).
package mariadb

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

const (
	Namespace    = "mariadb"
	KindDatabase = manifest.Kind("mariadb/database")
	KindUser     = manifest.Kind("mariadb/user")
)

// Server identifies a remote MariaDB/MySQL server. Nil uses the local server
// over the unix socket as root.
type Server struct {
	Host     string `json:"host"`
	Port     int    `json:"port,omitempty"`
	User     string `json:"user"`
	Password string `json:"password"`
	TLS      bool   `json:"tls,omitempty"`
}

// DatabaseSpec is the core/v1 spec for mariadb/database.
type DatabaseSpec struct {
	Name      string  `json:"name"`
	Charset   string  `json:"charset,omitempty"`
	Collation string  `json:"collation,omitempty"`
	Server    *Server `json:"server,omitempty"`
}

// UserSpec is the core/v1 spec for mariadb/user.
type UserSpec struct {
	User      string   `json:"user"`
	Host      string   `json:"host"`
	Password  string   `json:"password"`
	Databases []string `json:"databases"`
	Server    *Server  `json:"server,omitempty"`
}

// NewDatabase constructs a mariadb/database extension resource in phase post.
func NewDatabase(name string, server *Server) manifest.Resource {
	spec := DatabaseSpec{
		Name:      name,
		Charset:   "utf8mb4",
		Collation: "utf8mb4_unicode_ci",
		Server:    server,
	}
	var sens []string
	if server != nil {
		sens = []string{"/server/password"}
	}
	r, err := manifest.NewExtension(KindDatabase, resourceName(name, server), manifest.PhasePost, spec, sens)
	if err != nil {
		panic(err)
	}
	return r.InGroup("database")
}

// NewUser constructs a mariadb/user extension resource in phase post.
func NewUser(user, clientHost, password string, databases []string, server *Server) manifest.Resource {
	spec := UserSpec{
		User:      user,
		Host:      clientHost,
		Password:  password,
		Databases: databases,
		Server:    server,
	}
	sens := []string{"/password"}
	if server != nil {
		sens = append(sens, "/server/password")
	}
	r, err := manifest.NewExtension(KindUser, resourceName(user+"@"+clientHost, server), manifest.PhasePost, spec, sens)
	if err != nil {
		panic(err)
	}
	return r.InGroup("database")
}

func resourceName(name string, server *Server) string {
	if server == nil {
		return name
	}
	return server.Host + "/" + name
}

// Ident quotes a SQL identifier safely.
func Ident(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// String quotes a SQL string literal safely.
func String(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\x00", `\0`, "\n", `\n`, "\r", `\r`).Replace(s) + "'"
}

// CreateDatabase returns an idempotent CREATE DATABASE statement.
func CreateDatabase(name, charset, collation string) string {
	if charset == "" {
		charset = "utf8mb4"
	}
	if collation == "" {
		collation = "utf8mb4_unicode_ci"
	}
	return fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s CHARACTER SET %s COLLATE %s;\n",
		Ident(name), charset, collation)
}

// Login builds client arguments and MYSQL_PWD env for server (nil = local socket).
func Login(server *Server) (args, env []string) {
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

// Cmd executes SQL on stdin so passwords never appear in argv.
func Cmd(server *Server, sql string) host.Cmd {
	args, env := Login(server)
	return host.Cmd{
		Argv:  append([]string{"mariadb", "--batch", "--skip-column-names"}, args...),
		Stdin: []byte(sql),
		Env:   env,
	}
}

// Lines splits non-empty trimmed lines from client output.
func Lines(out []byte) []string {
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// Provider implements engine.Provider for mariadb/*.
type Provider struct{}

func NewProvider() *Provider { return &Provider{} }

func (*Provider) Namespace() string { return Namespace }

func (*Provider) OwnedPaths(_ *manifest.Resource) []string { return nil }

func (*Provider) Validate(r *manifest.Resource) error {
	switch r.Kind {
	case KindDatabase:
		var s DatabaseSpec
		if err := r.DecodeSpec(&s); err != nil {
			return err
		}
		if s.Name == "" {
			return fmt.Errorf("database spec.name is required")
		}
		return nil
	case KindUser:
		var s UserSpec
		if err := r.DecodeSpec(&s); err != nil {
			return err
		}
		if s.User == "" || s.Host == "" {
			return fmt.Errorf("user spec.user and spec.host are required")
		}
		return nil
	default:
		return fmt.Errorf("unknown mariadb kind %q", r.Kind)
	}
}

type obsEntry struct {
	exists  bool
	unknown bool
}

const selectSchemasAndUsersSQL = "SELECT CONCAT('db ', SCHEMA_NAME) FROM information_schema.SCHEMATA;\n" +
	"SELECT CONCAT('user ', User, '@', Host) FROM mysql.user;\n"

func (*Provider) Observe(ctx context.Context, h host.Host, resources []manifest.Resource) (map[manifest.ID]any, error) {
	servers := map[string]*Server{}
	for i := range resources {
		r := &resources[i]
		if srv := extractServer(r); srv != nil {
			// Prefer non-redacted server credentials when both desired and
			// previous generation reference the same remote host.
			if cur, ok := servers[srv.Host]; !ok || (cur != nil && manifest.IsRedacted(cur.Password) && !manifest.IsRedacted(srv.Password)) {
				servers[srv.Host] = srv
			}
		} else {
			servers[""] = nil
		}
	}

	dbs := map[string]bool{}
	users := map[string]bool{}
	unknown := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(servers)) {
		srv := servers[key]
		out, err := h.Run(ctx, Cmd(srv, selectSchemasAndUsersSQL))
		if err != nil {
			unknown[key] = true
			continue
		}
		for _, line := range Lines(out) {
			if db, ok := strings.CutPrefix(line, "db "); ok {
				dbs[resourceName(db, srv)] = true
			} else if u, ok := strings.CutPrefix(line, "user "); ok {
				users[resourceName(u, srv)] = true
			}
		}
	}

	out := make(map[manifest.ID]any, len(resources))
	for i := range resources {
		r := &resources[i]
		key := serverKey(extractServer(r))
		if unknown[key] {
			out[r.ID()] = obsEntry{unknown: true}
			continue
		}
		switch r.Kind {
		case KindDatabase:
			out[r.ID()] = obsEntry{exists: dbs[r.Name]}
		case KindUser:
			out[r.ID()] = obsEntry{exists: users[r.Name]}
		}
	}
	return out, nil
}

func (*Provider) Diff(desired *manifest.Resource, observed any, prev *state.Generation) (engine.Op, []string) {
	obs, _ := observed.(obsEntry)
	switch desired.Kind {
	case KindDatabase:
		if obs.unknown || !obs.exists {
			return engine.OpCreate, []string{"missing"}
		}
	case KindUser:
		if obs.unknown || !obs.exists {
			return engine.OpCreate, []string{"missing"}
		}
		if old := prev.Applied(desired.ID()); old == nil || old.Digest() != desired.Digest() {
			return engine.OpUpdate, []string{"password or grants changed"}
		}
	}
	return "", nil
}

func (*Provider) PrunePolicy(prev *manifest.Resource, desired *manifest.Manifest, observed any) engine.PruneDecision {
	switch prev.Kind {
	case KindDatabase:
		return engine.PruneDecision{
			Action:  engine.PruneWarn,
			Message: fmt.Sprintf("database %s is no longer managed; it is kept (drop it manually if intended)", prev.Name),
		}
	case KindUser:
		obs, _ := observed.(obsEntry)
		if !obs.unknown && !obs.exists {
			return engine.PruneDecision{Action: engine.PruneKeep}
		}
		if srv := extractServer(prev); srv != nil {
			if findLiveServer(desired, srv.Host) == nil {
				return engine.PruneDecision{
					Action:  engine.PruneWarn,
					Message: fmt.Sprintf("database user %s is no longer managed but %s has no credentials in the manifest; drop it manually if intended", prev.Name, srv.Host),
				}
			}
		}
		return engine.PruneDecision{Action: engine.PruneDelete}
	}
	return engine.PruneDecision{Action: engine.PruneKeep}
}

func (*Provider) Apply(ctx context.Context, h host.Host, a engine.Action) error {
	switch a.Resource.Kind {
	case KindDatabase:
		var s DatabaseSpec
		if err := a.Resource.DecodeSpec(&s); err != nil {
			return err
		}
		_, err := h.Run(ctx, Cmd(s.Server, CreateDatabase(s.Name, s.Charset, s.Collation)))
		return err
	case KindUser:
		var s UserSpec
		if err := a.Resource.DecodeSpec(&s); err != nil {
			return err
		}
		_, err := h.Run(ctx, Cmd(s.Server, userSQL(s)))
		return err
	default:
		return fmt.Errorf("unsupported mariadb kind %s", a.Resource.Kind)
	}
}

func (*Provider) Prune(ctx context.Context, h host.Host, r manifest.Resource, desired *manifest.Manifest, _ func(string) bool) error {
	if r.Kind != KindUser {
		return nil
	}
	var s UserSpec
	if err := r.DecodeSpec(&s); err != nil {
		return err
	}
	srv := s.Server
	if srv != nil {
		live := findLiveServer(desired, srv.Host)
		if live == nil {
			return fmt.Errorf("cannot prune remote database user %s: no live credentials for %s", r.Name, srv.Host)
		}
		srv = live
	}
	_, err := h.Run(ctx, Cmd(srv, "DROP USER IF EXISTS "+account(s)+";\n"))
	return err
}

func account(u UserSpec) string { return String(u.User) + "@" + String(u.Host) }

func userSQL(u UserSpec) string {
	var b strings.Builder
	acct := account(u)
	pw := String(u.Password)
	fmt.Fprintf(&b, "CREATE USER IF NOT EXISTS %s IDENTIFIED BY %s;\n", acct, pw)
	fmt.Fprintf(&b, "ALTER USER %s IDENTIFIED BY %s;\n", acct, pw)
	for _, db := range u.Databases {
		fmt.Fprintf(&b, "GRANT ALL PRIVILEGES ON %s.* TO %s;\n", Ident(db), acct)
	}
	return b.String()
}

func extractServer(r *manifest.Resource) *Server {
	switch r.Kind {
	case KindDatabase:
		var s DatabaseSpec
		if r.DecodeSpec(&s) == nil {
			return s.Server
		}
	case KindUser:
		var s UserSpec
		if r.DecodeSpec(&s) == nil {
			return s.Server
		}
	}
	return nil
}

func serverKey(s *Server) string {
	if s == nil {
		return ""
	}
	return s.Host
}

func findLiveServer(m *manifest.Manifest, host string) *Server {
	if m == nil {
		return nil
	}
	for i := range m.Resources {
		if srv := extractServer(&m.Resources[i]); srv != nil && srv.Host == host && !manifest.IsRedacted(srv.Password) {
			return srv
		}
	}
	return nil
}
