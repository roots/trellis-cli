package engine

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
)

// Non-normative package installation optimizations (core/v1 Appendix A):
// parallel .deb prefetch, policy-rc.d deferred daemon starts, and
// generation-1 --force-unsafe-io.

const (
	policyRCD   = "/usr/sbin/policy-rc.d"
	prefetchers = 8
)

var aptBaseArgs = []string{"-y", "-q", "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold"}

func (r *run) policyMark() string {
	return "# core/v1 (" + r.paths.Namespace + "): defers daemon starts during package install."
}

func (r *run) policyScript() string {
	return "#!/bin/sh\n" + r.policyMark() + "\n" +
		"mkdir -p " + path.Dir(r.paths.PolicyLogPath) + " && echo \"$*\" >> " + r.paths.PolicyLogPath + "\nexit 101\n"
}

func aptPackageArgs(pkgs []manifest.Package) []string {
	args := []string{"--"}
	for _, p := range pkgs {
		if p.Version != "" {
			args = append(args, p.Name+"="+p.Version)
		} else {
			args = append(args, p.Name)
		}
	}
	return args
}

func aptInstallCmd(pkgs []manifest.Package, extra ...string) host.Cmd {
	argv := slices.Concat([]string{"apt-get", "install"}, aptBaseArgs, extra, aptPackageArgs(pkgs))
	return host.Cmd{Argv: argv, Env: AptEnv}
}

var instRe = regexp.MustCompile(`^Inst (\S+) (\[|\()`)

func parseSimulate(out []byte) (touched []string, ok bool) {
	insts := 0
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case f[0] == "Inst":
			insts++
			m := instRe.FindStringSubmatch(line)
			if m == nil {
				return nil, false
			}
			if m[2] == "[" {
				touched = append(touched, m[1])
			}
		case f[0] == "Remv":
			if len(f) < 2 {
				return nil, false
			}
			touched = append(touched, f[1])
		}
	}
	return touched, insts > 0
}

func (r *run) touchedInstalled(pkgs []manifest.Package) (touched []string, ok bool, err error) {
	out, err := r.h.Run(r.ctx, host.Cmd{Argv: slices.Concat([]string{"apt-get", "install", "-s", "-q"}, aptPackageArgs(pkgs)), Env: AptEnv})
	if err != nil {
		return nil, false, err
	}
	touched, ok = parseSimulate(out)
	return touched, ok, nil
}

// UpgradableCmd simulates a dist-upgrade to list waiting package updates.
var UpgradableCmd = host.Cmd{Argv: []string{"apt-get", "dist-upgrade", "-s", "-q"}, Env: AptEnv}

// ParseUpgradable parses the output of UpgradableCmd.
func ParseUpgradable(out []byte) []string {
	var names []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if m := instRe.FindStringSubmatch(sc.Text()); m != nil && m[2] == "[" {
			names = append(names, m[1])
		}
	}
	return names
}

var daemonFileRe = regexp.MustCompile(`^(/usr)?/lib/systemd/system/[^/]+\.(service|socket|timer|path)$|^/etc/init\.d/`)

func (r *run) shipDaemons(names []string) (bool, error) {
	if len(names) == 0 {
		return false, nil
	}
	out, err := r.h.Run(r.ctx, host.Cmd{Argv: slices.Concat([]string{"dpkg-query", "-L", "--"}, names)})
	if err != nil {
		return true, nil
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if daemonFileRe.MatchString(sc.Text()) {
			return true, nil
		}
	}
	return false, nil
}

type debURI struct {
	url, name string
	size      int64
}

func parsePrintURIs(out []byte) []debURI {
	var debs []debURI
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 3 || !strings.HasPrefix(f[0], "'") {
			continue
		}
		u := strings.Trim(f[0], "'")
		name := f[1]
		size, _ := strconv.ParseInt(f[2], 10, 64)
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			continue
		}
		if name != path.Base(name) || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".deb") {
			continue
		}
		debs = append(debs, debURI{url: u, name: name, size: size})
	}
	return debs
}

