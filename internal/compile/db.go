package compile

import (
	"maps"

	"github.com/roots/trellis-cli/v2/internal/compile/keys"
	m "github.com/roots/trellis-cli/v2/internal/core/manifest"
	hostbuilder "github.com/roots/trellis-cli/v2/internal/overlay/builder"
	"github.com/roots/trellis-cli/v2/internal/providers/mariadb"
	"github.com/roots/trellis-cli/v2/internal/templates"
)

const mariadbVersion = "11.8"

func (b *builder) db() {
	b.Repo(hostbuilder.AptRepo{
		Name: "mariadb", URI: "https://mirror.rackspace.com/mariadb/repo/" + mariadbVersion + "/" + b.distro,
		Suite: b.codename, Components: "main",
		KeyFile: "mariadb.asc", KeyData: keys.MariaDB,
		Origin: "MariaDB",
	})
	b.Pkg("mariadb-server", "mariadb-client")

	settings := maps.Clone(b.env.Server.MariaDB)
	if settings == nil {
		settings = map[string]string{}
	}

	b.Add(
		m.NewRootFile("/etc/mysql/mariadb.conf.d/90-trellis.cnf", b.Render("mariadb/server.cnf", map[string]any{
			"BindAddress": "127.0.0.1", "Settings": templates.Sorted(settings),
		}), 0o644, mariadbRestart),
		m.NewUnit("mariadb.service", enabled, true),
	)
	b.siteDatabases(nil, "localhost")
}

func (b *builder) siteDatabases(server *mariadb.Server, clientHost string) {
	for _, s := range b.env.Sites {
		pw := b.Required("sites", s.Name, "db_password")
		b.Add(
			mariadb.NewDatabase(s.DBName(), server),
			mariadb.NewUser(s.DBUser(), clientHost, pw, []string{s.DBName()}, server),
		)
	}
}

func (b *builder) externalDatabases() {
	db := b.env.Database
	if db == nil {
		return
	}
	b.Pkg("mariadb-client")
	if db.Admin == nil {
		b.Warnf("database %s is external without admin credentials; create each site's database and user yourself", db.Host)
		return
	}
	server := &mariadb.Server{
		Host:     db.Host,
		Port:     db.Port,
		User:     db.Admin.User,
		Password: b.Secret(db.Admin.Password, "database.admin.password"),
		TLS:      db.UsesTLS(),
	}
	b.siteDatabases(server, "%")
}
