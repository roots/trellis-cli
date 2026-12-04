// Package stack defines site types. A stack decides what the server runs
// for a type of site (PHP-FPM pools, timers, units, its nginx rules, its
// env file) and how the type deploys. The core (package compile) does
// everything else: the server's basics, nginx itself, certificates,
// databases and the files and commands users add.
//
// Stacks are built in, one package each under stack/, and registered in
// package stacks. They never import compile: compile lends them a Builder.
// Like compile, every method is pure: no network, no clock, no host.
package stack

import (
	"io/fs"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/release"
	"github.com/roots/trellis-cli/v2/internal/secrets"
)

// Stack is one site type.
type Stack interface {
	// Server adds what the server needs once for this type's sites (never
	// empty), e.g. PHP-FPM and wp-cli.
	Server(b Builder, sites []config.Site)
	// Site adds one site's resources: its nginx file, PHP-FPM pool or
	// unit, timers and env file.
	Site(b Builder, s config.Site)
	// Secrets are the secrets the site needs generated: `trellis secrets
	// init` creates the missing ones.
	Secrets(s config.Site) []secrets.Generated
	// Build is what a deploy of the site needs locally.
	Build(s config.Site) Build
	// Release is what a deploy does on the server around the switch.
	Release(e *config.Environment, s config.Site) Release
}

// Developer is a stack whose sites need setting up before they run from
// your files in development (trellis up).
type Developer interface {
	// DevSetup is a command trellis up runs in the development VM, as web,
	// in the site's mounted source, when the file missing (relative to the
	// source) doesn't exist. It runs after the apply, so it has the
	// server's tools and versions.
	DevSetup(s config.Site) (missing string, command []string)
}

// Admin is a stack whose sites have an admin, for trellis open admin.
type Admin interface {
	// AdminPath is the admin's path on the site.
	AdminPath(s config.Site) string
}

// Importer is a stack whose sites need more than a copy of the tables when
// their database is replaced (trellis pull, db import).
type Importer interface {
	Import(s config.Site) Import
}

// Detector is a stack that recognizes its sites from their files, for
// trellis init.
type Detector interface {
	// Detect reports whether site (a site's root directory) is one of the
	// stack's sites.
	Detect(site fs.FS) bool
}

// CI is a stack whose deploys need tools set up in CI before trellis
// deploy builds them (trellis ci github).
type CI interface {
	CI(e *config.Environment, s config.Site) CISetup
}

// CISetup is what a CI job needs for a site's deploys.
type CISetup struct {
	// Steps set up the build's tools, e.g. PHP and Composer.
	Steps []CIStep
	// Env is set for the deploy from secrets the build may need, e.g.
	// Composer's credentials. A secret nobody set is empty.
	Env []CIEnv
}

// CIStep is a step that runs an action.
type CIStep struct {
	Name string
	Uses string      // the action, e.g. shivammathur/setup-php@v2
	With [][2]string // its inputs, in order
}

// CIEnv is an environment variable set from the secret of the same name.
type CIEnv struct {
	Name string
	// Comment says what it's for.
	Comment string
}

// Build is what a site type needs from a build.
type Build struct {
	// Requires are files the source must have; Recommends are files
	// whose absence is a warning.
	Requires, Recommends []Requirement
	// Command runs in the build directory before the site's deploy.build.
	Command []string
}

// Requirement is a file a build needs, and what its absence means.
type Requirement struct{ File, Hint string }

// Release is a site type's part of a deploy (see release.Spec). The
// site's own deploy.release and deploy.after run after Before and After.
type Release struct {
	Shared []release.Link    // linked into every release (e.g. .env)
	Before []release.Command // in the new release, before the switch
	Upkeep []release.Command // in current, right after the switch
	Units  []release.Unit    // reloaded or restarted next
}

// Import is a site type's part of replacing a site's database (see
// content.ImportRequest).
type Import struct {
	// Uses is shell that prints the name of the database the site's code
	// uses.
	Uses string
	// Hide are files of the site's code the commands run without.
	Hide []string
	// Commands run on the copy before it goes live, before pull.after, and
	// Flush once it's live.
	Commands, Flush []release.Command
}

// Builder is what compile lends a stack to add resources with.
type Builder interface {
	// Env is the environment being compiled.
	Env() *config.Environment
	// Add adds resources; a path or unit someone else owns is an error.
	Add(rs ...manifest.Resource)
	// Pkg adds apt packages (deduplicated, pinned from trellis.lock).
	Pkg(names ...string)
	// Repo adds a third-party apt repository and its signing key.
	Repo(r AptRepo)
	// Tool is a download pinned in trellis.lock (wp-cli, Composer).
	Tool(name, defaultVersion string) Tool
	// Render executes a built-in (or ejected) template.
	Render(name string, data any) string
	// Secret resolves a value that may be a secret:<path> reference.
	Secret(value, where string) string
	// Required looks up a generated secret by path.
	Required(path ...string) string
	// WebSudo lets the web user (which runs deploys) run these exact
	// commands as root, e.g. reloading PHP-FPM.
	WebSudo(commands ...string)
	Errorf(format string, args ...any)
	Warnf(format string, args ...any)
}

// AptRepo is a third-party apt repository.
type AptRepo struct {
	Name         string // the sources file is trellis-<name>.sources
	URI          string
	Suite        string
	Components   string
	KeyURL       string
	KeyFile      string
	Fingerprints []string // every key in the file (see manifest.Download)
	// Origin is the Origin in the repository's Release file, which
	// unattended-upgrades matches (auto_updates: all).
	Origin string
}

// Tool is a pinned download.
type Tool struct{ URL, SHA256 string }

// Notifications shared by the core and stacks. A Notify is deduplicated
// by unit or command, so each must be built the same way everywhere.
var (
	DaemonReload = manifest.RunCommand("systemctl", "daemon-reload")
	NginxReload  = manifest.ReloadUnit("nginx.service", "nginx", "-t")
	// A restart, not a reload: fail2ban 1.0's reload drops a jail's actions
	// when its ban action changes, leaving the jail unable to ban. Bans
	// persist across restarts in fail2ban's database.
	Fail2banRestart = manifest.RestartUnit("fail2ban.service", "fail2ban-client", "-t")
	Enabled         = manifest.Ptr(true)
)

// CertPaths are where nginx reads a site's certificate and key.
func CertPaths(s config.Site) (cert, key string) {
	return "/etc/nginx/ssl/" + s.Name + ".crt", "/etc/nginx/ssl/" + s.Name + ".key"
}

// Scheme is http or https for a site.
func Scheme(s config.Site) string {
	if s.HTTPS.On() {
		return "https"
	}
	return "http"
}

// UnitName maps a site name to a systemd unit name fragment.
func UnitName(site string) string {
	return strings.NewReplacer(".", "-", "_", "-").Replace(site)
}
