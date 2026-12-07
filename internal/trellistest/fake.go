// Package trellistest provides a rich in-memory core/host.Host fake for
// Layer 3 Trellis tests (simulating Ubuntu, dpkg/apt, systemd, MariaDB,
// zstd/gzip, certbot, and symlinks).
package trellistest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

type File struct {
	Data  []byte
	Mode  fs.FileMode
	Owner string
	Group string
}

type Unit struct {
	Enabled bool
	Active  bool
}

type Fake struct {
	mu sync.Mutex

	Files        map[string]*File
	Packages     map[string]string
	Units        map[string]*Unit
	Databases    map[string]bool
	DBUsers      map[string]string
	Envs         map[string][]string
	URLs         map[string][]byte
	Fail         map[string]string
	DBDown       bool
	PackageFiles map[string][]string
	PackageUnits map[string]string
	Upgradable   []string
	Held         []string
	Tables       map[string]map[string]string
	RenameFails  string
	DumpFails    bool
	DumpCut      bool
	Outputs      map[string]string
	Log          []string
	Reboots      int
}

func New() *Fake {
	return &Fake{
		Files: map[string]*File{
			"/etc/os-release":                 {Data: []byte("PRETTY_NAME=\"Ubuntu 24.04.3 LTS\"\nID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n"), Mode: 0o644, Owner: "root", Group: "root"},
			"/proc/meminfo":                   {Data: []byte("MemTotal:        4005412 kB\nMemFree:         2401264 kB\nMemAvailable:    3456780 kB\n"), Mode: 0o444, Owner: "root", Group: "root"},
			"/proc/sys/kernel/random/boot_id": {Data: []byte("8b1c7e1f-5d47-4f0a-9a43-0d3b3e1f2a01\n"), Mode: 0o444, Owner: "root", Group: "root"},
		},
		Packages:  map[string]string{},
		Units:     map[string]*Unit{},
		Databases: map[string]bool{"information_schema": true, "mysql": true},
		DBUsers:   map[string]string{"root@localhost": ""},
		URLs:      map[string][]byte{},
		PackageFiles: map[string][]string{
			"nginx":      {"/etc/nginx/conf.d/default.conf"},
			"php8.4-fpm": {"/etc/php/8.4/fpm/pool.d/www.conf"},
			"php8.3-fpm": {"/etc/php/8.3/fpm/pool.d/www.conf"},
		},
		PackageUnits: map[string]string{
			"php8.4-fpm":     "php8.4-fpm.service",
			"php8.3-fpm":     "php8.3-fpm.service",
			"mariadb-server": "mariadb.service",
			"fail2ban":       "fail2ban.service",
			"redis-server":   "redis-server.service",
		},
		Fail:   map[string]string{},
		Tables: map[string]map[string]string{},
	}
}

var _ host.Host = (*Fake)(nil)

func (f *Fake) Stat(p string, hash bool) (state.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	file, ok := f.Files[p]
	if !ok {
		return state.FileInfo{}, nil
	}
	fi := state.FileInfo{
		Exists: true,
		IsDir:  file.Mode.IsDir(),
		Mode:   manifest.ModeFromFS(file.Mode),
		Owner:  file.Owner,
		Group:  file.Group,
	}
	if hash {
		sum := sha256.Sum256(file.Data)
		fi.SHA256 = hex.EncodeToString(sum[:])
	}
	return fi, nil
}

func (f *Fake) ReadFile(p string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	file, ok := f.Files[p]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: p, Err: fs.ErrNotExist}
	}
	return slices.Clone(file.Data), nil
}

func (f *Fake) WriteFile(p string, data []byte, mode fs.FileMode, owner, group string, validate func(string) error) error {
	if !strings.HasPrefix(p, "/var/lib/trellis/") && strings.Contains(string(data), manifest.RedactedPrefix) {
		return fmt.Errorf("write %s: content is a redacted secret", p)
	}
	if validate != nil {
		staged := p + ".trellis-staged"
		f.put(staged, data, mode, owner, group)
		err := validate(staged)
		f.mu.Lock()
		delete(f.Files, staged)
		f.mu.Unlock()
		if err != nil {
			return err
		}
	}
	f.put(p, data, mode, owner, group)
	return nil
}

