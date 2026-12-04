package ops

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/roots/trellis-cli/v2/internal/agent"
	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/devca"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/remote"
)

// Environment states in a status.
const (
	StateOK          = "ok"
	StateWarning     = "warning"     // problems, none of them errors
	StateError       = "error"       // at least one error
	StateUnreachable = "unreachable" // couldn't log in or ask the agent
	StateStopped     = "stopped"     // development's VM isn't running
	StateNoServer    = "no-server"   // no host in trellis.yml yet
)

// Problem levels.
const (
	LevelError   = "error"
	LevelWarning = "warning"
)

// Problem subjects other than sites.
const (
	SubjectConfig  = "trellis.yml"
	SubjectUpdates = "updates"
	SubjectServer  = "server"
)

// EnvStatus is one environment's status.
type EnvStatus struct {
	Environment string `json:"environment"`
	// Server is where it runs: its host, or development's VM.
	Server string `json:"server"`
	State  string `json:"state"`
	// Error is why the server couldn't be reached, with what to do (Hint).
	Error string `json:"error,omitempty"`
	Hint  string `json:"hint,omitempty"`

	System  *SystemStatus         `json:"system,omitempty"`
	Config  *ConfigStatus         `json:"config,omitempty"`
	Updates *UpdatesStatus        `json:"updates,omitempty"`
	Sites   []SiteReport          `json:"sites"`
	Applied *engine.AppliedStatus `json:"applied,omitempty"`
	// Problems are everything that needs attention, worst first.
	Problems []Problem `json:"problems"`
	// Records are the DNS records to set for domains that don't point at
	// the server yet.
	Records []DNSRecord `json:"dns_records,omitempty"`

	// VM reports that the server is development's VM.
	VM bool `json:"-"`
}

// SystemStatus is the server's health.
type SystemStatus struct {
	OS          string        `json:"os"`
	Uptime      int64         `json:"uptime"` // seconds
	Addresses   []string      `json:"addresses"`
	Memory      engine.Memory `json:"memory"`
	Disks       []engine.Disk `json:"disks"`
	FailedUnits []string      `json:"failed_units"`
}

// ConfigStatus compares trellis.yml with what the server last applied.
type ConfigStatus struct {
	// Checked reports that there's a plan: Changes is how many changes
	// applying trellis.yml would make.
	Checked bool `json:"checked"`
	Changes int  `json:"changes"`
	// Busy says what was running (an apply or a deploy) instead.
	Busy string `json:"busy,omitempty"`
	// Error is why trellis.yml couldn't be compiled or planned.
	Error string `json:"error,omitempty"`
}

// UpdatesStatus is the server's waiting package updates.
type UpdatesStatus struct {
	Waiting        []string `json:"waiting"`
	RebootRequired bool     `json:"reboot_required"`
	// Automatic is auto_updates: all, distro or off.
	Automatic string `json:"automatic"`
}

// SiteReport is a site as the server has it, and as this machine reaches
// it.
type SiteReport struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// HTTPS is the site's https mode (see config.HTTPS).
	HTTPS string `json:"https"`
	// Response is the server's answer to a request for URL (nil: there was
	// no address to send it to).
	Response    *Response    `json:"response,omitempty"`
	Certificate *CertReport  `json:"certificate,omitempty"`
	DNS         []DNSReport  `json:"dns"`
	Release     *ReleaseInfo `json:"release,omitempty"`
	// Mounted reports that the site's source is mounted (development), not
	// deployed.
	Mounted bool `json:"mounted,omitempty"`
}

// Response is a server's answer to a request.
type Response struct {
	// Address is the server address it went to.
	Address  string `json:"address"`
	Status   int    `json:"status,omitempty"`
	Location string `json:"location,omitempty"`
	// Millis is the time to the response's headers, connecting included.
	Millis int64  `json:"ms"`
	Error  string `json:"error,omitempty"`
}

// CertReport is the certificate the server sent.
type CertReport struct {
	Issuer     string    `json:"issuer"`
	NotAfter   time.Time `json:"not_after"`
	SelfSigned bool      `json:"self_signed"`
	// Error is why this machine doesn't trust it for every one of the
	// site's domains ("" when it does).
	Error string `json:"error,omitempty"`
}

// DNSReport is what a domain resolves to from this machine.
type DNSReport struct {
	Domain    string   `json:"domain"`
	Addresses []string `json:"addresses"`
	// Server reports that one of them is the server's.
	Server bool   `json:"server"`
	Error  string `json:"error,omitempty"`
}

