package cli_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/probe"
)

// fakeNet answers lookups from dns and requests from sites (by URL), and
// records where requests went.
type fakeNet struct {
	dns   map[string][]string
	sites map[string]probe.Response
	sent  map[string]string // URL → address
}

func (n *fakeNet) LookupHost(_ context.Context, name string) ([]string, error) {
	if a, ok := n.dns[name]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Name: name, IsNotFound: true}
}

func (n *fakeNet) Get(_ context.Context, url, address string) probe.Response {
	if n.sent == nil {
		n.sent = map[string]string{}
	}
	n.sent[url] = address
	if r, ok := n.sites[url]; ok {
		return r
	}
	return probe.Response{Err: errors.New("connection refused")}
}

// testCA issues certificates the test's roots trust.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{Organization: []string{"Let's Encrypt"}},
		NotBefore: statusNow.AddDate(-1, 0, 0), NotAfter: statusNow.AddDate(5, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &testCA{cert, key}
}

func (ca *testCA) issue(t *testing.T, days int, domains ...string) []*x509.Certificate {
	t.Helper()
	return []*x509.Certificate{ca.sign(t, ca.cert, ca.key, days, domains...)}
}

func (ca *testCA) sign(t *testing.T, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, days int, domains ...string) *x509.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: domains[0], Organization: []string{"Trellis self-signed"}},
		DNSNames: domains, NotBefore: statusNow.AddDate(0, 0, -100), NotAfter: statusNow.AddDate(0, 0, days).Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return cert
}

// selfSigned is nginx's placeholder until there's a Let's Encrypt
// certificate.
func selfSigned(t *testing.T, domains ...string) []*x509.Certificate {
	t.Helper()
	return []*x509.Certificate{(&testCA{}).sign(t, nil, nil, 3650, domains...)}
}

// statusNow is what newEnv's clock says.
var statusNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// statusEnv is an applied production server with a deployed site and
// nothing wrong.
func statusEnv(t *testing.T) (*env, *testCA) {
	t.Helper()
	e := newEnv(t, "minimal")
	ca := newTestCA(t)
	e.roots = x509.NewCertPool()
	e.roots.AddCert(ca.cert)
	e.net = &fakeNet{
		dns: map[string][]string{"example.com": {"203.0.113.10"}, "www.example.com": {"203.0.113.10"}},
		sites: map[string]probe.Response{"https://example.com/": {Status: 200, Duration: 182 * time.Millisecond,
			Certificates: ca.issue(t, 70, "example.com", "www.example.com")}},
	}
	e.run("apply", "production", "--yes").want(t, 0, "generation 1")
	e.host.Files["/proc/uptime"] = &hosttest.File{Data: []byte("3600000 1\n")}
	e.host.Files["/proc/meminfo"] = &hosttest.File{Data: []byte("MemTotal: 2000000 kB\nMemAvailable: 1500000 kB\n")}
	e.host.Files["/"] = &hosttest.File{Mode: fs.ModeDir | 0o755}
	e.host.Outputs = map[string]string{
		"hostname -I":                   "203.0.113.10 10.0.0.4\n",
		"df -B1":                        "Mounted on 1B-blocks Avail\n/ 50000000000 40000000000\n",
		"systemctl list-units --failed": "",
		"readlink -- /srv/www/example.com/current": "releases/20261129120000-abc1234\n",
		"ls -1 -- /srv/www/example.com/releases":   "20261128120000-1111111\n20261129120000-abc1234\n",
	}
	return e, ca
}

