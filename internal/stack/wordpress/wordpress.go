// Package wordpress is the default site type: a Bedrock site served by
// nginx and PHP-FPM, with WP-Cron on a systemd timer and wp-cli.
package wordpress

import (
	"io/fs"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/config"
	m "github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/secrets"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stack/php"
	"github.com/roots/trellis-cli/v2/internal/templates"
)

const defaultWPCLIVersion = "2.12.0"

// saltKeys are the WordPress salts generated per site.
var saltKeys = []string{
	"auth_key", "secure_auth_key", "logged_in_key", "nonce_key",
	"auth_salt", "secure_auth_salt", "logged_in_salt", "nonce_salt",
}

// Stack is the wordpress site type.
type Stack struct{}

func (Stack) Server(b stack.Builder, sites []config.Site) {
	php.Install(b, sites)
	wp := b.Tool("wp-cli", defaultWPCLIVersion)
	b.Add(m.NewDownload("/usr/local/bin/wp", wp.URL, 0o755).WithSHA256(wp.SHA256))
	fail2ban(b, sites)
}

// fail2ban bans IPs that keep failing WordPress logins, and XML-RPC abuse
// when a site allows XML-RPC (nginx refuses it otherwise).
func fail2ban(b stack.Builder, sites []config.Site) {
	xmlrpc := false
	for _, s := range sites {
		xmlrpc = xmlrpc || s.XMLRPC
	}
	b.Add(m.NewRootFile("/etc/fail2ban/jail.d/trellis-wordpress.local",
		b.Render("fail2ban/wordpress.local", map[string]any{"WPLogin": *b.Env().Server.Fail2ban.WPLogin, "XMLRPC": xmlrpc}),
		0o644, stack.Fail2banRestart))
	for _, name := range []string{"wordpress-wp-login", "wordpress-xmlrpc"} {
		b.Add(m.NewRootFile("/etc/fail2ban/filter.d/"+name+".conf", b.Render("fail2ban/"+name+".conf", nil), 0o644, stack.Fail2banRestart))
	}
}

func (Stack) Site(b stack.Builder, s config.Site) {
	env := b.Env()
	root := "/srv/www/" + s.Name
	ssl := s.HTTPS.On()
	certPath, keyPath := stack.CertPaths(s)

	postMax := php.INI(env)["post_max_size"]
	if siteMax, ok := s.PHP.INI["post_max_size"]; ok {
		postMax = siteMax
	}
	nginxData := func(part string) map[string]any {
		return map[string]any{
			"Site":              s,
			"HTTPS":             ssl,
			"SelfSigned":        s.HTTPS.Mode == config.HTTPSSelfSigned,
			"Scheme":            stack.Scheme(s),
			"CertPath":          certPath,
			"KeyPath":           keyPath,
			"FastCGICache":      s.Cache,
			"Subdomains":        s.Multisite.Enabled && s.Multisite.Mode == "subdomains",
			"Development":       env.Name == config.DevelopmentEnv,
			"ClientMaxBodySize": strings.ToLower(postMax),
			"Part":              part,
		}
	}
	// Only web reads .env (PHP-FPM, WP-Cron, deploys); not nginx. Deploys
	// link it from shared/ into each release.
	envFile := m.NewFile(root+"/shared/.env", dotenv(b, s), 0o600, "web", "www-data").AsSensitive()
	if env.Name == config.DevelopmentEnv {
		envFile = m.NewFile(root+"/current/.env", dotenv(b, s), 0o600, "root", "root").AsSensitive()
	}
	if s.HTTPS.Mode == config.HTTPSLetsEncrypt {
		// Single-pass acme/cert: port 80 (ACME webroot) is active in services,
		// while port 443 lives in sites-available and is enabled by acme/cert in post.
		b.Add(
			m.NewRootFile("/etc/nginx/sites/"+s.Name+".http.conf", b.Render("nginx/site.conf", nginxData("http")), 0o644, stack.NginxReload),
			m.NewRootFile("/etc/nginx/sites-available/"+s.Name+".https.conf", b.Render("nginx/site.conf", nginxData("https")), 0o644, stack.NginxReload),
			envFile,
		)
	} else {
		b.Add(m.NewRootFile("/etc/nginx/sites/"+s.Name+".conf", b.Render("nginx/site.conf", nginxData("")), 0o644, stack.NginxReload), envFile)
	}
	php.Pool(b, s)

	// WP-Cron via a systemd timer instead of cron or page loads.
	unit := "wp-cron-" + stack.UnitName(s.Name)
	data := map[string]any{"Site": s, "Sandbox": php.Sandbox(b), "LogField": config.LogSiteField}
	b.Add(
		m.NewRootFile("/etc/systemd/system/"+unit+".service", b.Render("systemd/wp-cron.service", data), 0o644, stack.DaemonReload),
		m.NewRootFile("/etc/systemd/system/"+unit+".timer", b.Render("systemd/wp-cron.timer", data), 0o644, stack.DaemonReload, m.RestartUnit(unit+".timer")),
		m.NewUnit(unit+".timer", stack.Enabled, true),
	)
}