// DNSRecord is a record to set so a domain points at the server.
type DNSRecord struct {
	Name  string `json:"name"`
	Type  string `json:"type"` // A or AAAA
	Value string `json:"value"`
}

// ReleaseInfo is the release a site serves.
type ReleaseInfo struct {
	ID     string    `json:"id"`
	Commit string    `json:"commit,omitempty"`
	Time   time.Time `json:"time,omitzero"`
	// Kept is how many releases the server keeps for rollbacks, this one
	// included.
	Kept int `json:"kept"`
}

// Problem is something that needs attention.
type Problem struct {
	Level string `json:"level"`
	// Subject is a site's name, or SubjectConfig, SubjectUpdates or
	// SubjectServer.
	Subject string `json:"subject"`
	Message string `json:"message"`
	// Hint is what to do: a command, when one helps.
	Hint string `json:"hint,omitempty"`
}

// OK reports whether nothing about env needs attention urgently: it was
// reached (or deliberately has no server running) without errors.
func (s *EnvStatus) OK() bool {
	return s.State != StateError && s.State != StateUnreachable
}

// Status reports environments, all at once. trellis.yml is compiled for
// each first, one at a time (decrypting secrets may ask for a passphrase):
// a compile error is reported, not fatal, as the server still has a status.
func Status(ctx context.Context, f *app.Factory, envs []string) ([]*EnvStatus, error) {
	p, err := f.Project()
	if err != nil {
		return nil, err
	}
	out := make([]*EnvStatus, len(envs))
	resolved := make([]*config.Environment, len(envs))
	manifests := make([]*manifest.Manifest, len(envs))
	compileErrs := make([]error, len(envs))
	for i, name := range envs {
		e, err := p.Config.Resolve(name)
		if err != nil {
			return nil, err
		}
		resolved[i] = e
		out[i] = &EnvStatus{Environment: name, Sites: []SiteReport{}, Problems: []Problem{}}
		if !hasServer(f, e) {
			continue
		}
		if c, err := f.Compile(name); err != nil {
			compileErrs[i] = err
		} else {
			manifests[i] = c.Manifest
		}
	}
	var wg sync.WaitGroup
	for i := range envs {
		wg.Go(func() { envStatus(ctx, f, out[i], resolved[i], manifests[i], compileErrs[i]) })
	}
	wg.Wait()
	return out, nil
}

// hasServer reports whether e has a server to ask: a host, development's
// VM, or one given with --host or --lima.
func hasServer(f *app.Factory, e *config.Environment) bool {
	return e.Host != "" || e.Name == config.DevelopmentEnv || f.Conn.Host != "" || f.Conn.Lima != ""
}

func envStatus(ctx context.Context, f *app.Factory, s *EnvStatus, e *config.Environment, m *manifest.Manifest, compileErr error) {
	if !hasServer(f, e) {
		s.State, s.Hint = StateNoServer, fmt.Sprintf("set environments.%s.host in trellis.yml", e.Name)
		return
	}
	ep, err := f.Endpoint(ctx, e, app.Admin)
	if err != nil {
		s.State, s.Error = StateUnreachable, err.Error()
		if e.Host == "" && f.Conn.Host == "" { // development's VM
			s.State, s.Server, s.VM, s.Hint = StateStopped, "VM "+f.DevVM(e), true, "trellis up"
		}
		return
	}
	s.Server, s.VM = ep.Target.Host, ep.VM
	if ep.VM {
		s.Server = "VM " + f.DevVM(e)
	}
	sess := f.SessionAt(ep)
	srv, err := sess.Connect(ctx, e)
	if err != nil {
		s.State, s.Error = StateUnreachable, err.Error()
		var le *remote.LoginError
		if errors.As(err, &le) {
			s.Hint = le.Hint()
		}
		return
	}
	st, plan, err := sess.Status(ctx, srv, m, siteNames(e))
	if err != nil {
		s.State, s.Error = StateUnreachable, err.Error()
		return
	}

	s.System = &SystemStatus{OS: st.OS, Uptime: st.Uptime, Addresses: st.Addresses, Memory: st.Memory, Disks: st.Disks, FailedUnits: st.FailedUnits}
	s.Applied = st.Applied
	s.Updates = &UpdatesStatus{Waiting: st.Upgradable, RebootRequired: st.RebootRequired, Automatic: string(e.Server.AutoUpdates)}
	if s.Updates.Waiting == nil {
		s.Updates.Waiting = []string{}
	}
	if s.Updates.Automatic == "" {
		s.Updates.Automatic = config.UpdatesAll
	}
	s.Config = &ConfigStatus{Busy: st.Busy}
	switch {
	case st.Busy != "":
	case compileErr != nil:
		s.Config.Error = compileErr.Error()
	case st.PlanError != "":
		s.Config.Error = st.PlanError
	case plan != nil:
		s.Config.Checked, s.Config.Changes = true, len(plan.Actions)
	}

	var addrs []string
	s.Sites, addrs = probeSites(ctx, f, e, ep, st)
	if !ep.VM {
		s.Records = dnsRecords(s.Sites, addrs)
	}
	s.Problems = problems(f, e, s)
	s.State = StateOK
	for _, p := range s.Problems {
		if p.Level == LevelError {
			s.State = StateError
			break
		}
		s.State = StateWarning
	}
}

