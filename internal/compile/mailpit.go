package compile

import (
	"slices"

	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/lock"
	m "github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/stack"
)

const (
	defaultMailpitVersion = "1.34.1"
	mailpitUnit           = "mailpit.service"
	// MailpitCert is the DevCerts key of Mailpit's certificate.
	MailpitCert = "mailpit"
)

// MailpitDomain is where development's mail catcher is: mail. and the
// first site's domain (https://mail.example.test). It's "" where mail is
// sent for real: outside development, or in a development with a
// server.mail of its own.
func MailpitDomain(e *config.Environment) string {
	if e.Name != config.DevelopmentEnv || e.Server.Mail != nil || len(e.Sites) == 0 {
		return ""
	}
	return "mail." + e.Sites[0].Domain
}

// mailpit catches development's mail. Everything that sends mail on the
// server (WordPress, WP-Cron, cron, unattended-upgrades) goes through
// msmtp, the system's sendmail; in development msmtp hands it to Mailpit,
// which keeps it for its web UI and sends nothing on.
func (b *builder) mailpit(domain string) {
	for _, s := range b.env.Sites {
		if slices.Contains(s.Domains(), domain) {
			b.Errorf("sites.%s: %s is development's mail catcher; give the site another domain", s.Name, domain)
		}
	}
	b.Pkg("msmtp", "msmtp-mta")
	conf := b.Render("mail/msmtprc-mailpit", map[string]string{"Domain": domain, "From": "wordpress@" + b.env.Sites[0].Domain})
	// No secrets in it, unlike a real relay's: every user's mail is caught.
	b.Add(m.NewRootFile("/etc/msmtprc", conf, 0o644))
	site := b.env.Sites[0].Domain
	b.Add(m.NewRootFile("/etc/msmtp-aliases", "# Managed by Trellis: local users' mail, as addresses Mailpit accepts.\n"+
		"root: root@"+site+"\nadmin: admin@"+site+"\nweb: web@"+site+"\ndefault: root@"+site+"\n", 0o644))

	restart := m.RestartUnit(mailpitUnit)
	b.Add(
		m.NewArchDownload("/usr/local/bin/mailpit", lock.ToolMember("mailpit"), 0o755, b.archTool("mailpit", defaultMailpitVersion), restart),
		m.NewRootFile("/etc/systemd/system/"+mailpitUnit, b.Render("systemd/mailpit.service", map[string]string{"Domain": domain}), 0o644, stack.DaemonReload, restart),
		m.NewService(mailpitUnit, stack.Enabled, true),
	)

	certPath, keyPath := "/etc/nginx/ssl/mailpit.crt", "/etc/nginx/ssl/mailpit.key"
	if c := b.in.DevCerts[MailpitCert]; c.Cert != "" {
		b.Add(
			m.NewRootFile(certPath, c.Cert, 0o644, stack.NginxReload),
			m.NewFile(keyPath, c.Key, 0o600, "root", "root", stack.NginxReload).AsSensitive(),
		)
	} else {
		b.Add(m.NewCert(MailpitCert, m.CertSelfSigned, []string{domain}, certPath, keyPath, stack.NginxReload))
	}
	b.Add(m.NewRootFile("/etc/nginx/sites/mailpit.conf", b.Render("nginx/mailpit.conf", map[string]string{
		"Domain": domain, "CertPath": certPath, "KeyPath": keyPath,
	}), 0o644, stack.NginxReload))
}

// archTool is a tool pinned per architecture in trellis.lock (see
// lock.ArchTool), as each architecture's download.
func (b *builder) archTool(name, def string) map[string]m.Source {
	t, ok := b.in.Lock.Tools[name]
	if !ok {
		t.Version = def
	}
	if !t.Pinned() {
		b.Warnf("%s %s is not pinned in trellis.lock (run `trellis lock`)", name, t.Version)
	}
	src := map[string]m.Source{}
	for _, arch := range lock.ToolArchs {
		src[arch] = m.Source{URL: lock.ToolArchURL(name, t.Version, arch), SHA256: t.Arch[arch]}
	}
	return src
}
