package engine

import (
	"bufio"
	"bytes"
	"context"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// ServerStatus is the core/v1 host health report (Section 11.3).
type ServerStatus struct {
	OS             string         `json:"os"`
	Arch           string         `json:"arch"`
	Uptime         int64          `json:"uptime"`
	Addresses      []string       `json:"addresses"`
	Memory         Memory         `json:"memory"`
	Disks          []Disk         `json:"disks"`
	FailedUnits    []string       `json:"failed_units"`
	RebootRequired bool           `json:"reboot_required"`
	Upgradable     []string       `json:"upgradable"`
	Applied        *AppliedStatus `json:"applied"`
	Extensions     map[string]any `json:"extensions,omitempty"`
}

// AppliedStatus summarises the latest recorded generation.
type AppliedStatus struct {
	Generation int       `json:"generation"`
	Time       time.Time `json:"time"`
	Failed     bool      `json:"failed"`
}

// Memory reports host RAM in bytes.
type Memory struct {
	Total     uint64 `json:"total"`
	Available uint64 `json:"available"`
}

// Disk reports a mounted filesystem's size and free bytes.
type Disk struct {
	Path string `json:"path"`
	Size uint64 `json:"size"`
	Free uint64 `json:"free"`
}

// Status reads core OS health. extraDisks optionally names additional paths
// to check with df (for example an app root or database directory).
func Status(ctx context.Context, h host.Host, paths state.Paths, extraDisks ...string) (*ServerStatus, error) {
	st := &ServerStatus{
		Arch:        runtime.GOARCH,
		FailedUnits: []string{},
		Addresses:   []string{},
		Disks:       []Disk{},
	}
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

	diskPaths := []string{"/"}
	for _, p := range extraDisks {
		if p != "" && !slices.Contains(diskPaths, p) {
			diskPaths = append(diskPaths, p)
		}
	}
	var existing []string
	for _, p := range diskPaths {
		if fi, err := h.Stat(p, false); err == nil && fi.Exists {
			existing = append(existing, p)
		}
	}
	if len(existing) > 0 {
		if out, err := h.Run(ctx, host.Cmd{Argv: append([]string{"df", "-B1", "--output=target,size,avail"}, existing...)}); err == nil {
			st.Disks = parseDF(out)
		}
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
	st.Upgradable = upgradable(ctx, h, paths)

	g, err := LoadGeneration(h, paths)
	if err != nil {
		return nil, err
	}
	if g != nil {
		st.Applied = &AppliedStatus{Generation: g.Number, Time: g.Time, Failed: g.Failed}
	}
	return st, nil
}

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

func parseDF(out []byte) []Disk {
	disks := []Disk{}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines[min(1, len(lines)):] {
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