func siteNames(e *config.Environment) []string {
	names := make([]string, len(e.Sites))
	for i, s := range e.Sites {
		names[i] = s.Name
	}
	return names
}

// probeSites looks up each site's domains and requests its URL from the
// server: from the address its domain resolves to when that's the
// server's, otherwise from the server's host (a site can be checked before
// DNS points at it). It returns the reports, and the addresses the server's
// host resolves to (none for a VM).
func probeSites(ctx context.Context, f *app.Factory, e *config.Environment, ep *app.Endpoint, st *agent.StatusResult) ([]SiteReport, []string) {
	server := map[string]bool{}
	for _, a := range st.Addresses {
		server[a] = true
	}
	var direct string
	var addrs []string
	if !ep.VM {
		addrs = []string{ep.Target.Host}
		if net.ParseIP(ep.Target.Host) == nil {
			addrs, _ = f.Net.LookupHost(ctx, ep.Target.Host)
		}
		for _, a := range addrs {
			server[a] = true
		}
		direct = preferIPv4(addrs)
	}
	roots := f.Roots
	if e.Name == config.DevelopmentEnv {
		roots = x509.NewCertPool()
		if ca, _ := devca.Load(f.CADir()); ca != nil {
			roots.AddCert(ca.Cert)
		}
	}
	reports := make([]SiteReport, len(e.Sites))
	var wg sync.WaitGroup
	for i, site := range e.Sites {
		wg.Go(func() { reports[i] = probeSite(ctx, f, site, server, direct, roots, st) })
	}
	wg.Wait()
	return reports, addrs
}

// dnsRecords are the records that point the domains that don't point at
// the server yet at addrs, the addresses Trellis reaches it at.
func dnsRecords(sites []SiteReport, addrs []string) []DNSRecord {
	var recs []DNSRecord
	for _, r := range sites {
		for _, d := range r.DNS {
			if d.Server {
				continue
			}
			for _, a := range addrs {
				ip := net.ParseIP(a)
				if ip == nil {
					continue
				}
				typ := "AAAA"
				if ip.To4() != nil {
					typ = "A"
				}
				recs = append(recs, DNSRecord{Name: d.Domain, Type: typ, Value: a})
			}
		}
	}
	return recs
}

func probeSite(ctx context.Context, f *app.Factory, site config.Site, server map[string]bool, direct string, roots *x509.CertPool, st *agent.StatusResult) SiteReport {
	scheme := "https"
	if !site.HTTPS.On() {
		scheme = "http"
	}
	r := SiteReport{Name: site.Name, URL: scheme + "://" + site.Domain + "/", HTTPS: site.HTTPS.Mode, DNS: make([]DNSReport, len(site.Domains()))}
	var wg sync.WaitGroup
	for i, d := range site.Domains() {
		wg.Go(func() {
			rep := DNSReport{Domain: d, Addresses: []string{}}
			addrs, err := f.Net.LookupHost(ctx, d)
			if err != nil {
				rep.Error = lookupError(err)
			} else {
				rep.Addresses = addrs
				rep.Server = slices.ContainsFunc(addrs, func(a string) bool { return server[a] })
			}
			r.DNS[i] = rep
		})
	}
	wg.Wait()
	for _, s := range st.Sites {
		if s.Name == site.Name {
			r.Mounted = s.Mounted
			if s.Current != "" {
				r.Release = &ReleaseInfo{ID: s.Current, Kept: s.Releases}
				r.Release.Time, r.Release.Commit = parseReleaseID(s.Current)
			}
		}
	}

	target := direct
	if r.DNS[0].Server {
		target = preferIPv4(slices.DeleteFunc(slices.Clone(r.DNS[0].Addresses), func(a string) bool { return !server[a] }))
	}
	if target == "" {
		return r
	}
	resp := f.Net.Get(ctx, r.URL, target)
	r.Response = &Response{Address: target, Status: resp.Status, Location: resp.Location, Millis: resp.Duration.Milliseconds()}
	if resp.Err != nil {
		r.Response.Error = resp.Err.Error()
	}
	if len(resp.Certificates) > 0 {
		r.Certificate = certReport(resp.Certificates, site.Domains(), roots, f.Now())
	}
	return r
}

