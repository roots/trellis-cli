// Package scaffold writes the trellis.yml a project starts with (trellis
// new and init). It's pure: the use cases decide what goes in it.
package scaffold

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"

	"go.yaml.in/yaml/v3"
	"golang.org/x/net/publicsuffix"

	"github.com/roots/trellis-cli/v2/internal/config"
)

// Environments are the environments a new project has, in order.
var Environments = []string{config.DevelopmentEnv, "staging", "production"}

// Domains are a site's name and its domain in each environment.
type Domains struct {
	Site       string // the site's name in trellis.yml
	Production string
	Staging    string
	Dev        string
}

// ForEnv returns the site's domain in env.
func (d Domains) ForEnv(env string) string {
	switch env {
	case config.DevelopmentEnv:
		return d.Dev
	case "staging":
		return d.Staging
	}
	return d.Production
}

// DomainsFor derives a site's domains from its production domain:
// example.com is example.test in development and staging.example.com in
// staging. The site is named after the domain without www.
func DomainsFor(domain string) (Domains, error) {
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if !config.IsDomain(domain) || !strings.Contains(domain, ".") || strings.HasPrefix(domain, "*.") {
		return Domains{}, fmt.Errorf("%q isn't a domain name (like example.com)", domain)
	}
	site := strings.TrimPrefix(domain, "www.")
	suffix, _ := publicsuffix.PublicSuffix(site)
	name := strings.TrimSuffix(site, "."+suffix)
	if name == site || name == "" {
		return Domains{}, fmt.Errorf("%q is a public suffix, not a site's domain (like example.%s)", domain, suffix)
	}
	return Domains{Site: site, Production: domain, Staging: "staging." + site, Dev: name + ".test"}, nil
}

// Spec is what a new trellis.yml says.
type Spec struct {
	Domains Domains
	// Branch is what deploys build; Repo (optional) is where the site's
	// code lives, for people cloning it.
	Branch, Repo string
	PHP          string
	// Admin is the access reference for admins and deploys: file:<path>
	// or github:<user>.
	Admin string
	// Recipient is an age public key for access.recipients, for when the
	// admin's SSH key can't decrypt secrets; RecipientNote says whose.
	Recipient, RecipientNote string
}

var trellisYML = template.Must(template.New("trellis.yml").Funcs(template.FuncMap{"q": quote}).Parse(
	`# yaml-language-server: $schema={{.Schema}}
# The sites Trellis runs and deploys, and the servers they run on. Each
# environment overrides the top level, key by key. trellis check validates
# it; editors complete it from the schema above.
version: 1

server:
  php:
    version: {{q .PHP}}

# Admins log in to servers as root and can decrypt secrets/; deploy keys
# log in as web. Each is github:<user>, file:<path> or a public key.
access:
  admins: [{{q .Admin}}]
  deploy: [{{q .Admin}}]
{{- if .Recipient}}
  # {{.RecipientNote}}
  recipients: [{{q .Recipient}}]
{{- end}}

sites:
  {{q .Domains.Site}}:
    branch: {{q .Branch}}
{{- if .Repo}}
    repo: {{q .Repo}}
{{- end}}

environments:
  development:
    sites:
      {{q .Domains.Site}}:
        domain: {{q .Domains.Dev}}

  staging:
    # host: the server's IP address or hostname
    sites:
      {{q .Domains.Site}}:
        domain: {{q .Domains.Staging}}

  production:
    # host: the server's IP address or hostname
    sites:
      {{q .Domains.Site}}:
        domain: {{q .Domains.Production}}
`))

// TrellisYML renders s.
func TrellisYML(s Spec) []byte {
	var buf bytes.Buffer
	if err := trellisYML.Execute(&buf, struct {
		Spec
		Schema string
	}{s, config.SchemaID}); err != nil {
		panic(err) // the template and its data are fixed
	}
	return buf.Bytes()
}

// quote writes s as a YAML scalar, quoted only when it needs to be.
func quote(s string) string {
	b, err := yaml.Marshal(s)
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(b))
}
