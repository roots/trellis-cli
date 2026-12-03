package compile

import (
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/access"
	"github.com/roots/trellis-cli/v2/internal/config"
	m "github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/stack"
)

// Notifications shared across the compiler.
var (
	aptUpdate       = m.RunCommand("apt-get", "update")
	sysusersApply   = m.RunCommand("systemd-sysusers")
	tmpfilesApply   = m.RunCommand("systemd-tmpfiles", "--create", tmpfilesPath)
	sshReload       = m.ReloadUnit("ssh.service", "sshd", "-t")
	nftReload       = m.ReloadUnit("nftables.service", "nft", "-c", "-f", "/etc/nftables.conf")
	journaldRestart = m.RestartUnit("systemd-journald.service")
	mariadbRestart  = m.RestartUnit("mariadb.service")

	// Shared with the stacks.
	daemonReload   = stack.DaemonReload
	nginxReload    = stack.NginxReload
	fail2banReload = stack.Fail2banRestart
	enabled        = stack.Enabled
)

const (
	tmpfilesPath = "/etc/tmpfiles.d/trellis.conf"
	sysusersPath = "/etc/sysusers.d/trellis.conf"
	keyringDir   = "/etc/apt/keyrings"
)

// Repo adds a third-party apt repository and its signing key.
func (b *builder) Repo(r stack.AptRepo) {
	b.origins = append(b.origins, r.Origin)
	keyring := keyringDir + "/" + r.KeyFile
	key := m.NewDownload(keyring, r.KeyURL, 0o644).InPhase(m.PhaseRepos)
	key.Download.Fingerprints = r.Fingerprints
	key.Notify = []m.Notify{aptUpdate}
	sources := b.Render("apt/source.sources", map[string]string{
		"URI": r.URI, "Suite": r.Suite, "Components": r.Components, "Keyring": keyring,
	})
	b.Add(key, m.NewRootFile("/etc/apt/sources.list.d/trellis-"+r.Name+".sources", sources, 0o644, aptUpdate).InPhase(m.PhaseRepos))
}

func (b *builder) base() {
	if snap := b.in.Lock.AptSnapshot; snap != "" {
		b.Add(m.NewRootFile("/etc/apt/apt.conf.d/50trellis-snapshot",
			"// Managed by Trellis: pin the Ubuntu archive to snapshot.ubuntu.com.\nAPT::Snapshot \""+snap+"\";\n",
			0o644, aptUpdate).InPhase(m.PhaseRepos))
	}

	b.Pkg("ca-certificates", "curl", "git", "gnupg", "openssl", "unzip", "nftables", "fail2ban", "python3-systemd")
	b.Pkg("zstd") // databases travel compressed (trellis pull, db export)
	b.Pkg(b.env.Server.Packages...)

	b.users()
	b.ssh()
	b.firewall()
	b.fail2ban()
	b.mail()
	b.swap()

	b.Add(
		m.NewRootFile("/etc/systemd/journald.conf.d/50-trellis.conf", b.Render("journald/journald.conf", nil), 0o644, journaldRestart),
		// First, before packages: services read the timezone when they
		// start, and apt starts them on install (MariaDB's system_time_zone).
		m.NewExec("timezone", []string{"timedatectl", "set-timezone", b.env.Server.Timezone}, b.env.Server.Timezone).InPhase(m.PhaseRepos),
		m.NewService("nftables.service", enabled, true),
		m.NewService("fail2ban.service", enabled, true),
	)
}

type siteDirs struct {
	Name   string
	Shared []string
}

func (b *builder) users() {
	var sites []siteDirs
	for _, s := range b.env.Sites {
		sd := siteDirs{Name: s.Name}
		for _, w := range s.Writable {
			sd.Shared = append(sd.Shared, sharedName(w))
		}
		sites = append(sites, sd)
	}
	type user struct{ Name, Group string }
	users := []user{{"admin", "admin"}, {"web", "www-data"}}
	data := map[string]any{"Sites": sites, "Users": users}
	b.Add(
		m.NewRootFile(sysusersPath, b.Render("users/sysusers.conf", data), 0o644, sysusersApply).InPhase(m.PhaseIdentity),
		m.NewRootFile(tmpfilesPath, b.Render("users/tmpfiles.conf", data), 0o644, tmpfilesApply).InPhase(m.PhaseIdentity),
	)

	// Shell startup files from /etc/skel (sysusers doesn't copy them),
	// copied as the user so they own them; existing files are kept.
	for _, u := range users {
		skel := `for f in .bashrc .profile .bash_logout; do [ -e "/home/` + u.Name + `/$f" ] || cp "/etc/skel/$f" "/home/` + u.Name + `/$f"; done`
		b.Add(m.NewExec("skel:"+u.Name, []string{"runuser", "-u", u.Name, "--", "/bin/sh", "-c", skel}, "1").InPhase(m.PhaseFiles))
	}

	admins := b.keys(b.env.Access.Admins, "access.admins")
	if len(admins) == 0 && len(b.errs) == 0 && b.env.Name != config.DevelopmentEnv {
		b.Errorf("access.admins has no SSH keys (you would be locked out)")
	}
	b.Add(
		m.NewFile("/home/admin/.ssh/authorized_keys", authorizedKeys(admins), 0o600, "admin", "admin"),
		m.NewFile("/root/.ssh/authorized_keys", authorizedKeys(admins), 0o600, "root", "root"),
	)
	// Admins can always deploy: they're root.
	web := slices.Clone(admins)
	for _, k := range b.keys(b.env.Access.Deploy, "access.deploy") {
		if !slices.ContainsFunc(web, func(h string) bool { return access.Blob(h) == access.Blob(k) }) {
			web = append(web, k)
		}
	}
	b.Add(m.NewFile("/home/web/.ssh/authorized_keys", authorizedKeys(web), 0o600, "web", "www-data"))
}

