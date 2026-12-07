package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
	"github.com/roots/trellis-cli/v2/internal/overlay/builder"
)

func TestOptInHostModulesCompile(t *testing.T) {
	b := builder.New("203.0.113.10", "ubuntu-24.04", "shale", nil)
	Timezone(b, "UTC")
	Identity(b, IdentityConfig{
		AdminKeys:    []string{"ssh-ed25519 AAAA alice"},
		Passwordless: true,
	})
	SSH(b)
	b.AllowPort(builder.PortRule{Proto: "tcp", Ports: "80"})
	b.AllowPort(builder.PortRule{Proto: "tcp", Ports: "443"})
	Firewall(b, FirewallConfig{SSHAllowFrom: []string{"any"}, SSHRateLimit: true})
	Swap(b, "auto")
	Journald(b)
	Updates(b, "all", "ubuntu")

	m, err := b.Finalize()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []manifest.ID{
		{Kind: manifest.KindFile, Name: "/etc/ssh/sshd_config.d/10-shale.conf"},
		{Kind: manifest.KindFile, Name: "/etc/nftables.conf"},
		{Kind: manifest.KindUnit, Name: "nftables.service"},
		{Kind: manifest.KindFile, Name: "/etc/systemd/system/swapfile.swap"},
		{Kind: manifest.KindFile, Name: "/etc/systemd/journald.conf.d/50-shale.conf"},
		{Kind: manifest.KindFile, Name: "/etc/apt/apt.conf.d/52shale-unattended-upgrades"},
	} {
		if m.Get(id) == nil {
			t.Errorf("missing expected resource %s", id)
		}
	}
}

func TestHostRebootMode(t *testing.T) {
	h := hosttest.NewFake()
	h.SetFile("/proc/sys/kernel/random/boot_id", "abc-123\n", 0o444)
	paths := state.MustPaths("shale")
	srv := agent.NewServer(paths, nil,
		agent.WithMode(UpgradeMode()),
		agent.WithMode(RebootMode()),
		agent.WithLocker(func(agent.LockSpec) (func(), error) { return func() {}, nil }),
	)
	req, _ := json.Marshal(agent.Request{Protocol: agent.Protocol, Mode: ModeHostReboot})
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), h, bytes.NewReader(append(req, '\n')), &out); err != nil {
		t.Fatalf("reboot mode failed: %v", err)
	}
	if !strings.Contains(out.String(), `"boot_id":"abc-123"`) {
		t.Fatalf("unexpected output: %s", out.String())
	}
}
