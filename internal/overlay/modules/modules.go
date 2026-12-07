// Package modules provides opt-in Layer 1 OS host modules built strictly on
// Host Builder and core/v1 primitives (docs/spec/02-overlay.md Section 6).
package modules

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay"
	"github.com/roots/trellis-cli/v2/internal/overlay/builder"
)

// IdentityConfig configures the admin user and root/admin SSH keys.
type IdentityConfig struct {
	AdminUser    string   // default "admin"
	AdminKeys    []string // authorized SSH public keys for root + admin
	ExtraUsers   []UserAccount
	Passwordless bool // grant admin passwordless sudo
}

// UserAccount is an additional system/login user with optional SSH keys.
type UserAccount struct {
	Name  string
	Group string
	Keys  []string
}

// Identity adds sysusers, tmpfiles, /etc/skel init, authorized_keys, and
// admin sudoers.
func Identity(b *builder.Builder, cfg IdentityConfig) {
	admin := cfg.AdminUser
	if admin == "" {
		admin = "admin"
	}
	b.Sysuser(
		fmt.Sprintf("u %s - %q /home/%s /bin/bash", admin, b.Namespace+" admin", admin),
		fmt.Sprintf("m %s sudo", admin),
	)
	b.Tmpfile(
		fmt.Sprintf("d /home/%s 0750 %s %s -", admin, admin, admin),
		fmt.Sprintf("d /home/%s/.ssh 0700 %s %s -", admin, admin, admin),
	)
	addSkel(b, admin)
	if len(cfg.AdminKeys) > 0 {
		ak := b.Header + "\n" + strings.Join(cfg.AdminKeys, "\n") + "\n"
		b.Add(
			manifest.NewFile("/home/"+admin+"/.ssh/authorized_keys", ak, 0o600, admin, admin),
			manifest.NewFile("/root/.ssh/authorized_keys", ak, 0o600, "root", "root"),
		)
	}
	if cfg.Passwordless {
		b.AllowSudo(admin, admin+" ALL=(ALL) NOPASSWD:ALL")
	}
	for _, u := range cfg.ExtraUsers {
		grp := u.Group
		if grp == "" {
			grp = u.Name
		}
		if grp == u.Name {
			b.Sysuser(fmt.Sprintf("u %s - %q /home/%s /bin/bash", u.Name, b.Namespace+" "+u.Name, u.Name))
		} else {
			b.Sysuser(fmt.Sprintf("u %s -:%s %q /home/%s /bin/bash", u.Name, grp, b.Namespace+" "+u.Name, u.Name))
		}
		b.Tmpfile(
			fmt.Sprintf("d /home/%s 0750 %s %s -", u.Name, u.Name, grp),
			fmt.Sprintf("d /home/%s/.ssh 0700 %s %s -", u.Name, u.Name, grp),
		)
		addSkel(b, u.Name)
		if len(u.Keys) > 0 {
			ak := b.Header + "\n" + strings.Join(u.Keys, "\n") + "\n"
			b.Add(manifest.NewFile("/home/"+u.Name+"/.ssh/authorized_keys", ak, 0o600, u.Name, grp))
		}
	}
}

func addSkel(b *builder.Builder, user string) {
	skel := `for f in .bashrc .profile .bash_logout; do [ -e "/home/` + user + `/$f" ] || cp "/etc/skel/$f" "/home/` + user + `/$f"; done`
	b.Add(manifest.NewExec("skel:"+user, []string{"runuser", "-u", user, "--", "/bin/sh", "-c", skel}, "1").InPhase(manifest.PhaseFiles))
}

// SSH installs a hardened OpenSSH drop-in (key-only, no password auth).
func SSH(b *builder.Builder) {
	conf := b.Header + `
PermitRootLogin prohibit-password
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitEmptyPasswords no
X11Forwarding no
`
	b.Add(manifest.NewRootFile("/etc/ssh/sshd_config.d/10-"+b.Namespace+".conf", conf, 0o644, overlay.SSHReload))
}

// FirewallConfig configures nftables (including SSH allow_from and rate limiting).
type FirewallConfig struct {
	SSHAllowFrom []string // IPs, CIDRs, or "any"
	SSHRateLimit bool
	SSHPort      int // default 22
}

