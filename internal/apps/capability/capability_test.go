package capability

import (
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/apps/layout"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay/builder"
)

func TestMultiProcessAppCapabilities(t *testing.T) {
	b := builder.New("host1", "ubuntu-24.04", "shale", nil)
	cfg := layout.Config{Root: "/srv/apps", User: "app", Group: "app", Namespace: "shale"}
	layout.RegisterRoot(b, cfg)
	layout.AddAppDirs(b, cfg, "api", []string{"data"}, true)

	envPath := EnvFile(b, cfg, "api", EnvSystemd, map[string]string{"DATABASE_URL": "postgres://localhost/api"})
	webUnit := AddProcess(b, cfg, "api", ProcessSpec{Name: "web", Run: "bin/api", Port: 8080, EnvFile: envPath})
	workerUnit := AddProcess(b, cfg, "api", ProcessSpec{Name: "worker", Run: "bin/worker", EnvFile: envPath})
	jobTimer := AddJob(b, cfg, "api", JobSpec{Name: "cleanup", Run: "bin/api cleanup", Schedule: "daily", EnvFile: envPath})
	ProxySiteConf(b, "api", "api.example.com", 8080)

	m, err := b.Finalize()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []manifest.ID{
		{Kind: manifest.KindFile, Name: "/srv/apps/api/shared/.env"},
		{Kind: manifest.KindFile, Name: "/etc/systemd/system/" + webUnit},
		{Kind: manifest.KindFile, Name: "/etc/systemd/system/" + workerUnit},
		{Kind: manifest.KindUnit, Name: jobTimer},
		{Kind: manifest.KindFile, Name: "/etc/nginx/sites/api.conf"},
	} {
		if m.Get(id) == nil {
			t.Errorf("missing expected resource %s", id)
		}
	}
	svc := m.Get(manifest.ID{Kind: manifest.KindFile, Name: "/etc/systemd/system/" + webUnit})
	if !strings.Contains(svc.File.Content, "InaccessiblePaths=-/var/lib/shale") {
		t.Errorf("expected parameterized sandbox in service unit:\n%s", svc.File.Content)
	}
	// Verify EnvironmentFile= restart wiring covers Builder-added app units too.
	envRes := m.Get(manifest.ID{Kind: manifest.KindFile, Name: envPath})
	var notified []string
	for _, n := range envRes.Notify {
		if n.Unit != "" && n.Action == manifest.Restart {
			notified = append(notified, n.Unit)
		}
	}
	if !strings.Contains(strings.Join(notified, ","), webUnit) || !strings.Contains(strings.Join(notified, ","), workerUnit) {
		t.Errorf("expected %s and %s notified on env change, got %v", webUnit, workerUnit, notified)
	}
}
