package engine_test

import (
	"context"
	"io/fs"
	"reflect"
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/state"
)

func TestStatus(t *testing.T) {
	h := hosttest.New()
	put := func(path, data string) { h.Files[path] = &hosttest.File{Data: []byte(data), Mode: 0o644} }
	put("/etc/os-release", "ID=ubuntu\nVERSION_ID=\"24.04\"\n")
	put("/proc/uptime", "3600.52 7000.00\n")
	put("/proc/meminfo", "MemTotal:        2000000 kB\nMemFree:          100000 kB\nMemAvailable:    1500000 kB\n")
	put("/", "")
	put("/srv/www", "")
	put(state.RebootRequiredPath, "")
	h.Outputs = map[string]string{
		"hostname -I": "203.0.113.10 10.0.0.4 \n",
		// /srv/www is on the root filesystem: once.
		"df -B1":                        "Mounted on        1B-blocks      Avail\n/               50000000000 30000000000\n/               50000000000 30000000000\n",
		"systemctl list-units --failed": "mariadb.service loaded failed failed MariaDB 10.11 database server\n",
		"readlink -- /srv/www/example.com/current": "/srv/www/example.com/releases/20261129120000-abc1234\n",
		"ls -1 -- /srv/www/example.com/releases":   "20261128120000-1111111\n20261129120000-abc1234\n",
	}
	st, err := engine.Status(context.Background(), h, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	want := &engine.ServerStatus{
		OS: "ubuntu-24.04", Uptime: 3600, Addresses: []string{"203.0.113.10", "10.0.0.4"},
		Memory:      engine.Memory{Total: 2000000 * 1024, Available: 1500000 * 1024},
		Disks:       []engine.Disk{{Path: "/", Size: 50000000000, Free: 30000000000}},
		FailedUnits: []string{"mariadb.service"}, RebootRequired: true,
		Upgradable: st.Upgradable,
		Sites:      []engine.SiteStatus{{Name: "example.com", Current: "20261129120000-abc1234", Releases: 2}},
	}
	if !reflect.DeepEqual(st, want) {
		t.Errorf("status:\n%+v\nwant:\n%+v", st, want)
	}
}

// Development mounts the source at current: a directory, not a release.
func TestStatusWithoutReleases(t *testing.T) {
	h := hosttest.New()
	h.Fail = map[string]string{"readlink": "exit 1", "ls": "no such directory"}
	h.Files["/srv/www/mounted.test/current"] = &hosttest.File{Mode: fs.ModeDir | 0o755}
	st, err := engine.Status(context.Background(), h, []string{"mounted.test", "new.test"})
	if err != nil {
		t.Fatal(err)
	}
	want := []engine.SiteStatus{{Name: "mounted.test", Mounted: true}, {Name: "new.test"}}
	if !reflect.DeepEqual(st.Sites, want) {
		t.Errorf("sites = %+v", st.Sites)
	}
}

// The last apply's number and time come from the generation it recorded.
func TestStatusApplied(t *testing.T) {
	h := hosttest.New()
	h.Files[state.CurrentPath] = &hosttest.File{Data: []byte(`{"number":7,"time":"2026-11-30T10:00:00Z","failed":true}`)}
	st, err := engine.Status(context.Background(), h, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := engine.AppliedStatus{Generation: 7, Time: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC), Failed: true}
	if st.Applied == nil || *st.Applied != want {
		t.Errorf("applied = %+v", st.Applied)
	}
}