func (f *Fake) put(p string, data []byte, mode fs.FileMode, owner, group string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Files[p] = &File{Data: slices.Clone(data), Mode: mode, Owner: owner, Group: group}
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
	f.Log = append(f.Log, "fetch "+url)
	if b, ok := f.URLs[url]; ok {
		return slices.Clone(b), nil
	}
	if strings.HasSuffix(url, ".tar.gz") {
		return tarGz(url), nil
	}
	return []byte("content of " + url), nil
}

func tarGz(url string) []byte {
	name, _, _ := strings.Cut(path.Base(url), "-")
	body := []byte("binary from " + url)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(body)
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func (f *Fake) Commands(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.Log {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (f *Fake) ResetLog() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Log = nil
}

func (f *Fake) Run(ctx context.Context, c host.Cmd) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.In != nil {
		b, err := io.ReadAll(c.In)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", strings.Join(c.Argv, " "), err)
		}
		c.Stdin = b
	}
	out, err := f.run(c)
	if c.Out != nil && err == nil {
		_, err = c.Out.Write(out)
		out = nil
	}
	return out, err
}

func (f *Fake) run(c host.Cmd) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.Join(c.Argv, " ")
	f.Log = append(f.Log, line)
	if len(c.Env) > 0 {
		if f.Envs == nil {
			f.Envs = map[string][]string{}
		}
		f.Envs[line] = c.Env
	}
	if strings.Contains(line, manifest.RedactedPrefix) || strings.Contains(string(c.Stdin), manifest.RedactedPrefix) ||
		strings.Contains(strings.Join(c.Env, " "), manifest.RedactedPrefix) {
		return nil, fmt.Errorf("%s: command uses a redacted secret", line)
	}
	for prefix, msg := range f.Fail {
		if strings.HasPrefix(line, prefix) {
			return nil, fmt.Errorf("%s: %s", line, msg)
		}
	}
	for prefix, out := range f.Outputs {
		if strings.HasPrefix(line, prefix) {
			return []byte(out), nil
		}
	}
	argv := c.Argv
	switch argv[0] {
	case "unattended-upgrade":
		var left []string
		for _, name := range f.Upgradable {
			if _, installed := f.Packages[name]; installed && !slices.Contains(f.Held, name) {
				f.Packages[name] = "1.1-fake"
			} else {
				left = append(left, name)
			}
		}
		f.Upgradable = left
		return nil, nil
	case "find":
		if slices.Contains(argv, "/var/lib/dpkg") {
			return f.aptState(), nil
		}
		return nil, nil
	case "dpkg-query":
		return f.dpkgQuery(argv), nil
	case "apt-get":
		return f.apt(argv)
	case "systemctl":
		return f.systemctl(argv)
	case "systemd-run":
		if argv[len(argv)-1] != "reboot" {
			return nil, fmt.Errorf("unexpected systemd-run %v", argv)
		}
		f.Reboots++
		f.Files["/proc/sys/kernel/random/boot_id"] = &File{Data: fmt.Appendf(nil, "8b1c7e1f-5d47-4f0a-9a43-0d3b3e1f2a%02d\n", f.Reboots+1), Mode: 0o444, Owner: "root", Group: "root"}
		return nil, nil
	case "ln":
		if len(argv) >= 4 {
			f.Files[argv[len(argv)-1]] = &File{Data: []byte("symlink:" + argv[len(argv)-2]), Mode: 0o644, Owner: "root", Group: "root"}
		}
		return nil, nil
	case "mariadb":
		local := !slices.ContainsFunc(argv, func(a string) bool { return strings.HasPrefix(a, "--host=") })
		if u, ok := f.Units["mariadb.service"]; local && ok && !u.Active {
			return nil, fmt.Errorf("mariadb: can't connect to local server through socket (mariadb.service is stopped)")
		}
		if db := c.Argv[len(argv)-1]; argv[len(argv)-2] == "--" {
			return nil, f.load(db, string(c.Stdin))
		}
		return f.mariadb(string(c.Stdin))
	case "mariadb-dump":
		return f.dump(argv)
	case "zstd":
		if slices.Contains(argv, "-d") {
			b, ok := bytes.CutPrefix(c.Stdin, zstdMagic)
			if !ok {
				return nil, errors.New("zstd: unsupported format")
			}
			return b, nil
		}
		return append(slices.Clone(zstdMagic), c.Stdin...), nil
	case "gzip":
		r, err := gzip.NewReader(bytes.NewReader(c.Stdin))
		if err != nil {
			return nil, err
		}
		return io.ReadAll(r)
	case "certbot":
		return nil, f.certbot(argv)
	}
	return nil, nil
}

