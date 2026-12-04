package knownhosts

import (
	"strings"
	"testing"
)

const (
	ed  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEwZhI0EmGr2wBd8Ad6nh4EbBYfGv8Unl0/bcy4oWJ6Z root@server"
	ed2 = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
)

func TestHost(t *testing.T) {
	for _, c := range []struct {
		host string
		port int
		want string
	}{{"example.com", 0, "example.com"}, {"203.0.113.10", 22, "203.0.113.10"}, {"203.0.113.10", 2222, "[203.0.113.10]:2222"}} {
		if got := Host(c.host, c.port); got != c.want {
			t.Errorf("Host(%s, %d) = %s, want %s", c.host, c.port, got, c.want)
		}
	}
}

func TestSet(t *testing.T) {
	b, err := Set(nil, "203.0.113.10", []string{ed})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "# The host keys") || !strings.HasSuffix(string(b), "\n203.0.113.10 "+strings.TrimSuffix(ed, " root@server")+"\n") {
		t.Errorf("new file:\n%s", b)
	}

	// Another host's keys stay; host's own are replaced, including where a
	// line names it among others.
	file := string(b) + "staging.example.com " + ed2 + "\n" + "203.0.113.10,example.com " + ed2 + "\n@revoked * " + ed2 + "\n"
	b, err = Set([]byte(file), "203.0.113.10", []string{ed2})
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{"# The host keys", "staging.example.com " + ed2, "\nexample.com " + ed2, "@revoked * " + ed2, "\n203.0.113.10 " + ed2 + "\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "AAAAIEwZhI0") || strings.Count(got, "# The host keys") != 1 {
		t.Errorf("old key or header twice:\n%s", got)
	}

	if _, err := Set(nil, "h", nil); err == nil {
		t.Error("no keys: no error")
	}
	if _, err := Set(nil, "h", []string{"ssh-ed25519 nope"}); err == nil {
		t.Error("bad key: no error")
	}
}

func TestOption(t *testing.T) {
	if got := Option("/a b/known_hosts"); got != `GlobalKnownHostsFile="/a b/known_hosts" /etc/ssh/ssh_known_hosts /etc/ssh/ssh_known_hosts2` {
		t.Error(got)
	}
	if Option(`/a"b`) != "" {
		t.Error("a quote in the path")
	}
}
