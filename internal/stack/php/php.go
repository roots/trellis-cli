// Package php is the PHP runtime the PHP site types share: PHP-FPM from
// packages.sury.org, php.ini, a pool per site, the sandbox PHP runs in,
// Composer and the object caches.
package php

import (
	"maps"
	"slices"

	"github.com/roots/trellis-cli/v2/internal/apps/layout"
	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/compile/keys"
	"github.com/roots/trellis-cli/v2/internal/config"
	m "github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay/builder"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/templates"
)

const (
	defaultComposerVersion = "latest-2.x"
)

// iniDefaults mirrors Trellis's php role defaults.
var iniDefaults = map[string]string{
	"error_reporting":                   "E_ALL & ~E_DEPRECATED & ~E_STRICT",
	"display_errors":                    "Off",
	"display_startup_errors":            "Off",
	"max_execution_time":                "120",
	"max_input_time":                    "300",
	"max_input_vars":                    "1000",
	"memory_limit":                      "96M",
	"mysqlnd.collect_memory_statistics": "Off",
	"post_max_size":                     "25M",
	"upload_max_filesize":               "25M",
	"session.cookie_httponly":           "On",
	"session.cookie_secure":             "Off",
	"session.upload_progress.enabled":   "Off",
	"output_buffering":                  "Off",
	"expose_php":                        "Off",
	"opcache.enable":                    "1",
	"opcache.enable_cli":                "1",
	"opcache.enable_file_override":      "0",
	"opcache.interned_strings_buffer":   "8",
	"opcache.max_accelerated_files":     "4000",
	"opcache.memory_consumption":        "128",
	"opcache.revalidate_freq":           "60",
	"opcache.validate_timestamps":       "1",
	"opcache.max_wasted_percentage":     "5",
	"opcache.huge_code_pages":           "0",
	"opcache.jit":                       "disable",
	"opcache.jit_buffer_size":           "0",
}

// Used reports whether any of sites runs PHP.
func Used(sites []config.Site) bool {
	for _, s := range sites {
		if s.Type == config.TypeWordPress {
			return true
		}
	}
	return false
}

// Version is the server's PHP version, e.g. 8.4.
func Version(e *config.Environment) string { return e.Server.PHP.Version }

// Unit is PHP-FPM's systemd unit.
func Unit(e *config.Environment) string { return "php" + Version(e) + "-fpm.service" }

// Reload reloads PHP-FPM after checking its configuration.
func Reload(e *config.Environment) m.Notify {
	return m.ReloadUnit(Unit(e), "php-fpm"+Version(e), "-t")
}

// Sandbox is the systemd sandbox for everything that runs the site's PHP
// code (PHP-FPM, WP-Cron), reusing Layer 2 apps/layout.Sandbox("trellis").
func Sandbox(_ stack.Builder) string { return layout.Sandbox("trellis") }

// INI is the server's php.ini settings: Trellis's defaults, then php.ini
// from trellis.yml.
func INI(e *config.Environment) map[string]string {
	ini := map[string]string{}
	maps.Copy(ini, iniDefaults)
	ini["date.timezone"] = e.Server.Timezone
	if e.Server.Mail != nil {
		ini["sendmail_path"] = "/usr/bin/msmtp -t"
	}
	maps.Copy(ini, e.Server.PHP.INI)
	return ini
}

// Install adds PHP-FPM, Composer and the object caches sites use.
func Install(b stack.Builder, sites []config.Site) {
	env := b.Env()
	v := Version(env)
	b.Repo(builder.AptRepo{
		Name: "sury-php", URI: "https://packages.sury.org/php/", Suite: codename(env), Components: "main",
		KeyFile: "sury-php.gpg", KeyData: keys.SuryPHP,
		Origin: "deb.sury.org",
	})
	for _, ext := range []string{"bcmath", "cli", "curl", "fpm", "imagick", "intl", "mbstring", "mysql", "xml", "zip"} {
		b.Pkg("php" + v + "-" + ext)
	}

	ini := INI(env)
	cli := maps.Clone(ini)
	cli["memory_limit"] = "-1"
	reload := Reload(env)
	b.Add(
		m.NewRootFile("/etc/php/"+v+"/fpm/conf.d/90-trellis.ini", b.Render("php/php.ini", map[string]any{"INI": templates.Sorted(ini)}), 0o644, reload),
		m.NewRootFile("/etc/php/"+v+"/cli/conf.d/90-trellis.ini", b.Render("php/php.ini", map[string]any{"INI": templates.Sorted(cli)}), 0o644),
		m.NewAbsentFile("/etc/php/"+v+"/fpm/pool.d/www.conf", reload),
		m.NewRootFile("/etc/php/"+v+"/fpm/php-fpm.conf", b.Render("php/php-fpm.conf", map[string]any{"Version": v}), 0o644, reload),
		// A restart, not a reload: sandboxing applies when the service starts.
		m.NewRootFile("/etc/systemd/system/"+Unit(env)+".d/50-trellis-sandbox.conf",
			"# Managed by Trellis.\n[Service]\n"+Sandbox(b), 0o644,
			stack.DaemonReload, m.RestartUnit(Unit(env), "php-fpm"+v, "-t")),
		m.NewUnit(Unit(env), stack.Enabled, true),
	)
	// Exactly the reload deploys need; `service` for existing deploy hooks.
	b.WebSudo("/usr/bin/systemctl reload "+Unit(env), "/usr/sbin/service php"+v+"-fpm reload")

	composer := b.Tool("composer", defaultComposerVersion)
	b.Add(m.NewDownload("/usr/local/bin/composer", composer.URL, 0o755).WithSHA256(composer.SHA256))

	objectCaches(b, sites)
}

