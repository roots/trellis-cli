package devvm

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/config"
)

func TestBlock(t *testing.T) {
	hosts := "127.0.0.1 localhost\n"
	added := Block([]byte(hosts), "trellis-a.com", "192.168.105.2", []string{"a.test", "www.a.test"})
	want := hosts + "## trellis-start-trellis-a.com\n192.168.105.2 a.test www.a.test\n## trellis-end-trellis-a.com\n"
	if string(added) != want {
		t.Fatalf("added:\n%s", added)
	}
	// Replacing keeps one block, and other VMs' blocks.
	other := Block(added, "trellis-b.com", "192.168.105.3", []string{"b.test"})
	moved := Block(other, "trellis-a.com", "192.168.105.9", []string{"a.test"})
	if strings.Count(string(moved), "trellis-start-trellis-a.com") != 1 || !strings.Contains(string(moved), "192.168.105.9 a.test\n") || !strings.Contains(string(moved), "b.test") {
		t.Errorf("replaced:\n%s", moved)
	}
	if got := Block(added, "trellis-a.com", "", nil); string(got) != hosts {
		t.Errorf("removed:\n%q", got)
	}
	if got := Block([]byte("no newline"), "v", "10.0.0.1", []string{"x.test"}); !strings.HasPrefix(string(got), "no newline\n## trellis-start-v\n") {
		t.Errorf("appended to a file without a final newline:\n%s", got)
	}
}

func TestDesiredAndConfig(t *testing.T) {
	e := &config.Environment{Name: "development", Server: config.Server{OS: "ubuntu-24.04"}, Sites: []config.Site{
		{Name: "example.com", Source: ".."},
		{Name: "shop.example.com", Source: "/src/shop"},
	}}
	vm := Desired(Name(e), e, "/home/me/example.com/trellis")
	if vm.Name != "trellis-example.com" || vm.Mounts[0].Location != "/home/me/example.com" || vm.Mounts[1].MountPoint != "/srv/www/shop.example.com/current" {
		t.Errorf("vm = %+v", vm)
	}
	cfg, err := vm.Config()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"base: template://_images/ubuntu-24.04", "vmType: vz", "mountType: virtiofs", "vzNAT: true",
		"location: /home/me/example.com\n      mountPoint: /srv/www/example.com/current\n      writable: true"} {
		if !strings.Contains(string(cfg), want) {
			t.Errorf("config lacks %q:\n%s", want, cfg)
		}
	}
	i := &Instance{}
	i.Config.Mounts = []Mount{vm.Mounts[1], vm.Mounts[0]}
	if !i.MountsMatch(vm) {
		t.Error("the same mounts in another order must match")
	}
	i.Config.Mounts = append(i.Config.Mounts, Mount{Location: "/Users/me/notes", MountPoint: "/notes"})
	if !i.MountsMatch(vm) {
		t.Error("your own mounts outside /srv/www/ must not count")
	}
	i.Config.Mounts = vm.Mounts[:1]
	if i.MountsMatch(vm) {
		t.Error("a missing mount must not match")
	}
}

// fakeLima answers limactl commands from a map of "args" → output.
type fakeLima struct {
	out   map[string]string
	calls []string
}

func (f *fakeLima) Run(_ context.Context, argv []string, _ io.Reader, stdout, _ io.Writer) error {
	call := strings.Join(argv[1:], " ")
	f.calls = append(f.calls, call)
	out, ok := f.out[call]
	if !ok {
		return errors.New("unexpected limactl " + call)
	}
	_, _ = io.WriteString(stdout, out)
	return nil
}

func TestLima(t *testing.T) {
	ctx := context.Background()
	f := &fakeLima{out: map[string]string{
		"list --json": `{"name":"other","status":"Running"}` + "\n" +
			`{"name":"trellis-a.com","status":"Stopped","network":[{"macAddress":"52:55:55:12:34:56","interface":"lima0"}],"config":{"mounts":[{"location":"/src","mountPoint":"/srv/www/a.com/current","writable":true}]}}` + "\n",
		"shell --workdir / trellis-a.com sh -c " + ipScript: "2: enp0s1: <BROADCAST> link/ether 52:55:55:aa:bb:cc\n3: enp0s2: <BROADCAST> link/ether 52:55:55:12:34:56\n---\n" +
			"default via 192.168.64.1 dev enp0s1 proto dhcp src 192.168.64.9 metric 100\n" +
			"default via 192.168.105.1 dev enp0s2 proto dhcp src 192.168.105.4 metric 200\n192.168.105.0/24 dev enp0s2 proto kernel scope link src 192.168.105.4\n",
	}}
	l := Lima{Exec: f}
	i, err := l.Get(ctx, "trellis-a.com")
	if err != nil || i == nil || i.Running() || i.Config.Mounts[0].Location != "/src" {
		t.Fatalf("get: %+v %v", i, err)
	}
	if none, err := l.Get(ctx, "missing"); none != nil || err != nil {
		t.Errorf("missing VM: %+v %v", none, err)
	}
	// The vzNAT interface wasn't renamed to lima0: found by its MAC.
	ip, err := l.IP(ctx, i)
	if err != nil || ip != "192.168.105.4" {
		t.Errorf("ip = %q %v", ip, err)
	}
}