// dotenv is Bedrock's .env for the site.
func dotenv(b stack.Builder, s config.Site) string {
	env := b.Env()
	home := stack.Scheme(s) + "://" + s.Domain
	vars := map[string]string{
		"DB_NAME":         s.DBName(),
		"DB_USER":         s.DBUser(),
		"DB_PASSWORD":     b.Required("sites", s.Name, "db_password"),
		"DB_HOST":         env.DBAddress(),
		"WP_ENV":          env.Name,
		"WP_HOME":         home,
		"WP_SITEURL":      home + "/wp",
		"DISABLE_WP_CRON": "true",
	}
	if s.Multisite.Enabled {
		vars["DOMAIN_CURRENT_SITE"] = s.Domain
	}
	for _, k := range saltKeys {
		vars[strings.ToUpper(k)] = b.Required("sites", s.Name, "salts", k)
	}
	for k, v := range s.Env {
		vars[k] = b.Secret(v, "sites."+s.Name+".env."+k)
	}
	kv := templates.Sorted(vars)
	for i := range kv {
		kv[i].Value = dotenvQuote(kv[i].Value)
	}
	return b.Render("wordpress/env", map[string]any{"Vars": kv})
}

// dotenvQuote escapes a value for a single-quoted phpdotenv string.
func dotenvQuote(v string) string {
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v)
}

// Secrets are the database password and WordPress's salts.
func (Stack) Secrets(s config.Site) []secrets.Generated {
	gen := []secrets.Generated{{Path: []string{"sites", s.Name, "db_password"}, Length: 32}}
	for _, k := range saltKeys {
		gen = append(gen, secrets.Generated{Path: []string{"sites", s.Name, "salts", k}, Length: 64})
	}
	return gen
}

// Build is Bedrock's: Composer.
func (Stack) Build(config.Site) stack.Build { return php.Build("Bedrock") }

// CI builds with the server's PHP and Composer.
func (Stack) CI(e *config.Environment, _ config.Site) stack.CISetup { return php.CI(e) }

// Release checks PHP's platform before the switch, updates the database
// (unless deploy.update_db is false) and clears WordPress's theme cache
// after it, then reloads PHP-FPM.
func (Stack) Release(e *config.Environment, s config.Site) stack.Release {
	network := ""
	transient := "wp option delete _site_transient_theme_roots"
	if s.Multisite.Enabled {
		network = " --network"
		transient = "wp network meta delete 1 _site_transient_theme_roots"
	}
	installed := "wp core is-installed" + network + " 2>/dev/null || exit 0; "
	r := stack.Release{
		Shared: []release.Link{{Path: ".env", Target: "shared/.env"}},
		Before: []release.Command{php.PlatformCheck()},
		Units:  []release.Unit{php.ReloadUnit(e)},
	}
	if s.Deploy.UpdatesDB() {
		r.Upkeep = append(r.Upkeep, release.Command{Name: "update database", Optional: true,
			Argv: []string{"/bin/sh", "-c", installed + "wp core update-db" + network}})
	}
	// Theme paths are cached with the old release's absolute path.
	r.Upkeep = append(r.Upkeep, release.Command{Name: "clear theme roots cache", Optional: true,
		Argv: []string{"/bin/sh", "-c", installed + transient + " >/dev/null 2>&1 || true"}})
	return r
}

// objectCache is where Bedrock keeps WordPress's object cache drop-in.
const objectCache = "web/app/object-cache.php"

// Import updates the copied database to the WordPress it's for, and
// clears its theme cache (it has the other environment's paths). Neither
// may use a persistent object cache, which holds the live database's
// values; that's emptied once the copy is live.
func (Stack) Import(s config.Site) stack.Import {
	network, transient := "", "wp option delete _site_transient_theme_roots"
	if s.Multisite.Enabled {
		network, transient = " --network", "wp network meta delete 1 _site_transient_theme_roots"
	}
	i := stack.Import{
		Uses: `php -d display_errors=0 -r 'require "vendor/autoload.php"; require "config/application.php"; echo DB_NAME;'`,
		Hide: []string{objectCache},
		Flush: []release.Command{{Name: "flush the object cache", Optional: true,
			Argv: []string{"/bin/sh", "-c", "[ ! -e " + objectCache + " ] || wp cache flush"}}},
	}
	if s.Deploy.UpdatesDB() {
		i.Commands = append(i.Commands, release.Command{Name: "update database", Optional: true, Argv: append([]string{"wp", "core", "update-db"}, strings.Fields(network)...)})
	}
	i.Commands = append(i.Commands, release.Command{Name: "clear theme roots cache", Optional: true,
		Argv: []string{"/bin/sh", "-c", transient + " >/dev/null 2>&1 || true"}})
	return i
}

// AdminPath is WordPress's dashboard, where Bedrock puts WordPress (wp/).
func (Stack) AdminPath(config.Site) string { return "/wp/wp-admin/" }

// Detect recognizes a Bedrock site by its layout: its config and the
// wp-config.php that loads it from web/.
func (Stack) Detect(site fs.FS) bool {
	for _, f := range []string{"composer.json", "config/application.php", "web/wp-config.php"} {
		if fi, err := fs.Stat(site, f); err != nil || fi.IsDir() {
			return false
		}
	}
	return true
}

// DevSetup installs Composer dependencies, with dev ones (and WordPress
// itself, into web/wp), when the site has none yet: development runs the
// site from your files. It runs in the VM, so the server's PHP checks the
// platform, and your machine needs neither PHP nor Composer.
func (Stack) DevSetup(config.Site) (missing string, command []string) {
	return "vendor/autoload.php", []string{"composer", "install", "--no-interaction"}
}
