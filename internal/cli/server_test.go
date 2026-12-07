package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/trellistest"
)

func TestServerReboot(t *testing.T) {
	e, _ := statusEnv(t)
	boot := string(e.host.Files["/proc/sys/kernel/random/boot_id"].Data)

	// It asks first: without a terminal, only --yes goes ahead.
	e.run("server", "reboot", "production").want(t, 3, "Reboot production's server (203.0.113.10)?", "pass --yes")
	if e.host.Reboots != 0 {
		t.Fatal("rebooted without asking")
	}

	r := e.run("server", "reboot", "production", "--yes")
	r.want(t, 0, "203.0.113.10 is back", "production · 203.0.113.10", "✓ server")
	if e.host.Reboots != 1 || string(e.host.Files["/proc/sys/kernel/random/boot_id"].Data) == boot {
		t.Errorf("reboots %d", e.host.Reboots)
	}
	// The shared connection is closed before the server goes.
	if !strings.Contains(strings.Join(e.ssh.Calls, "\n"), "root@203.0.113.10 -O exit") {
		t.Errorf("shared connection left open: %q", e.ssh.Calls)
	}

	r = e.run("server", "reboot", "production", "--yes", "--json")
	var got struct {
		Rebooted struct{ Environment, Server, State string }
		Status   struct{ State string }
	}
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.Rebooted.State != "running" || got.Rebooted.Server != "203.0.113.10" || got.Status.State != "ok" {
		t.Errorf("%v: %s", err, r.out)
	}

	// Status points to it when updates need it.
	e.host.Files["/var/run/reboot-required"] = &trellistest.File{Data: []byte("*** System restart required ***\n")}
	e.run("status", "production").want(t, 0, "a reboot is needed to finish installing updates → trellis server reboot production")
}

func TestServerContract(t *testing.T) {
	e, _ := statusEnv(t)
	release := func(id, version string) {
		e.host.Files["/etc/os-release"] = &trellistest.File{Data: []byte("ID=" + id + "\nVERSION_ID=\"" + version + "\"\n")}
	}

	// Another supported OS: set os:, or reinstall.
	release("debian", "13")
	e.run("plan", "production").want(t, 1, "production's server runs debian-13, but trellis.yml says ubuntu-24.04",
		"set `os: debian-13` under server: in trellis.yml")
	// One Trellis doesn't support.
	release("debian", "12")
	e.run("apply", "production", "--yes").want(t, 1, "production's server runs debian-12, which Trellis doesn't support",
		"reinstall it with ubuntu-24.04 (trellis.yml's os), or with ubuntu-26.04 or debian-13")
	r := e.run("status", "production")
	r.want(t, 1, "✗ server", "production's server runs debian-12, which Trellis doesn't support")
	if strings.Contains(r.out, "not compared with the server") {
		t.Errorf("the plan's failure is reported twice:\n%s", r.out)
	}
	release("ubuntu", "24.04")

	// Too little memory.
	e.host.Files["/proc/meminfo"] = &trellistest.File{Data: []byte("MemTotal: 492000 kB\nMemAvailable: 300000 kB\n")}
	e.run("plan", "production").want(t, 1, "production's server has 504 MB of memory, and Trellis needs at least 1 GB", "resize it at your provider")
	// A "1 GB" server reports a little less, and is enough.
	e.host.Files["/proc/meminfo"] = &trellistest.File{Data: []byte("MemTotal: 961000 kB\nMemAvailable: 600000 kB\n")}
	e.run("plan", "production").want(t, 0)
}

func TestLoginHints(t *testing.T) {
	e, _ := statusEnv(t)
	// An image that keeps root out says who to log in as.
	e.ssh.LoginAs = "ubuntu"
	e.run("plan", "production").want(t, 1, "can't log in to 203.0.113.10 as root", "this server's image logs in as ubuntu, not root: run this once with --user ubuntu")
	e.run("status", "production").want(t, 1, "→ this server's image logs in as ubuntu")
	e.ssh.LoginAs = ""

	// No key: where root's keys come from.
	delete(e.ssh.Users, "root")
	e.run("plan", "production").want(t, 1, "Permission denied (publickey)", "root logs in with a key from access.admins")
}

func TestStatusDNSRecords(t *testing.T) {
	e, _ := statusEnv(t)
	delete(e.net.dns, "www.example.com")
	e.net.dns["example.com"] = []string{"198.51.100.7"} // the old host
	r := e.run("status", "production")
	r.want(t, 0, "example.com resolves to 198.51.100.7, not this server", "www.example.com doesn't resolve",
		"To point the domains at this server, set these DNS records:", "example.com      A     203.0.113.10", "www.example.com  A     203.0.113.10")

	var got struct {
		Environments []struct {
			Records []struct{ Name, Type, Value string } `json:"dns_records"`
		}
	}
	r = e.run("status", "production", "--json")
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || len(got.Environments[0].Records) != 2 || got.Environments[0].Records[1].Name != "www.example.com" {
		t.Errorf("%v: %s", err, r.out)
	}

	// Pointed: no records.
	e.net.dns["example.com"] = []string{"203.0.113.10"}
	e.net.dns["www.example.com"] = []string{"203.0.113.10"}
	if r := e.run("status", "production"); strings.Contains(r.out, "DNS records") {
		t.Errorf("records for domains that point here:\n%s", r.out)
	}
}

// A fresh server's first apply, before DNS is switched to it: everything
// but the certificate is applied, and the error says why and what to do.
func TestApplyBeforeDNS(t *testing.T) {
	e := newEnv(t, "minimal")
	e.net = &fakeNet{dns: map[string][]string{"example.com": {"198.51.100.7"}}} // still the old host; www doesn't resolve
	e.host.Fail["certbot certonly"] = "Invalid response from http://example.com/.well-known/acme-challenge/x: 404"
	e.run("apply", "production", "--yes").want(t, 1,
		"Let's Encrypt can't issue the certificate for example.com and www.example.com until they point at this server",
		"everything else is applied", "trellis status production")

	// When DNS does point here, certbot's own error is what's wrong.
	e.net.dns["example.com"] = []string{"203.0.113.10"}
	e.net.dns["www.example.com"] = []string{"203.0.113.10"}
	r := e.run("apply", "production", "--yes")
	r.want(t, 1, "Invalid response from http://example.com/.well-known/acme-challenge/x: 404")
	if strings.Contains(r.err, "until they point") {
		t.Errorf("blames DNS that points here:\n%s", r.err)
	}
}
