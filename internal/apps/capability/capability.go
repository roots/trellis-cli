// Package capability provides runtime-agnostic Layer 2 composable app
// capabilities (env, runtime processes/jobs, static/service/worker apps) built
// purely on internal/core and internal/overlay (docs/spec/03-apps.md Section 6).
package capability

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/apps/layout"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay"
	"github.com/roots/trellis-cli/v2/internal/overlay/builder"
)

// EnvFormat selects how an app's shared/.env is quoted.
type EnvFormat string

const (
	EnvDotenv  EnvFormat = "dotenv"
	EnvSystemd EnvFormat = "systemd"
)

// RenderEnv renders vars in dotenv or systemd EnvironmentFile= format.
func RenderEnv(format EnvFormat, vars map[string]string) string {
	var out strings.Builder
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		v := vars[k]
		if format == EnvDotenv {
			q := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v)
			fmt.Fprintf(&out, "%s='%s'\n", k, q)
		} else {
			q := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
			fmt.Fprintf(&out, "%s=\"%s\"\n", k, q)
		}
	}
	return out.String()
}

// EnvFile emits an app's sensitive shared/.env file resource.
func EnvFile(b *builder.Builder, cfg layout.Config, app string, format EnvFormat, vars map[string]string, notify ...manifest.Notify) string {
	p := path.Join(cfg.AppDir(app), "shared/.env")
	user, group := cfg.User, cfg.Group
	if user == "" {
		user = layout.DefaultUser
	}
	if group == "" {
		group = layout.DefaultGroup
	}
	b.Add(manifest.NewFile(p, RenderEnv(format, vars), 0o600, user, group, notify...).AsSensitive())
	return p
}

// ProcessSpec describes one long-running process belonging to an app.
type ProcessSpec struct {
	Name    string // e.g. "web", "worker"
	Run     string // command relative to current/, e.g. "bin/api"
	Port    int    // optional PORT env var
	EnvFile string // optional EnvironmentFile path
}

// AddProcess emits a sandboxed systemd .service + .path unit (watching
// current so fresh servers do not start an undeployed app) and grants the app
// user scoped sudo to restart it. Returns the systemd service unit name.
func AddProcess(b *builder.Builder, cfg layout.Config, app string, proc ProcessSpec) string {
	user, group := cfg.User, cfg.Group
	if user == "" {
		user = layout.DefaultUser
	}
	if group == "" {
		group = layout.DefaultGroup
	}
	ns := cfg.Namespace
	if ns == "" {
		ns = b.Namespace
	}
	appDir := cfg.AppDir(app)
	current := path.Join(appDir, "current")
	base := ns + "-" + layout.UnitName(app)
	if proc.Name != "" && proc.Name != "web" {
		base += "-" + layout.UnitName(proc.Name)
	}
	svcUnit := base + ".service"
	pathUnit := base + ".path"

	var svc strings.Builder
	fmt.Fprintf(&svc, "%s\n[Unit]\nDescription=%s (%s)\nAfter=network-online.target\nWants=network-online.target\n\n[Service]\nType=simple\n",
		b.Header, app, proc.Name)
	fmt.Fprintf(&svc, "User=%s\nGroup=%s\nWorkingDirectory=%s\n", user, group, current)
	if proc.Port > 0 {
		fmt.Fprintf(&svc, "Environment=PORT=%d\n", proc.Port)
	}
	if proc.EnvFile != "" {
		fmt.Fprintf(&svc, "EnvironmentFile=%s\n", proc.EnvFile)
	}
	execStart := proc.Run
	if !path.IsAbs(execStart) {
		execStart = path.Join(current, execStart)
	}
	fmt.Fprintf(&svc, "ExecStart=%s\nRestart=always\nRestartSec=2\n", execStart)
	svc.WriteString(layout.Sandbox(ns))

	pathConf := fmt.Sprintf("%s\n[Unit]\nDescription=Start %s once deployed\n\n[Path]\nPathExists=%s\nUnit=%s\n\n[Install]\nWantedBy=multi-user.target\n",
		b.Header, svcUnit, current, svcUnit)

	b.Add(
		manifest.NewRootFile("/etc/systemd/system/"+svcUnit, svc.String(), 0o644, overlay.DaemonReload, manifest.RestartUnit(svcUnit)).DefiningUnit(svcUnit),
		manifest.NewRootFile("/etc/systemd/system/"+pathUnit, pathConf, 0o644, overlay.DaemonReload, manifest.RestartUnit(pathUnit)).DefiningUnit(pathUnit),
		manifest.NewUnit(pathUnit, overlay.Enabled, true),
	)
	b.AllowSudo(user, "/usr/bin/systemctl restart "+svcUnit)
	return svcUnit
}

