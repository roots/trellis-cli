// Package stack defines Trellis site types built on the open core layers.
package stack

import (
	"io/fs"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/apps/capability"
	"github.com/roots/trellis-cli/v2/internal/apps/layout"
	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay"
	"github.com/roots/trellis-cli/v2/internal/overlay/builder"
	"github.com/roots/trellis-cli/v2/internal/secrets"
)

// Stack is one Trellis site type.
type Stack interface {
	Server(b Builder, sites []config.Site)
	Site(b Builder, s config.Site)
	Secrets(s config.Site) []secrets.Generated
	Build(s config.Site) Build
	Release(e *config.Environment, s config.Site) Release
}

type Developer interface {
	DevSetup(s config.Site) (missing string, command []string)
}

type Admin interface {
	AdminPath(s config.Site) string
}

type Importer interface {
	Import(s config.Site) Import
}

type Detector interface {
	Detect(site fs.FS) bool
}

type CI interface {
	CI(e *config.Environment, s config.Site) CISetup
}

type CISetup struct {
	Steps []CIStep
	Env   []CIEnv
}

type CIStep struct {
	Name string
	Uses string
	With [][2]string
}

type CIEnv struct {
	Name    string
	Comment string
}

type Build struct {
	Requires, Recommends []Requirement
	Command              []string
}

type Requirement struct{ File, Hint string }

type Release struct {
	Shared []release.Link
	Before []release.Command
	Upkeep []release.Command
	Units  []release.Unit
}

type Import struct {
	Uses            string
	Hide            []string
	Commands, Flush []release.Command
}

// Builder is what compile lends a stack to emit core/v1 resources.
type Builder interface {
	Env() *config.Environment
	Add(rs ...manifest.Resource)
	Pkg(names ...string)
	Repo(r builder.AptRepo)
	Tool(name, defaultVersion string) Tool
	Render(name string, data any) string
	Secret(value, where string) string
	Required(path ...string) string
	WebSudo(commands ...string)
	Errorf(format string, args ...any)
	Warnf(format string, args ...any)
}

// Tool is a pinned download.
type Tool struct{ URL, SHA256 string }

// Notifications shared by compile and Trellis stacks.
var (
	DaemonReload    = overlay.DaemonReload
	NginxReload     = capability.NginxReload
	Fail2banRestart = manifest.RestartUnit("fail2ban.service", "fail2ban-client", "-t")
	Enabled         = overlay.Enabled
)

func CertPaths(s config.Site) (cert, key string) {
	return "/etc/nginx/ssl/" + s.Name + ".crt", "/etc/nginx/ssl/" + s.Name + ".key"
}

func Scheme(s config.Site) string {
	if s.HTTPS.On() {
		return "https"
	}
	return "http"
}

func UnitName(site string) string { return layout.UnitName(site) }

func StringsJoin(s []string, sep string) string { return strings.Join(s, sep) }