// certReport describes the leaf of chain, and whether roots (nil: the
// system's) vouch for it for every domain.
func certReport(chain []*x509.Certificate, domains []string, roots *x509.CertPool, now time.Time) *CertReport {
	leaf := chain[0]
	c := &CertReport{Issuer: leaf.Issuer.CommonName, NotAfter: leaf.NotAfter, SelfSigned: bytes.Equal(leaf.RawIssuer, leaf.RawSubject)}
	if len(leaf.Issuer.Organization) > 0 {
		c.Issuer = leaf.Issuer.Organization[0]
	}
	inter := x509.NewCertPool()
	for _, ic := range chain[1:] {
		inter.AddCert(ic)
	}
	for _, d := range domains {
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: d, Roots: roots, Intermediates: inter, CurrentTime: now}); err != nil {
			c.Error = strings.TrimPrefix(err.Error(), "x509: ")
			break
		}
	}
	return c
}

// parseReleaseID reads a release ID (20061203150405-abc1234): when it was
// built and its commit.
func parseReleaseID(id string) (time.Time, string) {
	ts, commit, _ := strings.Cut(id, "-")
	t, err := time.Parse("20060102150405", ts)
	if err != nil {
		return time.Time{}, ""
	}
	return t, commit
}

func preferIPv4(addrs []string) string {
	for _, a := range addrs {
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil {
			return a
		}
	}
	if len(addrs) > 0 {
		return addrs[0]
	}
	return ""
}

// lookupError is a failed lookup, in a few words.
func lookupError(err error) string {
	var de *net.DNSError
	if errors.As(err, &de) {
		switch {
		case de.IsNotFound:
			return "doesn't resolve"
		case de.IsTimeout:
			return "lookup timed out"
		}
	}
	return err.Error()
}

