package compile

import (
	"crypto/tls"
	"io/fs"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/lock"
	m "github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stacks"
)

// nginxFingerprints are the keys in https://nginx.org/keys/nginx_signing.key
// (as published on nginx.org/en/linux_packages.html).
var nginxFingerprints = []string{
	"8540A6F18833A80E9C1653A42FD21310B49F6B46",
	"573BFD6B3D8FBC641079A6ABABF5BD827BD9BF62",
	"9E9BE90EACBCDE69FE9B204CBCDCD8A38D88A2B3",
}

// certbotDeployHook installs renewed certificates where nginx expects them.
const certbotDeployHook = `#!/bin/sh
# Managed by Trellis: copy renewed certificates into /etc/nginx/ssl.
set -eu
name=$(basename "$RENEWED_LINEAGE")
install -m 0644 "$RENEWED_LINEAGE/fullchain.pem" "/etc/nginx/ssl/$name.crt"
install -m 0600 "$RENEWED_LINEAGE/privkey.pem" "/etc/nginx/ssl/$name.key"
systemctl reload nginx.service
`

// siteLogrotate rotates every site's nginx logs. nginx reopens its logs on
// USR1 to the master process.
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

// web compiles what every site shares: nginx from nginx.org, and each
// site's certificate. What nginx does for a site comes from its stack.
func (b *builder) web() {
	b.Repo(stack.AptRepo{
		Name: "nginx", URI: "https://nginx.org/packages/" + b.distro, Suite: b.codename, Components: "nginx",
		KeyURL: "https://nginx.org/keys/nginx_signing.key", KeyFile: "nginx.asc", Fingerprints: nginxFingerprints,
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
		m.NewService("nginx.service", stack.Enabled, true),
	)
	if letsencrypt {
		b.Pkg("certbot")
		b.Add(m.NewRootFile("/etc/letsencrypt/renewal-hooks/deploy/trellis", certbotDeployHook, 0o755))
	}
	for _, s := range b.env.Sites {
		b.certificate(s)
	}
}

// sites compiles every site through its type's stack: once per type for
// what the server needs, then once per site.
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

// certificate adds the site's TLS certificate: issued (Let's Encrypt or
// self-signed) or the site's own.
func (b *builder) certificate(s config.Site) {
	certPath, keyPath := stack.CertPaths(s)
	switch {
	case s.HTTPS.Mode == config.HTTPSCustom:
		// The site's own certificate: plain files, nothing to issue.
		cert, key := b.ownCertificate(s)
		b.Add(
			m.NewRootFile(certPath, cert, 0o644, stack.NginxReload),
			m.NewFile(keyPath, key, 0o600, "root", "root", stack.NginxReload).AsSensitive(),
		)
	case s.HTTPS.Mode == config.HTTPSSelfSigned && b.env.Name == config.DevelopmentEnv && b.in.DevCerts[s.Name].Cert != "":
		// Signed by your machine's development CA, which your browser
		// trusts.
		c := b.in.DevCerts[s.Name]
		b.Add(
			m.NewRootFile(certPath, c.Cert, 0o644, stack.NginxReload),
			m.NewFile(keyPath, c.Key, 0o600, "root", "root", stack.NginxReload).AsSensitive(),
		)
	case s.HTTPS.On():
		provider := m.CertSelfSigned
		email := ""
		if s.HTTPS.Mode == config.HTTPSLetsEncrypt {
			provider = m.CertLetsEncrypt
			if b.env.Server.Mail != nil {
				email = b.env.Server.Mail.From
			}
			if s.Multisite.Mode == "subdomains" {
				b.Warnf("%s: Let's Encrypt HTTP-01 can't issue wildcard certificates; subdomain sites need their own domains listed", s.Name)
			}
		}
		cert := m.NewCert(s.Name, provider, s.Domains(), certPath, keyPath, stack.NginxReload)
		cert.Cert.Email = email
		b.Add(cert)
	}
}

// ownCertificate reads a site's own certificate (https: {certificate, key})
// and checks that it parses and matches the key, so a mismatched pair fails
// here rather than at nginx -t on the server.
func (b *builder) ownCertificate(s config.Site) (cert, key string) {
	where := "sites." + s.Name + ".https"
	key = b.Secret(s.HTTPS.Key, where+".key")
	path := strings.TrimPrefix(s.HTTPS.Certificate, "file:")
	if b.in.Project == nil {
		b.Errorf("%s.certificate: no project directory", where)
		return "", key
	}
	data, err := fs.ReadFile(b.in.Project, path)
	if err != nil {
		b.Errorf("%s.certificate: %v", where, err)
		return "", key
	}
	if key != "" {
		if _, err := tls.X509KeyPair(data, []byte(key)); err != nil {
			b.Errorf("%s: %s and the key don't form a valid pair: %v", where, path, err)
		}
	}
	return string(data), key
}

// Tool is a download pinned in trellis.lock.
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