func (f *Fake) aptState() []byte {
	var b strings.Builder
	for _, p := range slices.Sorted(maps.Keys(f.Files)) {
		if strings.HasPrefix(p, "/etc/apt/") {
			sum := sha256.Sum256(f.Files[p].Data)
			fmt.Fprintf(&b, "%s %s\n", p, hex.EncodeToString(sum[:8]))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Packages)) {
		fmt.Fprintf(&b, "/var/lib/dpkg/status %s %s\n", name, f.Packages[name])
	}
	fmt.Fprintf(&b, "/var/lib/apt/lists %s\n", strings.Join(f.Upgradable, ","))
	fmt.Fprintf(&b, "/var/lib/dpkg/held %s\n", strings.Join(f.Held, ","))
	return []byte(b.String())
}

func (f *Fake) dpkgQuery(argv []string) []byte {
	i := slices.Index(argv, "--")
	var b strings.Builder
	if argv[1] == "-L" {
		for _, name := range argv[i+1:] {
			if unit, ok := f.PackageUnits[name]; ok {
				fmt.Fprintf(&b, "/usr/lib/systemd/system/%s\n", unit)
			}
		}
		return []byte(b.String())
	}
	for _, name := range argv[i+1:] {
		if v, ok := f.Packages[name]; ok {
			fmt.Fprintf(&b, "%s\t%s\tii \n", name, v)
		}
	}
	return []byte(b.String())
}

func (f *Fake) apt(argv []string) ([]byte, error) {
	if len(argv) < 2 {
		return nil, nil
	}
	i := slices.Index(argv, "--")
	switch argv[1] {
	case "dist-upgrade":
		var b strings.Builder
		for _, name := range f.Upgradable {
			if v, installed := f.Packages[name]; installed {
				fmt.Fprintf(&b, "Inst %s [%s] (1.1-fake fake [amd64])\n", name, v)
			}
		}
		return []byte(b.String()), nil
	case "install":
		if slices.Contains(argv, "-s") || slices.Contains(argv, "--print-uris") {
			return f.aptPreview(argv[i+1:], slices.Contains(argv, "-s")), nil
		}
		policy := f.Files["/usr/sbin/policy-rc.d"]
		deferred := policy != nil && strings.Contains(string(policy.Data), "exit 101")
		for _, spec := range argv[i+1:] {
			name, version, ok := strings.Cut(spec, "=")
			if !ok {
				version = "1.0-fake"
			}
			if _, installed := f.Packages[name]; !installed {
				for _, p := range f.PackageFiles[name] {
					f.Files[p] = &File{Data: []byte("from package " + name), Mode: 0o644, Owner: "root", Group: "root"}
				}
				if unit, ok := f.PackageUnits[name]; ok {
					u := f.unit(unit)
					u.Enabled, u.Active = true, !deferred
					if deferred {
						log := f.Files["/run/trellis/policy-rc.d.log"]
						if log == nil {
							log = &File{Mode: 0o644, Owner: "root", Group: "root"}
							f.Files["/run/trellis/policy-rc.d.log"] = log
						}
						log.Data = append(log.Data, unit+" start\n"...)
					}
				}
			}
			f.Packages[name] = version
		}
	case "remove":
		for _, name := range argv[i+1:] {
			delete(f.Packages, name)
		}
	}
	return nil, nil
}

func (f *Fake) aptPreview(specs []string, simulate bool) []byte {
	var b strings.Builder
	var names []string
	for _, spec := range specs {
		name, _, _ := strings.Cut(spec, "=")
		if _, installed := f.Packages[name]; !installed {
			names = append(names, name)
		}
	}
	for _, name := range f.Upgradable {
		if _, installed := f.Packages[name]; installed {
			names = append(names, name)
		}
	}
	for _, name := range names {
		if simulate {
			old := ""
			if v, installed := f.Packages[name]; installed {
				old = "[" + v + "] "
			}
			fmt.Fprintf(&b, "Inst %s %s(1.0-fake fake [amd64])\n", name, old)
			continue
		}
		url := "http://deb.example/pool/" + name + "_1.0-fake_amd64.deb"
		fmt.Fprintf(&b, "'%s' %s_1.0-fake_amd64.deb %d SHA256:fake\n", url, name, len("content of "+url))
	}
	return []byte(b.String())
}