func (r *run) prefetch(pkgs []manifest.Package) {
	if cfg, err := r.h.Run(r.ctx, host.Cmd{Argv: []string{"apt-config", "dump", "Acquire"}}); err != nil ||
		bytes.Contains(bytes.ToLower(cfg), []byte("proxy")) {
		return
	}
	out, err := r.h.Run(r.ctx, host.Cmd{Argv: slices.Concat([]string{"apt-get", "install", "-qq", "--print-uris"}, aptPackageArgs(pkgs)), Env: AptEnv})
	if err != nil {
		return
	}
	debs := parsePrintURIs(out)
	if len(debs) == 0 {
		return
	}
	var total int64
	for _, d := range debs {
		total += d.size
	}
	r.log("fetch", fmt.Sprintf("%d packages (%.1f MB)", len(debs), float64(total)/1e6), "")
	work := make(chan debURI)
	var wg sync.WaitGroup
	for range min(prefetchers, len(debs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range work {
				data, err := r.h.Fetch(r.ctx, d.url)
				if err != nil || (d.size > 0 && int64(len(data)) != d.size) {
					continue
				}
				_ = r.h.WriteFile("/var/cache/apt/archives/"+d.name, data, 0o644, "root", "root", nil)
			}
		}()
	}
	for _, d := range debs {
		work <- d
	}
	close(work)
	wg.Wait()
}

func (r *run) removeStalePolicy() error {
	b, err := r.h.ReadFile(policyRCD)
	if err != nil || !bytes.Contains(b, []byte(r.policyMark())) {
		return nil
	}
	return r.h.Remove(policyRCD)
}

func (r *run) canDeferStarts(pkgs []manifest.Package) (bool, error) {
	if info, err := r.h.Stat(policyRCD, false); err != nil || info.Exists {
		return false, err
	}
	touched, ok, err := r.touchedInstalled(pkgs)
	if err != nil || !ok {
		return false, err
	}
	daemons, err := r.shipDaemons(touched)
	return !daemons, err
}

func (r *run) installDeferred(pkgs []manifest.Package) error {
	if err := r.h.WriteFile(policyRCD, []byte(r.policyScript()), 0o755, "root", "root", nil); err != nil {
		return err
	}
	return errors.Join(r.install(pkgs), r.h.Remove(policyRCD))
}

func (r *run) install(pkgs []manifest.Package) error {
	if !r.firstConverge {
		_, err := r.h.Run(r.ctx, aptInstallCmd(pkgs))
		return err
	}
	_, err := r.h.Run(r.ctx, aptInstallCmd(pkgs, "-o", "Dpkg::Options::=--force-unsafe-io"))
	_, syncErr := r.h.Run(r.ctx, host.Cmd{Argv: []string{"sync"}})
	return errors.Join(err, syncErr)
}

var unitSuffixes = []string{".service", ".socket", ".timer", ".path", ".target", ".mount"}

func parseDenied(log []byte) []string {
	var units []string
	sc := bufio.NewScanner(bytes.NewReader(log))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		action := strings.Trim(f[1], "()")
		if action != "start" && action != "restart" {
			continue
		}
		unit := f[0]
		if !slices.ContainsFunc(unitSuffixes, func(s string) bool { return strings.HasSuffix(unit, s) }) {
			unit += ".service"
		}
		if !slices.Contains(units, unit) {
			units = append(units, unit)
		}
	}
	return units
}

func (r *run) startDeferred() error {
	log, err := r.h.ReadFile(r.paths.PolicyLogPath)
	if err != nil || len(log) == 0 {
		return nil
	}
	var units []string
	for _, u := range parseDenied(log) {
		if svc := r.desired.Get(manifest.ID{Kind: manifest.KindUnit, Name: u}); svc == nil || svc.Unit.Active {
			units = append(units, u)
		}
	}
	if len(units) > 0 {
		out, err := r.h.Run(r.ctx, systemctlShowCmd(units))
		if err != nil {
			return err
		}
		live := parseSystemctlShow(out)
		for _, u := range units {
			if s, ok := live[u]; !ok || s.Active() || (!s.Enabled() && !r.wantsActive(u)) {
				continue
			}
			r.log("start", u, "deferred from package install")
			if _, err := r.h.Run(r.ctx, host.Cmd{Argv: []string{"systemctl", "start", u}}); err != nil {
				return err
			}
			r.started[u] = true
		}
	}
	return r.h.Remove(r.paths.PolicyLogPath)
}

func (r *run) wantsActive(unit string) bool {
	svc := r.desired.Get(manifest.ID{Kind: manifest.KindUnit, Name: unit})
	return svc != nil && svc.Unit.Active
}
