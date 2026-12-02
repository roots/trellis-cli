// Package wordpress is the default site type: a Bedrock site served by
// nginx and PHP-FPM, with WP-Cron on a systemd timer and wp-cli.
package wordpress

import (
	"strings"

	"github.com/roots/trellis-cli/v2/internal/config"
	m "github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/secrets"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stack/php"
	"github.com/roots/trellis-cli/v2/internal/templates"
)

const defaultWPCLIVersion = "2.12.0"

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
	conf := b.Render("nginx/site.conf", map[string]any{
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
	})
	b.Add(
		m.NewRootFile("/etc/nginx/sites/"+s.Name+".conf", conf, 0o644, stack.NginxReload),
		// Only web reads it (PHP-FPM, WP-Cron, deploys); not nginx.
		m.NewFile(root+"/shared/.env", dotenv(b, s), 0o600, "web", "www-data").AsSensitive(),
	)
	php.Pool(b, s)

	// WP-Cron via a systemd timer instead of cron or page loads.
	unit := "wp-cron-" + stack.UnitName(s.Name)
	data := map[string]any{"Site": s, "Sandbox": php.Sandbox(b)}
	b.Add(
		m.NewRootFile("/etc/systemd/system/"+unit+".service", b.Render("systemd/wp-cron.service", data), 0o644, stack.DaemonReload),
		m.NewRootFile("/etc/systemd/system/"+unit+".timer", b.Render("systemd/wp-cron.timer", data), 0o644, stack.DaemonReload, m.RestartUnit(unit+".timer")),
		m.NewService(unit+".timer", stack.Enabled, true),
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
	for _, k := range secrets.SaltKeys {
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