// sudoers writes who may use sudo. It comes after the stacks, which say
// what web may run as root (WebSudo): exactly what deploys need.
func (b *builder) sudoers() {
	// Admins log in as admin (passwordless sudo) or as root, with the same
	// keys: a sudo password would protect nothing that root login doesn't
	// bypass. The CLI provisions as root.
	sudoers := "# Managed by Trellis.\nadmin ALL=(ALL) NOPASSWD:ALL\n"
	if len(b.sudo) > 0 {
		sudoers += "web ALL=(root) NOPASSWD: " + strings.Join(b.sudo, ", ") + "\n"
	}
	b.Add(m.NewRootFile("/etc/sudoers.d/90-trellis", sudoers, 0o440).WithValidate("visudo", "-cf", "%s"))
}

// sharedName maps a writable release path to its directory under shared/.
func sharedName(p string) string { return config.SharedName(p) }

// keys resolves key references to their SSH keys (age keys only decrypt
// secrets).
func (b *builder) keys(refs []string, where string) []string {
	keys, errs := access.ResolveKeys(refs, b.in.Project)
	for _, err := range errs {
		b.Errorf("%s: %v", where, err)
	}
	return access.SSH(keys)
}

func authorizedKeys(keys []string) string {
	return "# Managed by Trellis.\n" + strings.Join(keys, "\n") + "\n"
}

func (b *builder) ssh() {
	conf := b.Render("ssh/sshd.conf", nil)
	// 10- sorts before cloud-init's 50-cloud-init.conf; sshd uses the first
	// value it sees for each keyword.
	b.Add(m.NewRootFile("/etc/ssh/sshd_config.d/10-trellis.conf", conf, 0o644, sshReload))
}

