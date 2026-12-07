package ops

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/providers/acme"
)

// certFailure explains a Let's Encrypt certificate that couldn't be issued
// because its domains don't point at the server yet: a fresh server's
// usual state, before DNS is switched to it. Other errors pass through.
func certFailure(ctx context.Context, f *app.Factory, t *Target, err error) error {
	msg := err.Error()
	i := strings.Index(msg, "acme/cert:")
	prefixLen := len("acme/cert:")
	if i < 0 {
		i = strings.Index(msg, "cert:")
		prefixLen = len("cert:")
	}
	if i < 0 || f.Net == nil {
		return err
	}
	name, _, ok := strings.Cut(msg[i+prefixLen:], ":")
	if !ok {
		return err
	}
	var cert *acme.CertSpec
	for i := range t.Compiled.Manifest.Resources {
		r := &t.Compiled.Manifest.Resources[i]
		if r.Kind == acme.KindCert && r.Name == name {
			var s acme.CertSpec
			if r.DecodeSpec(&s) == nil {
				cert = &s
			}
		}
	}
	if cert == nil || cert.Provider != acme.ProviderLetsEncrypt {
		return err
	}
	host := t.server.Target.Host
	addrs := []string{host}
	if net.ParseIP(host) == nil {
		addrs, _ = f.Net.LookupHost(ctx, host)
	}
	var away []string
	for _, d := range cert.Domains {
		got, lerr := f.Net.LookupHost(ctx, d)
		if lerr != nil || !slices.ContainsFunc(got, func(a string) bool { return slices.Contains(addrs, a) }) {
			away = append(away, d)
		}
	}
	if len(away) == 0 {
		return err
	}
	verb := "points"
	if len(away) > 1 {
		verb = "point"
	}
	return &app.Error{
		Message: fmt.Sprintf("%s: Let's Encrypt can't issue the certificate for %s until %s %s at this server",
			t.Environment, joinAnd(away), map[bool]string{true: "it", false: "they"}[len(away) == 1], verb),
		Hint: fmt.Sprintf("everything else is applied, and a placeholder certificate serves the site until then. Set the DNS records `trellis status %s` lists, then apply again", t.Environment),
		Err:  err,
	}
}

// joinAnd joins a, b and c.
func joinAnd(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}