// JobSpec describes one scheduled systemd timer job belonging to an app.
type JobSpec struct {
	Name     string // e.g. "cleanup"
	Run      string // command relative to current/
	Schedule string // systemd OnCalendar= expression, e.g. "daily" or "*:0/5"
	EnvFile  string
}

// AddJob emits a sandboxed systemd .service + .timer pair for an app job.
func AddJob(b *builder.Builder, cfg layout.Config, app string, job JobSpec) string {
	user, group := cfg.User, cfg.Group
	if user == "" {
		user = layout.DefaultUser
	}
	if group == "" {
		group = layout.DefaultGroup
	}
	ns := cfg.Namespace
	if ns == "" {
		ns = b.Namespace
	}
	current := path.Join(cfg.AppDir(app), "current")
	base := ns + "-" + layout.UnitName(app) + "-" + layout.UnitName(job.Name)
	svcUnit := base + ".service"
	timerUnit := base + ".timer"

	execStart := job.Run
	if !path.IsAbs(execStart) {
		execStart = path.Join(current, execStart)
	}
	var svc strings.Builder
	fmt.Fprintf(&svc, "%s\n[Unit]\nDescription=%s job %s\nConditionPathExists=%s\n\n[Service]\nType=oneshot\nUser=%s\nGroup=%s\nWorkingDirectory=%s\n",
		b.Header, app, job.Name, current, user, group, current)
	if job.EnvFile != "" {
		fmt.Fprintf(&svc, "EnvironmentFile=%s\n", job.EnvFile)
	}
	fmt.Fprintf(&svc, "ExecStart=%s\n", execStart)
	svc.WriteString(layout.Sandbox(ns))

	timer := fmt.Sprintf("%s\n[Unit]\nDescription=Schedule %s\n\n[Timer]\nOnCalendar=%s\nPersistent=true\n\n[Install]\nWantedBy=timers.target\n",
		b.Header, svcUnit, job.Schedule)

	b.Add(
		manifest.NewRootFile("/etc/systemd/system/"+svcUnit, svc.String(), 0o644, overlay.DaemonReload).DefiningUnit(svcUnit),
		manifest.NewRootFile("/etc/systemd/system/"+timerUnit, timer, 0o644, overlay.DaemonReload, manifest.RestartUnit(timerUnit)).DefiningUnit(timerUnit),
		manifest.NewUnit(timerUnit, overlay.Enabled, true),
	)
	return timerUnit
}

// NginxReload is the standard nginx reload notification.
var NginxReload = manifest.ReloadUnit("nginx.service", "nginx", "-t")

// RegisterNginxPathRule adds /etc/nginx/** handling to b's overlay compiler.
func RegisterNginxPathRule(b *builder.Builder) {
	b.AddPathRule(func(dest string, _ []byte) (overlay.RuleResult, error) {
		if !strings.HasPrefix(dest, "/etc/nginx/") {
			return overlay.RuleResult{}, nil
		}
		return overlay.RuleResult{
			Matched: true,
			Phase:   manifest.PhaseFiles,
			Group:   "www-data",
			Notify:  []manifest.Notify{NginxReload},
		}, nil
	})
}

// StaticSiteConf renders a minimal nginx server block for a static app.
func StaticSiteConf(b *builder.Builder, cfg layout.Config, app, domain, docroot string) {
	root := path.Join(cfg.AppDir(app), "current")
	if docroot != "" {
		root = path.Join(root, docroot)
	}
	conf := fmt.Sprintf(`%s
server {
  listen 80;
  listen [::]:80;
  server_name %s;
  root %s;
  index index.html;
  location / {
    try_files $uri $uri/ $uri.html =404;
  }
}
`, b.Header, domain, root)
	b.Add(manifest.NewRootFile("/etc/nginx/sites/"+app+".conf", conf, 0o644, NginxReload))
}

// ProxySiteConf renders a minimal nginx reverse-proxy server block for a service app.
func ProxySiteConf(b *builder.Builder, app, domain string, port int) {
	conf := fmt.Sprintf(`%s
server {
  listen 80;
  listen [::]:80;
  server_name %s;
  location / {
    proxy_pass http://127.0.0.1:%d;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
  }
}
`, b.Header, domain, port)
	b.Add(manifest.NewRootFile("/etc/nginx/sites/"+app+".conf", conf, 0o644, NginxReload))
}