func (b *builder) firewall() {
	ssh := b.env.Server.SSH
	data := map[string]any{
		"SSHRateLimit": ssh.RateLimit != nil && *ssh.RateLimit,
		"SSHAny":       false,
		"HTTP3":        b.anySSL(),
	}
	var v4, v6 []string
	for _, a := range ssh.AllowFrom {
		if a == "any" {
			data["SSHAny"] = true
			continue
		}
		ip := net.ParseIP(a)
		if ip == nil {
			ip, _, _ = net.ParseCIDR(a)
		}
		if ip.To4() != nil {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	data["SSHAllow4"], data["SSHAllow6"] = v4, v6
	var tcp, udp []string
	for _, a := range b.env.Server.Firewall.Allow {
		p, _ := config.ParsePort(a) // validated
		if p.Proto == "udp" {
			udp = append(udp, p.Ports)
		} else {
			tcp = append(tcp, p.Ports)
		}
	}
	data["AllowTCP"], data["AllowUDP"] = tcp, udp

	b.Add(m.NewRootFile("/etc/nftables.conf", b.Render("nftables/nftables.conf", data), 0o755, nftReload))
}

// fail2ban bans repeated SSH failures. Stacks add their own jails.
func (b *builder) fail2ban() {
	b.Add(m.NewRootFile("/etc/fail2ban/jail.d/trellis.local", b.Render("fail2ban/jail.local", nil), 0o644, fail2banReload))
}

func (b *builder) mail() {
	if domain := MailpitDomain(b.env); domain != "" {
		b.mailpit(domain)
		return
	}
	mail := b.env.Server.Mail
	if mail == nil {
		return
	}
	host, port, err := net.SplitHostPort(mail.SMTP)
	if err != nil {
		host, port = mail.SMTP, "587"
	}
	if _, err := strconv.Atoi(port); err != nil {
		b.Errorf("mail.smtp: invalid port in %q", mail.SMTP)
	}
	from := mail.From
	if from == "" {
		from = "admin@" + b.env.ServerName()
	}
	// msmtp-mta provides /usr/sbin/sendmail for cron, unattended-upgrades
	// and anything else that expects it.
	b.Pkg("msmtp", "msmtp-mta")
	domain := from[strings.LastIndex(from, "@")+1:]
	conf := b.Render("mail/msmtprc", map[string]string{
		"Host": host, "Port": port,
		"User":     b.Secret(mail.User, "mail.user"),
		"Password": b.Secret(mail.Password, "mail.password"),
		"From":     from,
		"Domain":   domain,
	})
	// PHP-FPM runs as web:www-data and needs to read it to send mail.
	b.Add(m.NewFile("/etc/msmtprc", conf, 0o640, "root", "www-data").AsSensitive())
}

const swapUnit = "/etc/systemd/system/swapfile.swap"

// swap adds a swapfile. Small servers otherwise run out of memory during
// package installs, composer runs or MariaDB spikes. The size depends on
// the server's memory, so the script decides it there; it only creates
// /swapfile when missing and never resizes one.
func (b *builder) swap() {
	size := string(b.env.Server.Swap)
	if size == config.Off {
		return
	}
	create := `mem=$(awk '/^MemTotal:/ {print int($2/1024)}' /proc/meminfo); s=$(( mem < 2048 ? mem : 2048 )); [ "$s" -ge 512 ] || s=512; size="${s}M"`
	guard := `[ ! -e /swapfile ] && [ -z "$(swapon --noheadings --show=NAME)" ]`
	if size != "auto" {
		create = "size=" + size
		guard = "[ ! -e /swapfile ]"
	}
	script := "set -e\nif " + guard + "; then\n  " + create + "\n  fallocate -l \"$size\" /swapfile\n  chmod 600 /swapfile\n  mkswap /swapfile >/dev/null\nfi\nif [ -e /swapfile ]; then systemctl enable --now swapfile.swap; fi\n"
	b.Add(
		m.NewRootFile(swapUnit, "# Managed by Trellis.\n[Unit]\nDescription=Trellis swap file\nConditionPathExists=/swapfile\n\n[Swap]\nWhat=/swapfile\n\n[Install]\nWantedBy=swap.target\n", 0o644, daemonReload),
		m.NewExec("swapfile", []string{"/bin/sh", "-c", script}, size),
	)
}

// anySSL reports whether any site on this node serves HTTPS.
func (b *builder) anySSL() bool {
	for _, s := range b.env.Sites {
		if s.HTTPS.On() {
			return true
		}
	}
	return false
}

// autoUpdates configures unattended-upgrades (auto_updates), which runs
// from apt-daily-upgrade.timer. It comes after every repository is added.
//
// Off only stops the nightly run: package lists stay current, so plans
// can report waiting updates, and `trellis server update` installs what
// "all" would. The distro's own config (50unattended-upgrades) covers
// its security updates (and on Debian, point releases); Trellis's file adds
// the distro's other bugfix updates (-updates) and the repositories
// Trellis set up, and keeps Trellis's config files when a package ships new defaults (which
// would otherwise hold the package back). Packages pinned in trellis.lock
// are left alone.
func (b *builder) autoUpdates() {
	mode := b.env.Server.AutoUpdates
	b.Pkg("unattended-upgrades")
	upgrade := "1"
	if mode == config.UpdatesOff {
		upgrade = "0"
	}
	b.Add(m.NewRootFile("/etc/apt/apt.conf.d/20auto-upgrades",
		"// Managed by Trellis.\nAPT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \""+upgrade+"\";\n", 0o644))

	var c strings.Builder
	label, _ := mode.MarshalYAML()
	fmt.Fprintf(&c, "// Managed by Trellis (auto_updates: %v).\n", label)
	if mode != config.UpdatesDistro {
		c.WriteString("Unattended-Upgrade::Origins-Pattern {\n")
		if b.distro == "ubuntu" {
			c.WriteString("\t\"origin=Ubuntu,archive=${distro_codename}-updates\";\n")
		} else {
			c.WriteString("\t\"origin=Debian,codename=${distro_codename}-updates\";\n")
		}
		for _, o := range slices.Compact(slices.Sorted(slices.Values(b.origins))) {
			fmt.Fprintf(&c, "\t\"origin=%s,codename=${distro_codename}\";\n", o)
		}
		c.WriteString("};\n")
	}
	c.WriteString("Dpkg::Options { \"--force-confdef\"; \"--force-confold\"; };\n")
	if pins := slices.Sorted(maps.Keys(b.in.Lock.Packages)); len(pins) > 0 {
		c.WriteString("// Pinned in trellis.lock.\nUnattended-Upgrade::Package-Blacklist {\n")
		for _, p := range pins {
			fmt.Fprintf(&c, "\t\"^%s$\";\n", regexp.QuoteMeta(p))
		}
		c.WriteString("};\n")
	}
	b.Add(m.NewRootFile("/etc/apt/apt.conf.d/52trellis-unattended-upgrades", c.String(), 0o644))
}
