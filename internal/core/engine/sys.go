package engine

import (
	"bufio"
	"bytes"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// AptEnv is the standard non-interactive environment for apt/dpkg calls.
var AptEnv = []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=a"}

func dpkgQueryCmd(names []string) host.Cmd {
	argv := append([]string{"dpkg-query", "-W", "-f", "${Package}\t${Version}\t${db:Status-Abbrev}\n", "--"}, names...)
	return host.Cmd{Argv: argv}
}

// parseDpkg returns installed packages. Per core/v1 Section 5.1, a package
// counts as installed only when its trimmed status is "ii" or "hi" with no
// error flag (excluding e.g. "iiR" reinstall-required).
func parseDpkg(out []byte) map[string]string {
	pkgs := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) != 3 {
			continue
		}
		st := strings.TrimSpace(f[2])
		if st == "ii" || st == "hi" {
			pkgs[f[0]] = f[1]
		}
	}
	return pkgs
}

func aptRemoveCmd(names []string) host.Cmd {
	return host.Cmd{Argv: append([]string{"apt-get", "remove", "-y", "-q", "--"}, names...), Env: AptEnv}
}

const unitProps = "Id,LoadState,ActiveState,UnitFileState"

func systemctlShowCmd(units []string) host.Cmd {
	return host.Cmd{Argv: append([]string{"systemctl", "show", "--property=" + unitProps, "--"}, units...)}
}

func parseSystemctlShow(out []byte) map[string]state.Unit {
	units := map[string]state.Unit{}
	var id string
	var u state.Unit
	flush := func() {
		if id != "" {
			units[id] = u
		}
		id, u = "", state.Unit{}
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "Id":
			id = v
		case "LoadState":
			u.LoadState = v
		case "ActiveState":
			u.ActiveState = v
		case "UnitFileState":
			u.UnitFileState = v
		}
	}
	flush()
	return units
}

// OSRelease extracts "<ID>-<VERSION_ID>" from /etc/os-release bytes.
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
	if id == "" {
		return ""
	}
	return id + "-" + version
}
