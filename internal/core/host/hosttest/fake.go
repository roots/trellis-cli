// Package hosttest provides an in-memory Host fake for testing core/v1
// engines, providers, and agents without a real Linux machine.
package hosttest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// File is one in-memory file on Fake.
type File struct {
	Data  []byte
	Mode  fs.FileMode
	Owner string
	Group string
	IsDir bool
}

// Fake is a thread-safe in-memory core/v1 Host.
type Fake struct {
	mu       sync.Mutex
	Files    map[string]*File
	Packages map[string]string
	Units    map[string]state.Unit
	URLs     map[string][]byte
	Commands []host.Cmd
	// OnRun overrides default command handling when it returns handled=true.
	OnRun func(ctx context.Context, cmd host.Cmd) (out []byte, handled bool, err error)
	// PostInstall runs when apt-get install succeeds (for simulating package
	// side effects such as creating default config files or starting units).
	PostInstall func(f *Fake, pkgs []string)
}

// NewFake returns a minimal Ubuntu 24.04 fake host.
func NewFake() *Fake {
	f := &Fake{
		Files: map[string]*File{
			"/etc/os-release": {Data: []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), Mode: 0o644, Owner: "root", Group: "root"},
			"/proc/uptime":    {Data: []byte("1234.56 2345.67\n"), Mode: 0o444, Owner: "root", Group: "root"},
			"/proc/meminfo":   {Data: []byte("MemTotal:       2097152 kB\nMemAvailable:   1048576 kB\n"), Mode: 0o444, Owner: "root", Group: "root"},
			"/":               {IsDir: true, Mode: 0o755, Owner: "root", Group: "root"},
		},
		Packages: map[string]string{},
		Units:    map[string]state.Unit{},
		URLs:     map[string][]byte{},
	}
	return f
}

func (f *Fake) Stat(p string, hash bool) (state.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ent, ok := f.Files[p]
	if !ok {
		return state.FileInfo{}, nil
	}
	info := state.FileInfo{
		Exists: true,
		IsDir:  ent.IsDir,
		Mode:   manifest.ModeFromFS(ent.Mode),
		Owner:  ent.Owner,
		Group:  ent.Group,
	}
	if hash && !ent.IsDir {
		sum := sha256.Sum256(ent.Data)
		info.SHA256 = hex.EncodeToString(sum[:])
	}
	return info, nil
}

func (f *Fake) ReadFile(p string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ent, ok := f.Files[p]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return slices.Clone(ent.Data), nil
}

func (f *Fake) WriteFile(p string, data []byte, mode fs.FileMode, owner, group string, validate func(string) error) error {
	if validate != nil {
		staged := p + ".staged"
		f.mu.Lock()
		f.Files[staged] = &File{Data: slices.Clone(data), Mode: mode, Owner: owner, Group: group}
		f.mu.Unlock()
		err := validate(staged)
		f.mu.Lock()
		delete(f.Files, staged)
		f.mu.Unlock()
		if err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Files[p] = &File{Data: slices.Clone(data), Mode: mode, Owner: owner, Group: group}
	return nil
}

func (f *Fake) Remove(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.Files, p)
	return nil
}

func (f *Fake) Fetch(_ context.Context, url string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.URLs[url]
	if !ok {
		return nil, fmt.Errorf("GET %s: 404 Not Found", url)
	}
	return slices.Clone(b), nil
}

func (f *Fake) Run(ctx context.Context, cmd host.Cmd) ([]byte, error) {
	f.mu.Lock()
	f.Commands = append(f.Commands, cmd)
	onRun := f.OnRun
	f.mu.Unlock()
	if onRun != nil {
		out, handled, err := onRun(ctx, cmd)
		if handled {
			return out, err
		}
	}
	if len(cmd.Argv) == 0 {
		return nil, errors.New("empty command")
	}
	switch cmd.Argv[0] {
	case "dpkg-query":
		return f.dpkgQuery(cmd.Argv), nil
	case "apt-get":
		return f.aptGet(cmd.Argv)
	case "systemctl":
		return f.systemctl(cmd.Argv)
	case "hostname":
		return []byte("127.0.0.1 10.0.0.2\n"), nil
	case "df":
		return []byte("Mounted on     1B-blocks       Avail\n/            20000000000 10000000000\n"), nil
	case "apt-config", "find", "sync", "systemd-sysusers", "systemd-tmpfiles", "sysctl", "timedatectl":
		return nil, nil
	}
	return nil, nil
}