func TestStatus(t *testing.T) {
	e, ca := statusEnv(t)
	r := e.run("status", "production")
	r.want(t, 0, "production  203.0.113.10", "✓ example.com  200 in 182ms · released 2 days ago (abc1234) · certificate valid for 70 days",
		"✓ trellis.yml  generation 1, applied just now · no changes", "✓ updates      none waiting", "✓ server       ubuntu-24.04 · up 41 days · disk 20% full · 1.5 GB of 2.0 GB memory free")
	if strings.ContainsAny(r.out, "✗!") {
		t.Errorf("problems on a healthy server:\n%s", r.out)
	}
	if got := e.net.sent["https://example.com/"]; got != "203.0.113.10" {
		t.Errorf("requested from %s", got)
	}

	// Every environment, without naming one: development's VM isn't
	// running, which isn't an error. Nothing else starts it.
	e.exec = noVM{e.ssh}
	r = e.run("status")
	r.want(t, 0, "development  VM trellis-example.com isn't running (`trellis up`)", "production  203.0.113.10")
	// So does trellis alone, in a project.
	if bare := e.run(); bare.out != r.out {
		t.Errorf("trellis alone:\n%s\nwant status:\n%s", bare.out, r.out)
	}
	e.exec = nil

	// What needs attention: errors first, with what helps, and exit 1.
	e.host.Outputs["systemctl list-units --failed"] = "php8.4-fpm.service loaded failed failed PHP\n"
	e.host.Outputs["df -B1"] = "Mounted on 1B-blocks Avail\n/ 50000000000 3000000000\n"
	e.host.Outputs["readlink -- /srv/www/example.com/current"] = "releases/20261129120000-abc1234\n"
	e.net.sites["https://example.com/"] = probe.Response{Status: 502, Duration: 12 * time.Millisecond, Certificates: ca.issue(t, 9, "example.com", "www.example.com")}
	delete(e.net.dns, "www.example.com")
	e.run("status", "production").want(t, 1,
		"✗ example.com", "https://example.com/ answers 502 Bad Gateway (`trellis logs production example.com`)",
		"the certificate expires in 9 days, and should have renewed at 30", "www.example.com doesn't resolve",
		"✗ server", "php8.4-fpm.service failed (`trellis logs production --server --level err`)", "/ is 94% full (3.0 GB free)")

	e.net.sites["https://example.com/"] = probe.Response{Status: 200, Certificates: ca.issue(t, -3, "example.com", "www.example.com")}
	e.run("status", "production").want(t, 1, "the certificate expired on 2026-11-28")

	// JSON has it all.
	e.net.sites["https://example.com/"] = probe.Response{Status: 502, Duration: 12 * time.Millisecond, Certificates: ca.issue(t, 9, "example.com", "www.example.com")}
	r = e.run("status", "production", "--json")
	var got struct {
		Version      int
		Environments []struct {
			State    string
			Problems []struct{ Level, Subject, Message, Hint string }
			Sites    []struct {
				Response struct{ Status int }
				Release  struct{ Commit string }
			}
		}
	}
	if err := json.Unmarshal([]byte(r.out), &got); err != nil {
		t.Fatalf("%v:\n%s", err, r.out)
	}
	env := got.Environments[0]
	if r.code != 1 || got.Version != 1 || env.State != "error" || len(env.Problems) != 5 || env.Problems[0].Level != "error" || env.Problems[4].Level != "warning" ||
		env.Sites[0].Response.Status != 502 || env.Sites[0].Release.Commit != "abc1234" {
		t.Errorf("exit %d, json:\n%s", r.code, r.out)
	}
}

// noVM has limactl say there's no such VM (and passes ssh on).
type noVM struct {
	ssh interface {
		Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error
	}
}

func (n noVM) Run(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if argv[0] == "limactl" {
		return nil
	}
	return n.ssh.Run(ctx, argv, stdin, stdout, stderr)
}

// Until DNS points at the server, there's no Let's Encrypt certificate:
// that's waiting, not failing, and the site is still asked of its server.
func TestStatusBeforeDNS(t *testing.T) {
	e, _ := statusEnv(t)
	e.net.dns = map[string][]string{"example.com": {"198.51.100.2"}}
	e.net.sites["https://example.com/"] = probe.Response{Status: 200, Certificates: selfSigned(t, "example.com", "www.example.com")}
	e.run("status", "production").want(t, 0, "! example.com", "example.com resolves to 198.51.100.2, not this server",
		"www.example.com doesn't resolve", "no Let's Encrypt certificate until DNS points at this server; then apply (`trellis apply production`)")
	if got := e.net.sent["https://example.com/"]; got != "203.0.113.10" {
		t.Errorf("requested from %s", got)
	}

	// With DNS here, it's an error.
	e.net.dns = map[string][]string{"example.com": {"203.0.113.10"}, "www.example.com": {"203.0.113.10"}}
	e.run("status", "production").want(t, 1, "✗ example.com", "no Let's Encrypt certificate yet")

	// A certificate for the wrong names isn't valid.
	e.net.sites["https://example.com/"] = probe.Response{Status: 200, Certificates: newTestCA(t).issue(t, 70, "other.test")}
	e.run("status", "production").want(t, 1, "the certificate isn't valid: ")
}

// What's been applied, against trellis.yml.
func TestStatusConfig(t *testing.T) {
	e, _ := statusEnv(t)
	path := filepath.Join(e.dir, "trellis.yml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), "redirects: [www.example.com]", "redirects: [www.example.com]\n        xmlrpc: true", 1))
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	e.run("status", "production").want(t, 0, "! trellis.yml", "not applied (`trellis plan production`)")

	if err := os.WriteFile(filepath.Join(e.dir, "secrets", "production.yml"), []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.run("status", "production").want(t, 0, "✓ example.com", "! trellis.yml", "not compared with the server")
}

// A server that can't be reached says why, and exits 1.
func TestStatusUnreachable(t *testing.T) {
	e, _ := statusEnv(t)
	e.ssh.UnknownHostKey = true
	e.run("status", "production").want(t, 1, "production  203.0.113.10", "✗", "Host key verification failed")

	// No project: trellis alone is help.
	e.dir = t.TempDir()
	e.run().want(t, 0, "Usage: trellis <command>")
	e.run("nonsense").want(t, 1, "unknown command")
}
