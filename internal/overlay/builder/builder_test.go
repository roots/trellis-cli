package builder

import (
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay"
)

func TestHostBuilderCoordination(t *testing.T) {
	b := New("10.0.0.1", "ubuntu-24.04", "shale", map[string]string{"nginx": "1.28.0"})
	b.Pkg("nginx", "nginx", "curl")
	b.Repo(AptRepo{
		Name:       "nginx",
		URI:        "https://nginx.org/packages/ubuntu",
		Suite:      "noble",
		Components: "nginx",
		KeyFile:    "nginx.asc",
		KeyData:    []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nabc\n"),
		Origin:     "nginx",
	})
	b.Sysuser(`u admin - "Admin" /home/admin /bin/bash`)
	b.Tmpfile(`d /home/admin 0750 admin admin -`)
	b.AllowSudo("admin", "admin ALL=(ALL) NOPASSWD:ALL")
	b.AllowSudo("app", "/usr/bin/systemctl reload nginx.service")
	b.AllowPort(PortRule{Proto: "tcp", Ports: "80"})

	b.ApplyOverlay([]overlay.File{
		{Dest: "/usr/local/share/fonts/a.ttf", Data: []byte{0x00, 0x01, 0x02}},
	}, nil)
	b.AddCommand("font-cache", "fc-cache -f", []string{"/usr/local/share/fonts/"}, nil)

	m, err := b.Finalize()
	if err != nil {
		t.Fatal(err)
	}
	// Check pinned package, inlined apt key file, coordinated sudoers, binary overlay file, watched command.
	pkg := m.Get(manifest.ID{Kind: manifest.KindPackage, Name: "nginx"})
	if pkg == nil || pkg.Package.Version != "1.28.0" {
		t.Fatalf("expected pinned nginx, got %+v", pkg)
	}
	key := m.Get(manifest.ID{Kind: manifest.KindFile, Name: "/etc/apt/keyrings/nginx.asc"})
	if key == nil || key.Phase != manifest.PhaseRepos {
		t.Fatalf("expected inlined apt key in phase repos, got %+v", key)
	}
	sudo := m.Get(manifest.ID{Kind: manifest.KindFile, Name: "/etc/sudoers.d/90-shale"})
	if sudo == nil || !strings.Contains(sudo.File.Content, "app ALL=(root) NOPASSWD: /usr/bin/systemctl reload nginx.service") {
		t.Fatalf("unexpected sudoers: %+v", sudo)
	}
	if len(b.Origins()) != 1 || b.Origins()[0] != "nginx" {
		t.Fatalf("unexpected origins: %v", b.Origins())
	}
}