// Firewall installs nftables and renders /etc/nftables.conf combining SSH
// rules with all ports registered via b.AllowPort.
func Firewall(b *builder.Builder, cfg FirewallConfig) {
	b.Pkg("nftables")
	sshPort := cfg.SSHPort
	if sshPort == 0 {
		sshPort = 22
	}
	allowFrom := cfg.SSHAllowFrom
	if len(allowFrom) == 0 {
		allowFrom = []string{"any"}
	}
	var v4, v6 []string
	sshAny := false
	for _, a := range allowFrom {
		if a == "any" {
			sshAny = true
			continue
		}
		ip := net.ParseIP(a)
		if ip == nil {
			ip, _, _ = net.ParseCIDR(a)
		}
		if ip == nil {
			continue
		}
		if ip.To4() != nil {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}

	var out strings.Builder
	fmt.Fprintf(&out, "#!/usr/sbin/nft -f\n%s\nflush ruleset\n\ntable inet filter {\n  chain input {\n    type filter hook input priority filter; policy drop;\n\n", b.Header)
	out.WriteString("    iif \"lo\" accept\n")
	out.WriteString("    ct state invalid drop\n")
	out.WriteString("    ct state established,related accept\n")
	out.WriteString("    ip protocol icmp limit rate 10/second accept\n")
	out.WriteString("    ip6 nexthdr ipv6-icmp limit rate 10/second accept\n\n")

	rate := ""
	if cfg.SSHRateLimit {
		rate = "ct state new limit rate over 10/minute burst 20 packets drop\n    "
	}
	switch {
	case sshAny:
		if cfg.SSHRateLimit {
			fmt.Fprintf(&out, "    tcp dport %d ct state new limit rate 10/minute burst 20 packets accept\n", sshPort)
		} else {
			fmt.Fprintf(&out, "    tcp dport %d accept\n", sshPort)
		}
	default:
		if len(v4) > 0 {
			fmt.Fprintf(&out, "    ip saddr { %s } tcp dport %d %saccept\n", strings.Join(v4, ", "), sshPort, rate)
		}
		if len(v6) > 0 {
			fmt.Fprintf(&out, "    ip6 saddr { %s } tcp dport %d %saccept\n", strings.Join(v6, ", "), sshPort, rate)
		}
	}

	for _, pr := range b.Ports() {
		proto := pr.Proto
		if proto == "" {
			proto = "tcp"
		}
		if len(pr.Sources) == 0 {
			fmt.Fprintf(&out, "    %s dport %s accept\n", proto, pr.Ports)
			continue
		}
		var sv4, sv6 []string
		for _, src := range pr.Sources {
			ip := net.ParseIP(src)
			if ip == nil {
				ip, _, _ = net.ParseCIDR(src)
			}
			if ip == nil {
				continue
			}
			if ip.To4() != nil {
				sv4 = append(sv4, src)
			} else {
				sv6 = append(sv6, src)
			}
		}
		if len(sv4) > 0 {
			fmt.Fprintf(&out, "    ip saddr { %s } %s dport %s accept\n", strings.Join(sv4, ", "), proto, pr.Ports)
		}
		if len(sv6) > 0 {
			fmt.Fprintf(&out, "    ip6 saddr { %s } %s dport %s accept\n", strings.Join(sv6, ", "), proto, pr.Ports)
		}
	}

	out.WriteString("  }\n  chain forward {\n    type filter hook forward priority filter; policy drop;\n  }\n  chain output {\n    type filter hook output priority filter; policy accept;\n  }\n}\n")

	nftReload := manifest.ReloadUnit("nftables.service", "nft", "-c", "-f", "/etc/nftables.conf")
	b.Add(
		manifest.NewRootFile("/etc/nftables.conf", out.String(), 0o755, nftReload).InGroup("firewall"),
		manifest.NewUnit("nftables.service", overlay.Enabled, true),
	)
}

// Timezone sets the system timezone early (phase repos) before packages start daemons.
func Timezone(b *builder.Builder, tz string) {
	if tz == "" {
		tz = "UTC"
	}
	b.Add(manifest.NewExec("timezone", []string{"timedatectl", "set-timezone", tz}, tz).InPhase(manifest.PhaseRepos))
}

// Swap configures a systemd swapfile.swap unit ("auto", explicit size like
// "1G", or "" / "off" to disable).
func Swap(b *builder.Builder, size string) {
	if size == "" || size == "off" {
		return
	}
	create := `mem=$(awk '/^MemTotal:/ {print int($2/1024)}' /proc/meminfo); s=$(( mem < 2048 ? mem : 2048 )); [ "$s" -ge 512 ] || s=512; size="${s}M"`
	guard := `[ ! -e /swapfile ] && [ -z "$(swapon --noheadings --show=NAME)" ]`
	if size != "auto" {
		create = "size=" + size
		guard = "[ ! -e /swapfile ]"
	}
	script := "set -e\nif " + guard + "; then\n  " + create + "\n  fallocate -l \"$size\" /swapfile\n  chmod 600 /swapfile\n  mkswap /swapfile >/dev/null\nfi\nif [ -e /swapfile ]; then systemctl enable --now swapfile.swap; fi\n"
	unit := b.Header + "\n[Unit]\nDescription=Swap file\nConditionPathExists=/swapfile\n\n[Swap]\nWhat=/swapfile\n\n[Install]\nWantedBy=swap.target\n"
	b.Add(
		manifest.NewRootFile("/etc/systemd/system/swapfile.swap", unit, 0o644, overlay.DaemonReload),
		manifest.NewExec("swapfile", []string{"/bin/sh", "-c", script}, size),
	)
}

// Journald configures persistent, size-bounded systemd-journald logging.
func Journald(b *builder.Builder) {
	conf := b.Header + "\n[Journal]\nStorage=persistent\nSystemMaxUse=500M\nMaxRetentionSec=1month\n"
	b.Add(manifest.NewRootFile("/etc/systemd/journald.conf.d/50-"+b.Namespace+".conf", conf, 0o644, overlay.JournaldRestart))
}

// Updates configures unattended-upgrades using all registered b.Origins() and
// blacklists packages pinned via b.PinnedPackages().
// mode is "all", "distro", or "off"; distro is "ubuntu" or "debian".
func Updates(b *builder.Builder, mode, distro string) {
	b.Pkg("unattended-upgrades")
	upgradeFlag := "1"
	if mode == "off" {
		upgradeFlag = "0"
	}
	autoUpgrades := fmt.Sprintf("// %s\nAPT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"%s\";\n",
		strings.TrimPrefix(b.Header, "# "), upgradeFlag)

	var patterns []string
	if mode != "distro" {
		if distro == "ubuntu" {
			patterns = append(patterns, `"origin=Ubuntu,archive=${distro_codename}-updates";`)
		} else {
			patterns = append(patterns, `"origin=Debian,codename=${distro_codename}-updates";`)
		}
		origins := b.Origins()
		slices.Sort(origins)
		for _, origin := range slices.Compact(origins) {
			patterns = append(patterns, fmt.Sprintf(`"origin=%s,codename=${distro_codename}";`, origin))
		}
	}
	var ua strings.Builder
	label := mode
	if mode == "off" {
		label = "false"
	}
	fmt.Fprintf(&ua, "// %s (auto_updates: %s).\n", strings.TrimPrefix(b.Header, "# "), label)
	if len(patterns) > 0 {
		ua.WriteString("Unattended-Upgrade::Origins-Pattern {\n")
		for _, p := range patterns {
			ua.WriteString("\t" + p + "\n")
		}
		ua.WriteString("};\n")
	}
	ua.WriteString("Dpkg::Options { \"--force-confdef\"; \"--force-confold\"; };\n")
	if pins := b.PinnedPackages(); len(pins) > 0 {
		ua.WriteString("// Pinned in lockfile.\nUnattended-Upgrade::Package-Blacklist {\n")
		for _, p := range pins {
			fmt.Fprintf(&ua, "\t\"^%s$\";\n", regexp.QuoteMeta(p))
		}
		ua.WriteString("};\n")
	}

	b.Add(
		manifest.NewRootFile("/etc/apt/apt.conf.d/20auto-upgrades", autoUpgrades, 0o644),
		manifest.NewRootFile("/etc/apt/apt.conf.d/52"+b.Namespace+"-unattended-upgrades", ua.String(), 0o644),
	)
}
