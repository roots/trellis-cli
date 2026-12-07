package overlay

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/roots/trellis-cli/v2/internal/core/manifest"
)

func TestCoreOSPathRulesAndEnvironmentFileWiring(t *testing.T) {
	c := NewCompiler("shale")
	m := manifest.New("host1")

	files := []File{
		{Dest: "/etc/apt/sources.list.d/extra.sources", Data: []byte("Types: deb\n")},
		{Dest: "/etc/ssh/sshd_config.d/99-custom.conf", Data: []byte("Port 22\n")},
		{Dest: "/etc/sudoers.d/ops", Data: []byte("ops ALL=(ALL) NOPASSWD:ALL\n")},
		{Dest: "/etc/sysctl.d/99-net.conf", Data: []byte("net.ipv4.ip_forward=1\n")},
		{Dest: "/etc/my-app.env", Data: []byte("TOKEN=secret\n"), Sensitive: true},
		{Dest: "/etc/systemd/system/my-app.service", Data: []byte("[Unit]\nDescription=App\n[Service]\nEnvironmentFile=/etc/my-app.env\nExecStart=/usr/local/bin/my-app\n[Install]\nWantedBy=multi-user.target\n")},
		{Dest: "/usr/local/bin/my-app", Data: []byte("#!/bin/sh\n")},
	}
	errs := c.Compile(m, files, nil, nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	m.Finalize()

	// APT source -> phase repos + apt-get update
	apt := m.Get(manifest.ID{Kind: manifest.KindFile, Name: "/etc/apt/sources.list.d/extra.sources"})
	if apt == nil || apt.Phase != manifest.PhaseRepos || len(apt.Notify) != 1 || apt.Notify[0].Command[0] != "apt-get" {
		t.Errorf("unexpected apt file: %+v", apt)
	}
	// Sudoers -> 0440 + visudo validate
	sudo := m.Get(manifest.ID{Kind: manifest.KindFile, Name: "/etc/sudoers.d/ops"})
	if sudo == nil || sudo.File.Mode != "0440" || len(sudo.File.Validate) == 0 || sudo.File.Validate[0] != "visudo" {
		t.Errorf("unexpected sudoers file: %+v", sudo)
	}
	// Systemd unit with [Install] emitted unit resource + EnvironmentFile= wired restart onto /etc/my-app.env
	if m.Get(manifest.ID{Kind: manifest.KindUnit, Name: "my-app.service"}) == nil {
		t.Error("expected my-app.service unit emitted")
	}
	envFile := m.Get(manifest.ID{Kind: manifest.KindFile, Name: "/etc/my-app.env"})
	if envFile == nil || envFile.File.Mode != "0600" || !envFile.File.Sensitive {
		t.Errorf("unexpected sensitive env file: %+v", envFile)
	}
	if !slices.ContainsFunc(envFile.Notify, func(n manifest.Notify) bool { return n.Unit == "my-app.service" && n.Action == manifest.Restart }) {
		t.Errorf("expected EnvironmentFile= restart notify for my-app.service, got %+v", envFile.Notify)
	}
	// /usr/local/bin -> 0755
	bin := m.Get(manifest.ID{Kind: manifest.KindFile, Name: "/usr/local/bin/my-app"})
	if bin == nil || bin.File.Mode != "0755" {
		t.Errorf("expected 0755 on /usr/local/bin/my-app, got %+v", bin)
	}
}

func TestDeniedPrefixesAndSudoersDotRejection(t *testing.T) {
	c := NewCompiler("shale")
	c.DenyPrefix("/srv/apps")
	m := manifest.New("host1")
	errs := c.Compile(m, []File{
		{Dest: "/proc/sys/foo", Data: []byte("1")},
		{Dest: "/var/lib/shale/current.json", Data: []byte("{}")},
		{Dest: "/srv/apps/api/.env", Data: []byte("A=1")},
		{Dest: "/etc/sudoers.d/bad.conf", Data: []byte("x")},
	}, nil, nil)
	if len(errs) != 4 {
		t.Fatalf("expected 4 errors, got %d: %v", len(errs), errs)
	}
}

func TestCollectLayersPrecedenceAndDuplicateRejection(t *testing.T) {
	fsys := fstest.MapFS{
		"files/etc/a.conf":            &fstest.MapFile{Data: []byte("base\n")},
		"files/etc/.DS_Store":         &fstest.MapFile{Data: []byte("ignore")},
		"env/prod/files/etc/a.conf":   &fstest.MapFile{Data: []byte("prod\n")},
		"env/prod/files/etc/b.conf":   &fstest.MapFile{Data: []byte("one\n")},
		"env/prod/files/etc/b.conf.t": &fstest.MapFile{Data: []byte("two\n")},
	}
	files, errs := CollectLayers(fsys, []string{"files", "env/prod/files"}, func(dest, src string, raw []byte, exec bool) (File, bool, error) {
		dest = strings.TrimSuffix(dest, ".t")
		return File{Dest: dest, Source: src, Data: raw, Executable: exec}, true, nil
	})
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "both target /etc/b.conf") {
		t.Fatalf("expected same-layer duplicate error, got %v", errs)
	}
	if len(files) != 2 || string(files[0].Data) != "prod\n" {
		t.Fatalf("expected env overlay to override base: %+v", files)
	}
}