func (f *Fake) dpkgQuery(argv []string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if slices.Contains(argv, "-L") {
		return nil
	}
	idx := slices.Index(argv, "--")
	if idx < 0 {
		return nil
	}
	var out strings.Builder
	for _, name := range argv[idx+1:] {
		if ver, ok := f.Packages[name]; ok {
			fmt.Fprintf(&out, "%s\t%s\tii \n", name, ver)
		}
	}
	return []byte(out.String())
}

func (f *Fake) aptGet(argv []string) ([]byte, error) {
	if len(argv) < 2 {
		return nil, nil
	}
	switch argv[1] {
	case "update":
		return nil, nil
	case "dist-upgrade":
		return nil, nil
	case "install":
		if slices.Contains(argv, "-s") || slices.Contains(argv, "--print-uris") {
			return nil, nil
		}
		idx := slices.Index(argv, "--")
		if idx < 0 {
			return nil, nil
		}
		var installed []string
		f.mu.Lock()
		for _, spec := range argv[idx+1:] {
			name, ver, hasVer := strings.Cut(spec, "=")
			if !hasVer {
				ver = "1.0"
			}
			f.Packages[name] = ver
			installed = append(installed, name)
		}
		post := f.PostInstall
		f.mu.Unlock()
		if post != nil {
			post(f, installed)
		}
		return nil, nil
	case "remove":
		idx := slices.Index(argv, "--")
		if idx < 0 {
			return nil, nil
		}
		f.mu.Lock()
		for _, name := range argv[idx+1:] {
			delete(f.Packages, name)
		}
		f.mu.Unlock()
		return nil, nil
	}
	return nil, nil
}

func (f *Fake) systemctl(argv []string) ([]byte, error) {
	if len(argv) < 2 {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch argv[1] {
	case "show":
		idx := slices.Index(argv, "--")
		if idx < 0 {
			return nil, nil
		}
		var out strings.Builder
		for i, name := range argv[idx+1:] {
			if i > 0 {
				out.WriteByte('\n')
			}
			u, ok := f.Units[name]
			if !ok {
				u = state.Unit{LoadState: "not-found", ActiveState: "inactive", UnitFileState: ""}
			}
			fmt.Fprintf(&out, "Id=%s\nLoadState=%s\nActiveState=%s\nUnitFileState=%s\n", name, u.LoadState, u.ActiveState, u.UnitFileState)
		}
		return []byte(out.String()), nil
	case "list-units":
		var out strings.Builder
		for name, u := range f.Units {
			if u.ActiveState == "failed" {
				fmt.Fprintf(&out, "%s loaded failed failed %s\n", name, name)
			}
		}
		return []byte(out.String()), nil
	case "daemon-reload":
		return nil, nil
	case "enable":
		name := argv[len(argv)-1]
		u := f.Units[name]
		u.LoadState = "loaded"
		u.UnitFileState = "enabled"
		f.Units[name] = u
		return nil, nil
	case "disable":
		name := argv[len(argv)-1]
		u := f.Units[name]
		u.UnitFileState = "disabled"
		if slices.Contains(argv, "--now") {
			u.ActiveState = "inactive"
		}
		f.Units[name] = u
		return nil, nil
	case "start", "try-restart", "try-reload-or-restart", "restart", "reload":
		name := argv[len(argv)-1]
		u := f.Units[name]
		u.LoadState = "loaded"
		u.ActiveState = "active"
		f.Units[name] = u
		return nil, nil
	case "stop":
		name := argv[len(argv)-1]
		u := f.Units[name]
		u.ActiveState = "inactive"
		f.Units[name] = u
		return nil, nil
	}
	return nil, nil
}

// CleanPath helper for tests.
func (f *Fake) SetFile(p, content string, mode fs.FileMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Files[path.Clean(p)] = &File{Data: []byte(content), Mode: mode, Owner: "root", Group: "root"}
}
