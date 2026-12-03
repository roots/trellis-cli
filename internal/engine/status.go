package engine

import (
	"bufio"
	"bytes"
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/state"
)

// ServerStatus is what `trellis status` reports about a server. Reading it
// changes nothing (apart from the waiting-updates cache).
type ServerStatus struct {
	// OS is <ID>-<VERSION_ID> from /etc/os-release (ubuntu-24.04).
	OS string `json:"os"`
	// Uptime is how long the server has been up, in seconds.
	Uptime int64 `json:"uptime"`
	// Addresses are the server's own IP addresses (hostname -I): behind
	// NAT, its public address isn't one of them.
	Addresses []string `json:"addresses"`
	Memory    Memory   `json:"memory"`
	// Disks are the filesystems holding /, the sites and the databases,
	// each once.
	Disks          []Disk   `json:"disks"`
	FailedUnits    []string `json:"failed_units"`
	RebootRequired bool     `json:"reboot_required"`
	// Upgradable are installed packages with updates waiting (nil: it
	// couldn't be found out).
	Upgradable []string `json:"upgradable"`
	// Applied is the last apply, nil when there's been none.
	Applied *AppliedStatus `json:"applied"`
	Sites   []SiteStatus   `json:"sites"`
}

// AppliedStatus is the last generation applied to a server.
type AppliedStatus struct {
	Generation int       `json:"generation"`
	Time       time.Time `json:"time"`
	Failed     bool      `json:"failed"`
}

// Memory is in bytes.
type Memory struct {
	Total     uint64 `json:"total"`
	Available uint64 `json:"available"`
}

// Disk is a filesystem's size and free space in bytes, by where it's
// mounted.
type Disk struct {
	Path string `json:"path"`
	Size uint64 `json:"size"`
	Free uint64 `json:"free"`
}

// SiteStatus is a site's code on a server.
type SiteStatus struct {
	Name string `json:"name"`
	// Current is the release being served ("" when there's none).
	Current string `json:"current"`
	// Mounted reports that current is a directory, not a release: the
	// site's source mounted from the development machine.
	Mounted  bool `json:"mounted"`
	Releases int  `json:"releases"`
}

// statusDisks are where status looks for full disks: the system, the
// sites and the databases.
var statusDisks = []string{"/", "/srv/www", "/var/lib/mysql"}

// Status reads sites' releases and the server's health.
func Status(ctx context.Context, h host.Host, sites []string) (*ServerStatus, error) {
	st := &ServerStatus{FailedUnits: []string{}, Addresses: []string{}, Sites: []SiteStatus{}}
	if b, err := h.ReadFile("/etc/os-release"); err == nil {
		st.OS = OSRelease(b)
	}
	if b, err := h.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			up, _ := strconv.ParseFloat(f[0], 64)
			st.Uptime = int64(up)
		}
	}
	if b, err := h.ReadFile("/proc/meminfo"); err == nil {
		st.Memory = meminfo(b)
	}
	if out, err := h.Run(ctx, host.Cmd{Argv: []string{"hostname", "-I"}}); err == nil {
		st.Addresses = append(st.Addresses, strings.Fields(string(out))...)
	}
	var paths []string
	for _, p := range statusDisks {
		if fi, err := h.Stat(p, false); err == nil && fi.Exists {
			paths = append(paths, p)
		}
	}
	if out, err := h.Run(ctx, host.Cmd{Argv: append([]string{"df", "-B1", "--output=target,size,avail"}, paths...)}); err == nil {
		st.Disks = parseDF(out)
	}
	out, err := h.Run(ctx, host.Cmd{Argv: []string{"systemctl", "list-units", "--failed", "--plain", "--no-legend", "--no-pager"}})
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) > 0 {
			st.FailedUnits = append(st.FailedUnits, f[0])
		}
	}
	if fi, err := h.Stat(state.RebootRequiredPath, false); err == nil && fi.Exists {
		st.RebootRequired = true
	}
	st.Upgradable = upgradable(ctx, h)

	g, err := LoadGeneration(h)
	if err != nil {
		return nil, err
	}
	if g != nil {
		st.Applied = &AppliedStatus{Generation: g.Number, Time: g.Time, Failed: g.Failed}
	}
	for _, name := range sites {
		st.Sites = append(st.Sites, siteStatus(ctx, h, name))
	}
	return st, nil
}

func siteStatus(ctx context.Context, h host.Host, name string) SiteStatus {
	s := SiteStatus{Name: name}
	dir := path.Join("/srv/www", name)
	if out, err := h.Run(ctx, host.Cmd{Argv: []string{"readlink", "--", path.Join(dir, "current")}}); err == nil {
		s.Current = path.Base(strings.TrimSpace(string(out)))
	} else if fi, err := h.Stat(path.Join(dir, "current"), false); err == nil && fi.Exists && fi.IsDir {
		s.Mounted = true
	}
	if out, err := h.Run(ctx, host.Cmd{Argv: []string{"ls", "-1", "--", path.Join(dir, "releases")}}); err == nil {
		s.Releases = len(strings.Fields(string(out)))
	}
	return s
}

// OSRelease returns "<ID>-<VERSION_ID>" (e.g. ubuntu-24.04, debian-13)
// from /etc/os-release.
func OSRelease(b []byte) string {
	var id, version string
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			id = v
		case "VERSION_ID":
			version = v
		}
	}
	return id + "-" + version
}

// meminfo reads MemTotal and MemAvailable (in kB) from /proc/meminfo.
func meminfo(b []byte) Memory {
	var m Memory
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		kb, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			m.Total = kb * 1024
		case "MemAvailable:":
			m.Available = kb * 1024
		}
	}
	return m
}

// parseDF reads df --output=target,size,avail, each filesystem once.
func parseDF(out []byte) []Disk {
	disks := []Disk{}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines[min(1, len(lines)):] { // the header
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		size, err1 := strconv.ParseUint(f[1], 10, 64)
		free, err2 := strconv.ParseUint(f[2], 10, 64)
		if err1 != nil || err2 != nil || slices.ContainsFunc(disks, func(d Disk) bool { return d.Path == f[0] }) {
			continue
		}
		disks = append(disks, Disk{Path: f[0], Size: size, Free: free})
	}
	return disks
}
