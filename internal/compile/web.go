package compile

import (
	"crypto/tls"
	"io/fs"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/compile/keys"
	"github.com/roots/trellis-cli/v2/internal/config"
	m "github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/lock"
	hostbuilder "github.com/roots/trellis-cli/v2/internal/overlay/builder"
	"github.com/roots/trellis-cli/v2/internal/providers/acme"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

const certbotDeployHook = `#!/bin/sh
# Managed by Trellis: copy renewed certificates into /etc/nginx/ssl.
set -eu
name=$(basename "$RENEWED_LINEAGE")
install -m 0644 "$RENEWED_LINEAGE/fullchain.pem" "/etc/nginx/ssl/$name.crt"
install -m 0600 "$RENEWED_LINEAGE/privkey.pem" "/etc/nginx/ssl/$name.key"
systemctl reload nginx.service
`

const siteLogrotate = `# Managed by Trellis.
/srv/www/*/logs/*.log {
  daily
  rotate 14
  missingok
  notifempty
  compress
  delaycompress
  create 0640 web www-data
  sharedscripts
  postrotate
    systemctl kill --kill-whom=main --signal=USR1 nginx.service 2>/dev/null || true
  endscript
}
`

func (b *builder) web() {
	b.Repo(hostbuilder.AptRepo{
		Name: "nginx", URI: "https://nginx.org/packages/" + b.distro, Suite: b.codename, Components: "nginx",
		KeyFile: "nginx.asc", KeyData: keys.Nginx,
		Origin: "nginx",
	})
	b.Pkg("nginx")
	b.Add(m.NewRootFile("/etc/logrotate.d/trellis-sites", siteLogrotate, 0o644))

	fastcgi, anySSL, letsencrypt := false, false, false
	for _, s := range b.env.Sites {
		fastcgi = fastcgi || s.Cache
		anySSL = anySSL || s.HTTPS.On()
		letsencrypt = letsencrypt || s.HTTPS.Mode == config.HTTPSLetsEncrypt
	}
	b.Add(
		m.NewRootFile("/etc/nginx/nginx.conf", b.Render("nginx/nginx.conf", map[string]any{"FastCGICache": fastcgi}), 0o644, stack.NginxReload),
		m.NewRootFile("/etc/nginx/sites/00-no-default.conf", b.Render("nginx/no-default.conf", map[string]any{"AnySSL": anySSL}), 0o644, stack.NginxReload),
		m.NewAbsentFile("/etc/nginx/conf.d/default.conf", stack.NginxReload),
		m.NewUnit("nginx.service", stack.Enabled, true),
	)
	if letsencrypt {
		b.Pkg("certbot")
		b.Add(m.NewRootFile("/etc/letsencrypt/renewal-hooks/deploy/trellis", certbotDeployHook, 0o755))
	}
	for _, s := range b.env.Sites {
		b.certificate(s)
	}
}

func (b *builder) sites() {
	byType := map[string][]config.Site{}
	for _, s := range b.env.Sites {
		byType[s.Type] = append(byType[s.Type], s)
	}
	for _, t := range config.SiteTypes {
		sites := byType[t]
		if len(sites) == 0 {
			continue
		}
		st := stacks.Get(t)
		st.Server(b, sites)
		for _, s := range sites {
			st.Site(b, s)
		}
	}
}

func (b *builder) certificate(s config.Site) {
	certPath, keyPath := stack.CertPaths(s)
	switch {
	case s.HTTPS.Mode == config.HTTPSCustom:
		cert, key := b.ownCertificate(s)
		b.Add(
			m.NewRootFile(certPath, cert, 0o644, stack.NginxReload),
			m.NewFile(keyPath, key, 0o600, "root", "root", stack.NginxReload).AsSensitive(),
		)
	case s.HTTPS.Mode == config.HTTPSSelfSigned && b.env.Name == config.DevelopmentEnv && b.in.DevCerts[s.Name].Cert != "":
		c := b.in.DevCerts[s.Name]
		b.Add(
			m.NewRootFile(certPath, c.Cert, 0o644, stack.NginxReload),
			m.NewFile(keyPath, c.Key, 0o600, "root", "root", stack.NginxReload).AsSensitive(),
		)
	case s.HTTPS.On():
		spec := acme.CertSpec{
			Provider: acme.ProviderSelfSigned,
			Domains:  s.Domains(),
			CertPath: certPath,
			KeyPath:  keyPath,
		}
		if s.HTTPS.Mode == config.HTTPSLetsEncrypt {
			spec.Provider = acme.ProviderLetsEncrypt
			spec.Webroot = "/srv/www/acme"
			spec.EnableLink = "/etc/nginx/sites/" + s.Name + ".https.conf"
			spec.EnableTarget = "/etc/nginx/sites-available/" + s.Name + ".https.conf"
			if b.env.Server.Mail != nil {
				spec.Email = b.env.Server.Mail.From
			}
			if s.Multisite.Mode == "subdomains" {
				b.Warnf("%s: Let's Encrypt HTTP-01 can't issue wildcard certificates; subdomain sites need their own domains listed", s.Name)
			}
		}
		b.Add(acme.NewCert(s.Name, spec, stack.NginxReload))
	}
}

func (b *builder) ownCertificate(s config.Site) (cert, key string) {
	where := "sites." + s.Name + ".https"
	key = b.Secret(s.HTTPS.Key, where+".key")
	p := strings.TrimPrefix(s.HTTPS.Certificate, "file:")
	if b.in.Project == nil {
		b.Errorf("%s.certificate: no project directory", where)
		return "", key
	}
	data, err := fs.ReadFile(b.in.Project, p)
	if err != nil {
		b.Errorf("%s.certificate: %v", where, err)
		return "", key
	}
	if key != "" {
		if _, err := tls.X509KeyPair(data, []byte(key)); err != nil {
			b.Errorf("%s: %s and the key don't form a valid pair: %v", where, p, err)
		}
	}
	return string(data), key
}

func (b *builder) Tool(name, def string) stack.Tool {
	t, ok := b.in.Lock.Tools[name]
	if !ok {
		t.Version = def
	}
	if t.SHA256 == "" {
		b.Warnf("%s %s is not pinned in trellis.lock (run `trellis lock`)", name, t.Version)
	}
	return stack.Tool{URL: lock.ToolURL(name, t.Version), SHA256: t.SHA256}
}