func (f *Fake) unit(name string) *Unit {
	u, ok := f.Units[name]
	if !ok {
		u = &Unit{}
		f.Units[name] = u
	}
	return u
}

func (f *Fake) systemctl(argv []string) ([]byte, error) {
	switch argv[1] {
	case "show":
		i := slices.Index(argv, "--")
		var b strings.Builder
		for n, name := range argv[i+1:] {
			if n > 0 {
				b.WriteString("\n")
			}
			u, ok := f.Units[name]
			load, active, file := "not-found", "inactive", ""
			if ok {
				load, file = "loaded", "disabled"
				if u.Enabled {
					file = "enabled"
				}
				if u.Active {
					active = "active"
				}
			}
			fmt.Fprintf(&b, "Id=%s\nLoadState=%s\nActiveState=%s\nUnitFileState=%s\n", name, load, active, file)
		}
		return []byte(b.String()), nil
	case "enable":
		f.unit(argv[len(argv)-1]).Enabled = true
	case "disable":
		unit := argv[len(argv)-1]
		f.unit(unit).Enabled = false
		if slices.Contains(argv, "--now") {
			f.unit(unit).Active = false
		}
	case "start":
		f.unit(argv[2]).Active = true
	case "stop":
		f.unit(argv[2]).Active = false
	}
	return nil, nil
}

var (
	createDBRe   = regexp.MustCompile("CREATE DATABASE IF NOT EXISTS `([^`]+)`")
	createUserRe = regexp.MustCompile(`CREATE USER (?:IF NOT EXISTS )?'([^']*)'@'([^']*)' IDENTIFIED BY '([^']*)'`)
	alterUserRe  = regexp.MustCompile(`ALTER USER '([^']*)'@'([^']*)' IDENTIFIED BY '([^']*)'`)
	dropUserRe   = regexp.MustCompile(`DROP USER IF EXISTS '([^']*)'@'([^']*)'`)
)

func (f *Fake) mariadb(sql string) ([]byte, error) {
	if f.DBDown {
		return nil, fmt.Errorf("mariadb: can't connect to local server through socket")
	}
	if out, err := f.copying(sql); out != nil || err != nil {
		return out, err
	}
	if strings.Contains(sql, "information_schema.SCHEMATA") {
		var b strings.Builder
		for _, db := range slices.Sorted(maps.Keys(f.Databases)) {
			b.WriteString("db " + db + "\n")
		}
		for _, u := range slices.Sorted(maps.Keys(f.DBUsers)) {
			b.WriteString("user " + u + "\n")
		}
		return []byte(b.String()), nil
	}
	for _, m := range createUserRe.FindAllStringSubmatch(sql, -1) {
		if _, ok := f.DBUsers[m[1]+"@"+m[2]]; !ok {
			f.DBUsers[m[1]+"@"+m[2]] = m[3]
		}
	}
	for _, m := range alterUserRe.FindAllStringSubmatch(sql, -1) {
		f.DBUsers[m[1]+"@"+m[2]] = m[3]
	}
	for _, m := range dropUserRe.FindAllStringSubmatch(sql, -1) {
		delete(f.DBUsers, m[1]+"@"+m[2])
	}
	return nil, nil
}

func (f *Fake) certbot(argv []string) error {
	if argv[1] != "certonly" {
		return nil
	}
	name := argv[slices.Index(argv, "--cert-name")+1]
	live := "/etc/letsencrypt/live/" + name
	f.Files[live+"/fullchain.pem"] = &File{Data: []byte("LE CERT " + name), Mode: 0o644, Owner: "root", Group: "root"}
	f.Files[live+"/privkey.pem"] = &File{Data: []byte("LE KEY " + name), Mode: 0o600, Owner: "root", Group: "root"}
	return nil
}
