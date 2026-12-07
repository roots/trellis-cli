// Package layout implements apps/v1 app directory layout and systemd app
// sandboxing (docs/spec/03-apps.md Sections 2 and 3).
package layout

import (
	"fmt"
	"path"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/overlay/builder"
)

const (
	DefaultRoot  = "/srv/apps"
	DefaultUser  = "app"
	DefaultGroup = "app"
)

// Config parameterizes app filesystem layout and runtime user identity.
type Config struct {
	Root      string // default /srv/apps
	User      string // default app
	Group     string // default app
	Namespace string // Layer 0 state namespace (used for InaccessiblePaths)
}

func (c Config) withDefaults(ns string) Config {
	if c.Root == "" {
		c.Root = DefaultRoot
	}
	if c.User == "" {
		c.User = DefaultUser
	}
	if c.Group == "" {
		c.Group = DefaultGroup
	}
	if c.Namespace == "" {
		c.Namespace = ns
	}
	return c
}

// AppDir returns <root>/<app>.
func (c Config) AppDir(app string) string {
	root := c.Root
	if root == "" {
		root = DefaultRoot
	}
	return path.Join(root, app)
}

// UnitName converts an app name into a safe systemd unit fragment.
func UnitName(app string) string {
	return strings.NewReplacer(".", "-", "_", "-").Replace(app)
}

// Sandbox returns the normative apps/v1 systemd sandbox directives
// parameterized by Layer 0 state namespace ns (docs/spec/03-apps.md Section 3).
func Sandbox(ns string) string {
	return fmt.Sprintf(`ProtectHome=yes
InaccessiblePaths=-/var/lib/%s
ProtectSystem=full
NoNewPrivileges=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=invisible
RestrictSUIDSGID=yes
RestrictRealtime=yes
LockPersonality=yes
`, ns)
}

// RegisterRoot registers cfg.Root as a denied overlay prefix and creates the
// base directory via tmpfiles.
func RegisterRoot(b *builder.Builder, cfg Config) {
	cfg = cfg.withDefaults(b.Namespace)
	b.DenyPrefix(cfg.Root)
	b.Tmpfile(fmt.Sprintf("d %s 0755 root root -", cfg.Root))
}

// AddAppDirs declares per-app directories (releases, shared, sharedDirs, and
// optional logs) via Host Builder tmpfiles.
func AddAppDirs(b *builder.Builder, cfg Config, app string, sharedDirs []string, withLogs bool) {
	cfg = cfg.withDefaults(b.Namespace)
	dir := cfg.AppDir(app)
	b.Tmpfile(
		fmt.Sprintf("d %s 0755 %s %s -", dir, cfg.User, cfg.Group),
		fmt.Sprintf("d %s/releases 0755 %s %s -", dir, cfg.User, cfg.Group),
		fmt.Sprintf("d %s/shared 0755 %s %s -", dir, cfg.User, cfg.Group),
	)
	if withLogs {
		b.Tmpfile(
			fmt.Sprintf("d %s/logs 0755 %s %s -", dir, cfg.User, cfg.Group),
			fmt.Sprintf("f %s/logs/access.log 0640 %s %s -", dir, cfg.User, cfg.Group),
			fmt.Sprintf("f %s/logs/error.log 0640 %s %s -", dir, cfg.User, cfg.Group),
		)
	}
	for _, sd := range sharedDirs {
		b.Tmpfile(fmt.Sprintf("d %s/shared/%s 0755 %s %s -", dir, sd, cfg.User, cfg.Group))
	}
}
