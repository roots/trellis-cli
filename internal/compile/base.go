package compile

import (
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/access"
	"github.com/roots/trellis-cli/v2/internal/apps/layout"
	"github.com/roots/trellis-cli/v2/internal/config"
	m "github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay"
	hostbuilder "github.com/roots/trellis-cli/v2/internal/overlay/builder"
	"github.com/roots/trellis-cli/v2/internal/overlay/modules"
	"github.com/roots/trellis-cli/v2/internal/stack"
)

var (
	aptUpdate      = overlay.AptUpdate
	mariadbRestart = m.RestartUnit("mariadb.service")
	daemonReload   = overlay.DaemonReload
	nginxReload    = stack.NginxReload
	fail2banReload = stack.Fail2banRestart
	enabled        = overlay.Enabled
)

var trellisLayout = layout.Config{
	Root:      "/srv/www",
	User:      "web",
	Group:     "www-data",
	Namespace: "trellis",
}

func (b *builder) base() {
	if snap := b.in.Lock.AptSnapshot; snap != "" {
		b.Add(m.NewRootFile("/etc/apt/apt.conf.d/50trellis-snapshot",
			"// Managed by Trellis: pin the Ubuntu archive to snapshot.ubuntu.com.\nAPT::Snapshot \""+snap+"\";\n",
			0o644, aptUpdate).InPhase(m.PhaseRepos))
	}

	// Base OS packages + Trellis Layer 3 packages (fail2ban, python3-systemd, zstd).
	b.Pkg("ca-certificates", "curl", "git", "gnupg", "openssl", "unzip", "fail2ban", "python3-systemd", "zstd")
	b.Pkg(b.env.Server.Packages...)

	modules.Timezone(b.hb, b.env.Server.Timezone)
	b.users()
	modules.SSH(b.hb)
	b.firewall()
	b.fail2ban()
	b.mail()
	modules.Swap(b.hb, string(b.env.Server.Swap))
	modules.Journald(b.hb)
}

func (b *builder) users() {
	admins := b.keys(b.env.Access.Admins, "access.admins")
	if len(admins) == 0 && len(b.errs) == 0 && b.env.Name != config.DevelopmentEnv {
		b.Errorf("access.admins has no SSH keys (you would be locked out)")
	}
	web := slices.Clone(admins)
	for _, k := range b.keys(b.env.Access.Deploy, "access.deploy") {
		if !slices.ContainsFunc(web, func(h string) bool { return access.Blob(h) == access.Blob(k) }) {
			web = append(web, k)
		}
	}
	modules.Identity(b.hb, modules.IdentityConfig{
		AdminUser:    "admin",
		AdminKeys:    admins,
		Passwordless: true,
		ExtraUsers: []modules.UserAccount{
			{Name: "web", Group: "www-data", Keys: web},
		},
	})
	layout.RegisterRoot(b.hb, trellisLayout)
	b.hb.Tmpfile("d /srv/www/acme 0755 root root -")
	for _, s := range b.env.Sites {
		var shared []string
		for _, w := range s.Writable {
			shared = append(shared, config.SharedName(w))
		}
		layout.AddAppDirs(b.hb, trellisLayout, s.Name, shared, true)
	}
}

func (b *builder) keys(refs []string, where string) []string {
	keys, errs := access.ResolveKeys(refs, b.in.Project)
	for _, err := range errs {
		b.Errorf("%s: %v", where, err)
	}
	return access.SSH(keys)
}

func (b *builder) firewall() {
	b.hb.AllowPort(hostbuilder.PortRule{Proto: "tcp", Ports: "80"})
	b.hb.AllowPort(hostbuilder.PortRule{Proto: "tcp", Ports: "443"})
	if b.anySSL() {
		b.hb.AllowPort(hostbuilder.PortRule{Proto: "udp", Ports: "443"})
	}
	for _, a := range b.env.Server.Firewall.Allow {
		p, _ := config.ParsePort(a)
		b.hb.AllowPort(hostbuilder.PortRule{Proto: p.Proto, Ports: p.Ports})
	}
	ssh := b.env.Server.SSH
	modules.Firewall(b.hb, modules.FirewallConfig{
		SSHAllowFrom: ssh.AllowFrom,
		SSHRateLimit: ssh.RateLimit != nil && *ssh.RateLimit,
	})
}

// fail2ban is a Layer 3 Trellis module (excluded from open core Layers 0-2).
func (b *builder) fail2ban() {
	b.Add(
		m.NewRootFile("/etc/fail2ban/jail.d/trellis.local", b.Render("fail2ban/jail.local", nil), 0o644, fail2banReload),
		m.NewUnit("fail2ban.service", enabled, true),
	)
}

// mail is a Layer 3 Trellis module (msmtp relay for PHP mail() / dev Mailpit).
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
	b.Pkg("msmtp", "msmtp-mta")
	domain := from[strings.LastIndex(from, "@")+1:]
	conf := b.Render("mail/msmtprc", map[string]string{
		"Host":     host,
		"Port":     port,
		"User":     b.Secret(mail.User, "mail.user"),
		"Password": b.Secret(mail.Password, "mail.password"),
		"From":     from,
		"Domain":   domain,
	})
	b.Add(m.NewFile("/etc/msmtprc", conf, 0o640, "root", "www-data").AsSensitive())
}

func (b *builder) anySSL() bool {
	for _, s := range b.env.Sites {
		if s.HTTPS.On() {
			return true
		}
	}
	return false
}

func (b *builder) autoUpdates() {
	modules.Updates(b.hb, string(b.env.Server.AutoUpdates), b.distro)
}