// problems lists what needs attention in s, worst first.
func problems(f *app.Factory, e *config.Environment, s *EnvStatus) []Problem {
	var ps []Problem
	add := func(level, subject, hint, format string, args ...any) {
		ps = append(ps, Problem{Level: level, Subject: subject, Message: fmt.Sprintf(format, args...), Hint: hint})
	}
	env, dev := e.Name, e.Name == config.DevelopmentEnv
	now := f.Now()

	for _, r := range s.Sites {
		deployed := r.Release != nil || r.Mounted
		if !deployed && s.Applied != nil {
			add(LevelWarning, r.Name, fmt.Sprintf("trellis deploy %s %s", env, r.Name), "not deployed yet")
		}
		dnsOK := true
		for _, d := range r.DNS {
			hint := ""
			if dev {
				hint = "trellis up"
			}
			switch {
			case d.Error != "":
				add(LevelWarning, r.Name, hint, "%s %s", d.Domain, d.Error)
			case !d.Server:
				add(LevelWarning, r.Name, hint, "%s resolves to %s, not this server", d.Domain, strings.Join(d.Addresses, ", "))
			}
			dnsOK = dnsOK && d.Server
		}
		if resp := r.Response; resp != nil {
			switch {
			case resp.Error != "" && !dev && strings.Contains(resp.Error, "timeout"):
				port := "443"
				if r.HTTPS == "" || r.HTTPS == config.HTTPSOff {
					port = "80"
				}
				add(LevelError, r.Name, "", "no response from %s: %s (is port %s open in the provider's firewall?)", resp.Address, resp.Error, port)
			case resp.Error != "":
				add(LevelError, r.Name, "", "no response from %s: %s", resp.Address, resp.Error)
			case resp.Status >= 500:
				add(LevelError, r.Name, fmt.Sprintf("trellis logs %s %s", env, r.Name), "%s answers %d %s", r.URL, resp.Status, http.StatusText(resp.Status))
			case resp.Status >= 400 && resp.Status != http.StatusUnauthorized && deployed:
				add(LevelWarning, r.Name, "", "%s answers %d %s", r.URL, resp.Status, http.StatusText(resp.Status))
			}
		}
		if c := r.Certificate; c != nil {
			days := int(c.NotAfter.Sub(now).Hours() / 24)
			switch {
			case r.HTTPS == config.HTTPSSelfSigned && dev:
				switch {
				case strings.Contains(c.Error, "unknown authority"):
					add(LevelWarning, r.Name, "trellis up", "its certificate is signed by another development CA, not this machine's")
				case c.Error != "":
					add(LevelWarning, r.Name, "trellis up", "its certificate isn't valid here: %s", c.Error)
				}
			case r.HTTPS == config.HTTPSSelfSigned:
			case now.After(c.NotAfter):
				add(LevelError, r.Name, "", "the certificate expired on %s", c.NotAfter.Format(time.DateOnly))
			case c.Error == "" && r.HTTPS == config.HTTPSLetsEncrypt && days < 20:
				add(LevelWarning, r.Name, fmt.Sprintf("trellis logs %s --server --grep certbot", env), "the certificate expires in %d days, and should have renewed at 30", days)
			case c.Error == "" && days < 30:
				add(LevelWarning, r.Name, "", "the certificate expires in %d days: replace it (https.certificate)", days)
			case c.Error == "":
			case r.HTTPS == config.HTTPSLetsEncrypt && c.SelfSigned && !dnsOK:
				add(LevelWarning, r.Name, fmt.Sprintf("trellis apply %s", env), "no Let's Encrypt certificate until DNS points at this server; then apply")
			case r.HTTPS == config.HTTPSLetsEncrypt && c.SelfSigned:
				add(LevelError, r.Name, fmt.Sprintf("trellis apply %s", env), "no Let's Encrypt certificate yet")
			default:
				add(LevelError, r.Name, "", "the certificate isn't valid: %s", c.Error)
			}
		}
	}

	fit := checkServer(e, s.System.OS, s.System.Memory.Total)
	if fit != nil {
		add(LevelError, SubjectServer, fit.Hint, "%s", fit.Message)
	}
	switch c := s.Config; {
	case c.Busy != "":
	case c.Error != "" && fit != nil: // the plan failed for the same reason
	case c.Error != "":
		add(LevelWarning, SubjectConfig, "", "not compared with the server: %s", c.Error)
	case s.Applied == nil:
		add(LevelWarning, SubjectConfig, fmt.Sprintf("trellis apply %s", env), "never applied")
	case s.Applied.Failed:
		add(LevelError, SubjectConfig, fmt.Sprintf("trellis apply %s", env), "the last apply failed")
	case c.Changes > 0:
		add(LevelWarning, SubjectConfig, fmt.Sprintf("trellis plan %s", env), "%d %s not applied", c.Changes, plural(c.Changes, "change", "changes"))
	}

	if u := s.Updates; u.RebootRequired {
		add(LevelWarning, SubjectUpdates, fmt.Sprintf("trellis server reboot %s", env), "a reboot is needed to finish installing updates")
	}
	if u := s.Updates; len(u.Waiting) > 0 && u.Automatic == config.UpdatesOff {
		add(LevelWarning, SubjectUpdates, fmt.Sprintf("trellis server update %s", env), "%d %s waiting, and automatic updates are off", len(u.Waiting), plural(len(u.Waiting), "update", "updates"))
	}

	for _, u := range s.System.FailedUnits {
		add(LevelError, SubjectServer, fmt.Sprintf("trellis logs %s --server --level err", env), "%s failed", u)
	}
	for _, d := range s.System.Disks {
		if d.Size == 0 {
			continue
		}
		used := 100 - int(d.Free*100/d.Size)
		switch {
		case used >= 97 || d.Free < 1<<30 && d.Size > 4<<30:
			add(LevelError, SubjectServer, "", "%s is %d%% full (%s free)", d.Path, used, Bytes(d.Free))
		case used >= 90:
			add(LevelWarning, SubjectServer, "", "%s is %d%% full (%s free)", d.Path, used, Bytes(d.Free))
		}
	}
	if m := s.System.Memory; m.Total > 0 && m.Available*10 < m.Total {
		add(LevelWarning, SubjectServer, "", "only %s of %s memory available", Bytes(m.Available), Bytes(m.Total))
	}

	slices.SortStableFunc(ps, func(a, b Problem) int {
		if a.Level == b.Level {
			return 0
		}
		if a.Level == LevelError {
			return -1
		}
		return 1
	})
	if ps == nil {
		ps = []Problem{}
	}
	return ps
}

// Bytes is a size for people: 1.2 GB, 512 MB.
func Bytes(n uint64) string {
	const unit = 1000
	if n < unit*unit {
		return fmt.Sprintf("%d KB", n/unit)
	}
	v, units := float64(n)/(unit*unit), []string{"MB", "GB", "TB"}
	i := 0
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	if v < 10 {
		return fmt.Sprintf("%.1f %s", v, units[i])
	}
	return fmt.Sprintf("%.0f %s", v, units[i])
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
