// Package postgres implements the optional core/v1 Provider for PostgreSQL
// databases and roles (docs/spec/03-apps.md Appendix A.3).
package postgres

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
	Namespace    = "postgres"
	KindDatabase = manifest.Kind("postgres/database")
	KindRole     = manifest.Kind("postgres/role")
)

// Server identifies a remote PostgreSQL server. Nil connects locally as the
// postgres OS superuser over the unix socket.
type Server struct {
	Host     string `json:"host"`
	Port     int    `json:"port,omitempty"`
	User     string `json:"user"`
	Password string `json:"password"`
	SSLMode  string `json:"sslmode,omitempty"`
}

// DatabaseSpec is the core/v1 spec for postgres/database.
type DatabaseSpec struct {
	Name   string  `json:"name"`
	Owner  string  `json:"owner,omitempty"`
	Server *Server `json:"server,omitempty"`
}

// RoleSpec is the core/v1 spec for postgres/role.
type RoleSpec struct {
	Name      string   `json:"name"`
	Password  string   `json:"password"`
	Databases []string `json:"databases,omitempty"`
	Server    *Server  `json:"server,omitempty"`
}

// NewDatabase constructs a postgres/database extension resource in phase post.
func NewDatabase(name, owner string, server *Server) manifest.Resource {
	spec := DatabaseSpec{Name: name, Owner: owner, Server: server}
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

// NewRole constructs a postgres/role extension resource in phase post.
func NewRole(name, password string, databases []string, server *Server) manifest.Resource {
	spec := RoleSpec{Name: name, Password: password, Databases: databases, Server: server}
	sens := []string{"/password"}
	if server != nil {
		sens = append(sens, "/server/password")
	}
	r, err := manifest.NewExtension(KindRole, resourceName(name, server), manifest.PhasePost, spec, sens)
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

// Ident quotes a PostgreSQL identifier safely.
func Ident(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// Cmd invokes psql on stdin with extra environment variables (including
// PGPASSWORD and optional secret env vars read via psql's \getenv) so secrets
// never appear in argv or a shell.
func Cmd(server *Server, sql string, extraEnv []string) host.Cmd {
	var argv []string
	var env []string
	if server == nil {
		argv = []string{"runuser", "-u", "postgres", "--", "psql", "-X", "-t", "-A", "-v", "ON_ERROR_STOP=1"}
	} else {
		port := server.Port
		if port == 0 {
			port = 5432
		}
		sslmode := server.SSLMode
		if sslmode == "" {
			sslmode = "require"
		}
		argv = []string{
			"psql", "-X", "-t", "-A", "-v", "ON_ERROR_STOP=1",
			"-h", server.Host, "-p", strconv.Itoa(port), "-U", server.User, "-d", "postgres",
		}
		env = append(env, "PGPASSWORD="+server.Password, "PGSSLMODE="+sslmode)
	}
	env = append(env, extraEnv...)
	return host.Cmd{Argv: argv, Stdin: []byte(sql), Env: env}
}

// Provider implements engine.Provider for postgres/*.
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
	case KindRole:
		var s RoleSpec
		if err := r.DecodeSpec(&s); err != nil {
			return err
		}
		if s.Name == "" {
			return fmt.Errorf("role spec.name is required")
		}
		return nil
	default:
		return fmt.Errorf("unknown postgres kind %q", r.Kind)
	}
}

type obsEntry struct {
	exists  bool
	unknown bool
}

const selectDBsAndRolesSQL = "SELECT 'db ' || datname FROM pg_database WHERE NOT datistemplate;\n" +
	"SELECT 'role ' || rolname FROM pg_roles;\n"

func (*Provider) Observe(ctx context.Context, h host.Host, resources []manifest.Resource) (map[manifest.ID]any, error) {
	servers := map[string]*Server{}
	for i := range resources {
		r := &resources[i]
		if srv := extractServer(r); srv != nil {
			if cur, ok := servers[srv.Host]; !ok || (cur != nil && manifest.IsRedacted(cur.Password) && !manifest.IsRedacted(srv.Password)) {
				servers[srv.Host] = srv
			}
		} else {
			servers[""] = nil
		}
	}

	dbs := map[string]bool{}
	roles := map[string]bool{}
	unknown := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(servers)) {
		srv := servers[key]
		out, err := h.Run(ctx, Cmd(srv, selectDBsAndRolesSQL, nil))
		if err != nil {
			unknown[key] = true
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if db, ok := strings.CutPrefix(line, "db "); ok {
				dbs[resourceName(db, srv)] = true
			} else if role, ok := strings.CutPrefix(line, "role "); ok {
				roles[resourceName(role, srv)] = true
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
		case KindRole:
			out[r.ID()] = obsEntry{exists: roles[r.Name]}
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
	case KindRole:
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
			Message: fmt.Sprintf("postgres database %s is no longer managed; it is kept (drop it manually if intended)", prev.Name),
		}
	case KindRole:
		obs, _ := observed.(obsEntry)
		if !obs.unknown && !obs.exists {
			return engine.PruneDecision{Action: engine.PruneKeep}
		}
		if srv := extractServer(prev); srv != nil && findLiveServer(desired, srv.Host) == nil {
			return engine.PruneDecision{
				Action:  engine.PruneWarn,
				Message: fmt.Sprintf("postgres role %s is no longer managed but %s has no credentials in the manifest; drop it manually if intended", prev.Name, srv.Host),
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
		// CREATE DATABASE cannot run inside DO/transaction; use psql \getenv + \gexec.
		ownerClause := ""
		if s.Owner != "" {
			ownerClause = " OWNER " + Ident(s.Owner)
		}
		sql := fmt.Sprintf("\\getenv dbname PG_TARGET_DB\nSELECT 'CREATE DATABASE %s%s' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = :'dbname')\\gexec\n",
			Ident(s.Name), ownerClause)
		_, err := h.Run(ctx, Cmd(s.Server, sql, []string{"PG_TARGET_DB=" + s.Name}))
		return err

	case KindRole:
		var s RoleSpec
		if err := a.Resource.DecodeSpec(&s); err != nil {
			return err
		}
		// Read role name and password from env via \getenv, then quote via :'pw'
		// so passwords never enter argv or shell interpolation.
		var b strings.Builder
		b.WriteString("\\getenv rolename PG_TARGET_ROLE\n")
		fmt.Fprintf(&b, "SELECT 'CREATE ROLE %s LOGIN' WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = :'rolename')\\gexec\n", Ident(s.Name))
		env := []string{"PG_TARGET_ROLE=" + s.Name}
		if s.Password != "" {
			b.WriteString("\\getenv pw PG_TARGET_PASSWORD\n")
			fmt.Fprintf(&b, "ALTER ROLE %s WITH LOGIN PASSWORD :'pw';\n", Ident(s.Name))
			env = append(env, "PG_TARGET_PASSWORD="+s.Password)
		}
		for _, db := range s.Databases {
			fmt.Fprintf(&b, "GRANT ALL PRIVILEGES ON DATABASE %s TO %s;\n", Ident(db), Ident(s.Name))
		}
		_, err := h.Run(ctx, Cmd(s.Server, b.String(), env))
		return err
	}
	return fmt.Errorf("unsupported postgres kind %s", a.Resource.Kind)
}

func (*Provider) Prune(ctx context.Context, h host.Host, r manifest.Resource, desired *manifest.Manifest, _ func(string) bool) error {
	if r.Kind != KindRole {
		return nil
	}
	var s RoleSpec
	if err := r.DecodeSpec(&s); err != nil {
		return err
	}
	srv := s.Server
	if srv != nil {
		live := findLiveServer(desired, srv.Host)
		if live == nil {
			return fmt.Errorf("cannot prune remote postgres role %s: no live credentials for %s", r.Name, srv.Host)
		}
		srv = live
	}
	var b strings.Builder
	for _, db := range s.Databases {
		fmt.Fprintf(&b, "REVOKE ALL PRIVILEGES ON DATABASE %s FROM %s;\n", Ident(db), Ident(s.Name))
	}
	fmt.Fprintf(&b, "DROP ROLE IF EXISTS %s;\n", Ident(s.Name))
	_, err := h.Run(ctx, Cmd(srv, b.String(), nil))
	return err
}

func extractServer(r *manifest.Resource) *Server {
	switch r.Kind {
	case KindDatabase:
		var s DatabaseSpec
		if r.DecodeSpec(&s) == nil {
			return s.Server
		}
	case KindRole:
		var s RoleSpec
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