func objectCaches(b stack.Builder, sites []config.Site) {
	v := Version(b.Env())
	redis, memcached := false, false
	for _, s := range sites {
		redis = redis || s.ObjectCache == config.ObjectCacheRedis
		memcached = memcached || s.ObjectCache == config.ObjectCacheMemcached
	}
	if redis {
		b.Pkg("redis-server", "php"+v+"-redis")
		b.Add(m.NewUnit("redis-server.service", stack.Enabled, true))
	}
	if memcached {
		b.Pkg("memcached", "php"+v+"-memcached")
		b.Add(m.NewUnit("memcached.service", stack.Enabled, true))
	}
}

// Pool adds the site's PHP-FPM pool. It listens on /run/php/<site>.sock.
func Pool(b stack.Builder, s config.Site) {
	env := b.Env()
	b.Add(m.NewRootFile("/etc/php/"+Version(env)+"/fpm/pool.d/"+s.Name+".conf", b.Render("php/pool.conf", map[string]any{
		"Site": s, "FPM": s.PHP.FPM, "INI": templates.Sorted(s.PHP.INI),
	}), 0o644, Reload(env)))
}

// codename is the server OS's codename (e.g. noble), which Sury's
// repository is published under.
func codename(e *config.Environment) string {
	o, _ := config.LookupOS(e.Server.OS) // compile checked it
	return o.Codename
}

// Build installs Composer dependencies with the user's own Composer and
// credentials. Platform checks are skipped (this machine's PHP isn't the
// server's); the server runs Composer's platform check before switching
// (see PlatformCheck).
func Build(source string) stack.Build {
	return stack.Build{
		Requires: []stack.Requirement{{File: "composer.json", Hint: "set the site's source to its " + source + " directory"}},
		Recommends: []stack.Requirement{{File: "composer.lock", Hint: "Composer resolved the newest allowed versions for this build, so releases " +
			"aren't reproducible (and builds are slower). Commit composer.lock."}},
		Command: slices.Clone(composerInstall),
	}
}

// CI sets up the server's PHP version and Composer for builds in CI, so
// they run Composer (and its plugins) as the server would. COMPOSER_AUTH
// carries the credentials of private packages; Composer ignores it empty.
func CI(e *config.Environment) stack.CISetup {
	return stack.CISetup{
		Steps: []stack.CIStep{{
			Name: "Set up PHP " + Version(e),
			Uses: "shivammathur/setup-php@v2",
			With: [][2]string{{"php-version", Version(e)}, {"tools", "composer"}, {"coverage", "none"}},
		}},
		Env: []stack.CIEnv{{Name: "COMPOSER_AUTH", Comment: "Credentials for private Composer packages, if composer.json has any."}},
	}
}

var composerInstall = []string{"composer", "install", "--no-dev", "--no-interaction", "--no-progress", "--prefer-dist",
	"--optimize-autoloader", "--classmap-authoritative", "--no-scripts", "--ignore-platform-reqs"}

// PlatformCheck checks the release's Composer platform requirements
// against the server's PHP, before the switch.
func PlatformCheck() release.Command {
	return release.Command{Name: "check PHP platform",
		Argv: []string{"php", "-r", `if (is_file("vendor/composer/platform_check.php")) { require "vendor/composer/platform_check.php"; }`}}
}

// ReloadUnit gracefully reloads PHP-FPM after a deploy, so it serves the
// new release (and drops cached code).
func ReloadUnit(e *config.Environment) release.Unit {
	return release.Unit{Name: Unit(e), Action: release.Reload}
}
