// Package release implements the apps/v1 atomic release and rollback protocol
// (docs/spec/03-apps.md Section 5). It runs inside the agent as the
// unprivileged runtime/deploy user and depends only on internal/core and stdlib.
package release

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/core/host"
)

// DefaultRoot is where apps live when Spec.Root is omitted.
const DefaultRoot = "/srv/apps"

// Spec is the apps/v1 ReleaseSpec payload for release/deploy.
type Spec struct {
	App      string       `json:"app"`
	Root     string       `json:"root,omitempty"`
	ID       string       `json:"id"`
	Artifact string       `json:"artifact"`
	Shared   []Link       `json:"shared,omitempty"`
	Before   []Command    `json:"before,omitempty"`
	Upkeep   []Command    `json:"upkeep,omitempty"`
	Units    []Unit       `json:"units,omitempty"`
	Health   *HealthCheck `json:"health,omitempty"`
	After    []Command    `json:"after,omitempty"`
	Env      []string     `json:"env,omitempty"`
	// EnvFile is an optional app-relative env file (for example "shared/.env")
	// loaded into Before, Upkeep, and After command environments.
	EnvFile string `json:"env_file,omitempty"`
	Keep    int    `json:"keep,omitempty"`
}

// RollbackSpec is the apps/v1 payload for release/rollback.
type RollbackSpec struct {
	App   string `json:"app"`
	Root  string `json:"root,omitempty"`
	Units []Unit `json:"units,omitempty"`
}

// Link maps a release-relative path to a shared/-relative target.
type Link struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

// Command runs as the unprivileged app user. Exactly one of Argv or Script is set.
type Command struct {
	Name     string   `json:"name"`
	Argv     []string `json:"argv,omitempty"`
	Script   string   `json:"script,omitempty"`
	Optional bool     `json:"optional,omitempty"`
}

// Unit actions.
const (
	Reload  = "reload"
	Restart = "restart"
)

// Unit is a systemd unit reloaded or restarted via scoped sudo.
type Unit struct {
	Name   string `json:"name"`
	Action string `json:"action"`
}

// HealthCheck verifies a newly switched release before completing the deploy.
// Exactly one of URL or Command is set.
type HealthCheck struct {
	URL            string   `json:"url,omitempty"`
	Command        []string `json:"command,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	IntervalMS     int      `json:"interval_ms,omitempty"`
}

// Step is one deterministic command in Steps(s).
type Step struct {
	Name     string
	Cmd      host.Cmd
	Live     bool
	Optional bool
}

func (s Spec) root() string {
	if s.Root != "" {
		return s.Root
	}
	return DefaultRoot
}

func (s Spec) appDir() string     { return path.Join(s.root(), s.App) }
func (s Spec) releaseDir() string { return path.Join(s.appDir(), "releases", s.ID) }

// Validate checks Spec against apps/v1 Section 5.1 rules.
func (s Spec) Validate() error {
	for _, v := range []string{s.App, s.ID} {
		if v == "" || strings.ContainsAny(v, `/\`) || v == "." || v == ".." {
			return fmt.Errorf("invalid app or release id %q", v)
		}
	}
	r := s.root()
	if !path.IsAbs(r) || path.Clean(r) != r {
		return fmt.Errorf("invalid root path %q", r)
	}
	if !path.IsAbs(s.Artifact) {
		return fmt.Errorf("invalid artifact path %q", s.Artifact)
	}
	for _, l := range s.Shared {
		for _, p := range []string{l.Path, l.Target} {
			if p == "" || path.IsAbs(p) || strings.HasPrefix(path.Clean(p), "..") {
				return fmt.Errorf("invalid shared path %q", p)
			}
		}
	}
	for _, c := range slices.Concat(s.Before, s.Upkeep, s.After) {
		if (len(c.Argv) == 0) == (c.Script == "") {
			return fmt.Errorf("command %q must set exactly one of argv or script", c.Name)
		}
	}
	if s.EnvFile != "" && (path.IsAbs(s.EnvFile) || strings.HasPrefix(path.Clean(s.EnvFile), "..")) {
		return fmt.Errorf("invalid env_file path %q", s.EnvFile)
	}
	if s.Health != nil && (s.Health.URL == "") == (len(s.Health.Command) == 0) {
		return errors.New("health check must set exactly one of url or command")
	}
	return validateUnits(s.Units)
}

// Validate checks RollbackSpec.
func (s RollbackSpec) Validate() error {
	if s.App == "" || strings.ContainsAny(s.App, `/\`) || s.App == "." || s.App == ".." {
		return fmt.Errorf("invalid app name %q", s.App)
	}
	r := s.Root
	if r == "" {
		r = DefaultRoot
	}
	if !path.IsAbs(r) || path.Clean(r) != r {
		return fmt.Errorf("invalid root path %q", r)
	}
	return validateUnits(s.Units)
}

func validateUnits(units []Unit) error {
	for _, u := range units {
		if u.Action != Reload && u.Action != Restart {
			return fmt.Errorf("unit %s: invalid action %q", u.Name, u.Action)
		}
		if u.Name == "" || strings.ContainsAny(u.Name, "/ ") {
			return fmt.Errorf("invalid unit %q", u.Name)
		}
	}
	return nil
}

func in(dir string, env []string, argv ...string) host.Cmd {
	return host.Cmd{Argv: argv, Dir: dir, Env: env}
}

func unitStep(u Unit) Step {
	return Step{
		Name: u.Action + " " + u.Name,
		Live: true,
		Cmd:  host.Cmd{Argv: []string{"sudo", "-n", "/usr/bin/systemctl", u.Action, u.Name}},
	}
}

// Cmd builds the host.Cmd for c in dir with env.
func Cmd(c Command, dir string, env []string) host.Cmd {
	if len(c.Argv) > 0 {
		return in(dir, env, c.Argv...)
	}
	if !strings.HasPrefix(c.Script, "#!") {
		return in(dir, env, "/bin/sh", "-ec", c.Script)
	}
	run := `f=$(mktemp) && cat >"$f" && chmod 0700 "$f" && { "$f" </dev/null; s=$?; rm -f "$f"; exit $s; }`
	cmd := in(dir, env, "/bin/sh", "-c", run)
	cmd.Stdin = []byte(c.Script)
	return cmd
}

func switchTo(appDir, id string) host.Cmd {
	return in(appDir, nil, "/bin/sh", "-c", `ln -sfn "releases/$1" current.new && mv -T current.new current`, "sh", id)
}

// Steps returns the pure deterministic deploy step sequence for s (excluding
// the optional in-process HTTP health probe, which runs right after units).
func Steps(s Spec) []Step {
	appDir, rel := s.appDir(), s.releaseDir()
	current := path.Join(appDir, "current")
	env := append([]string{
		"APP_NAME=" + s.App,
		"APP_RELEASE=" + rel,
		"APP_CURRENT=" + current,
	}, s.Env...)

	steps := []Step{
		{Name: "create " + rel, Cmd: host.Cmd{Argv: []string{"mkdir", "-m", "0755", rel}}},
		{Name: "unpack", Cmd: in(rel, nil, "tar", "-xzf", s.Artifact, "-C", rel)},
	}
	for _, l := range s.Shared {
		link, target := path.Join(rel, l.Path), path.Join(appDir, l.Target)
		steps = append(steps, Step{
			Name: "link " + l.Path + " -> " + l.Target,
			Cmd:  in(rel, nil, "/bin/sh", "-c", `rm -rf "$1" && mkdir -p "$(dirname "$1")" && ln -s "$2" "$1"`, "sh", link, target),
		})
	}
	for _, c := range s.Before {
		steps = append(steps, Step{Name: c.Name, Optional: c.Optional, Cmd: Cmd(c, rel, env)})
	}
	steps = append(steps, Step{Name: "switch current -> " + s.ID, Cmd: switchTo(appDir, s.ID)})
	for _, c := range s.Upkeep {
		steps = append(steps, Step{Name: c.Name, Live: true, Optional: c.Optional, Cmd: Cmd(c, current, env)})
	}
	for _, u := range s.Units {
		steps = append(steps, unitStep(u))
	}
	for _, c := range s.After {
		steps = append(steps, Step{Name: c.Name, Live: true, Optional: c.Optional, Cmd: Cmd(c, current, env)})
	}
	keep := s.Keep
	if keep < 1 {
		keep = 5
	}
	steps = append(steps,
		Step{
			Name: "prune releases (keep " + strconv.Itoa(keep) + ")", Live: true, Optional: true,
			Cmd: in(path.Join(appDir, "releases"), nil, "/bin/sh", "-c",
				`ls -1 | sort -r | tail -n +$(($1 + 1)) | xargs -r rm -rf --`, "sh", strconv.Itoa(keep)),
		},
		Step{
			Name: "remove artifacts", Live: true, Optional: true,
			Cmd: host.Cmd{
				Argv: []string{"/bin/sh", "-c", `rm -f "$1" && find . -maxdepth 1 -name '*.tar.gz' -mmin +60 -delete`, "sh", s.Artifact},
				Dir:  path.Dir(s.Artifact),
			},
		},
	)
	return steps
}

// Activate runs a deploy on h, including health check and automatic rollback
// when Health fails (apps/v1 Section 5.1).
func Activate(ctx context.Context, h host.Host, s Spec, log func(step, detail string)) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if log == nil {
		log = func(string, string) {}
	}
	if s.EnvFile != "" {
		if extra, err := loadEnvFile(h, path.Join(s.appDir(), s.EnvFile)); err != nil {
			return fmt.Errorf("read env_file %s: %w", s.EnvFile, err)
		} else if len(extra) > 0 {
			// EnvFile vars come first so explicit s.Env and APP_* override them.
			s.Env = append(extra, s.Env...)
		}
	}
	prev := Current(ctx, h, s.root(), s.App)

	steps := Steps(s)
	// Locate where health check runs: right after units (before after & prune).
	healthIdx := len(steps) - 2 - len(s.After)
	var warnings []error
	created := false

	for i, st := range steps {
		if i == healthIdx && s.Health != nil {
			log("health check", "")
			if err := runHealth(ctx, h, s.appDir(), s.Health); err != nil {
				if prev != "" {
					log("rollback", "health check failed; switching back to "+prev)
					_, _ = h.Run(ctx, switchTo(s.appDir(), prev))
					for _, u := range s.Units {
						_, _ = h.Run(ctx, unitStep(u).Cmd)
					}
					_, _ = h.Run(ctx, host.Cmd{Argv: []string{"rm", "-rf", s.releaseDir()}})
					return fmt.Errorf("health check failed (rolled back to %s): %w", prev, err)
				}
				return fmt.Errorf("health check failed (release %s is live): %w", s.ID, err)
			}
		}
		log(st.Name, "")
		out, err := h.Run(ctx, st.Cmd)
		if err == nil {
			created = created || i == 0
			continue
		}
		err = fmt.Errorf("%s: %w%s", st.Name, err, trimOutput(out))
		switch {
		case st.Optional:
			log(st.Name, "warning: "+err.Error())
			warnings = append(warnings, err)
		case !st.Live:
			if created {
				_, _ = h.Run(ctx, host.Cmd{Argv: []string{"rm", "-rf", s.releaseDir()}})
			}
			return fmt.Errorf("%w (the app is unchanged)", err)
		default:
			return fmt.Errorf("%w (release %s is live)", err, s.ID)
		}
	}
	if len(warnings) > 0 {
		log("done", fmt.Sprintf("%d warning(s)", len(warnings)))
	}
	return nil
}

func runHealth(ctx context.Context, h host.Host, appDir string, hc *HealthCheck) error {
	timeout := time.Duration(hc.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	interval := time.Duration(hc.IntervalMS) * time.Millisecond
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	var lastErr error
	for {
		if hc.URL != "" {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, hc.URL, nil)
			if err != nil {
				return err
			}
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					return nil
				}
				lastErr = fmt.Errorf("GET %s: status %d", hc.URL, resp.StatusCode)
			} else {
				lastErr = err
			}
		} else {
			_, err := h.Run(ctx, in(path.Join(appDir, "current"), nil, hc.Command...))
			if err == nil {
				return nil
			}
			lastErr = err
		}
		if time.Now().After(deadline) {
			return lastErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// Current returns the active release ID for app under root ("" if none or mounted dir).
func Current(ctx context.Context, h host.Host, root, app string) string {
	if root == "" {
		root = DefaultRoot
	}
	out, err := h.Run(ctx, host.Cmd{Argv: []string{"readlink", "--", path.Join(root, app, "current")}})
	link := strings.TrimSpace(string(out))
	if err != nil || link == "" {
		return ""
	}
	return path.Base(link)
}

// Previous returns the release immediately preceding current in releases.
func Previous(releases []string, current string) (string, error) {
	rs := slices.Clone(releases)
	slices.Sort(rs)
	i := slices.Index(rs, current)
	switch {
	case i < 0:
		return "", fmt.Errorf("current release %q not found in releases/", current)
	case i == 0:
		return "", errors.New("no earlier release to roll back to")
	}
	return rs[i-1], nil
}

// Rollback switches app back to its previous release and runs units.
func Rollback(ctx context.Context, h host.Host, spec RollbackSpec, log func(step, detail string)) (from, to string, err error) {
	if err := spec.Validate(); err != nil {
		return "", "", err
	}
	if log == nil {
		log = func(string, string) {}
	}
	root := spec.Root
	if root == "" {
		root = DefaultRoot
	}
	appDir := path.Join(root, spec.App)
	out, err := h.Run(ctx, host.Cmd{Argv: []string{"readlink", "--", path.Join(appDir, "current")}})
	if err != nil {
		return "", "", fmt.Errorf("%s has no current release", spec.App)
	}
	from = path.Base(strings.TrimSpace(string(out)))
	out, err = h.Run(ctx, host.Cmd{Argv: []string{"ls", "-1", "--", path.Join(appDir, "releases")}})
	if err != nil {
		return "", "", err
	}
	if to, err = Previous(strings.Fields(string(out)), from); err != nil {
		return from, "", err
	}
	steps := []Step{{Name: "switch current -> " + to, Cmd: switchTo(appDir, to)}}
	for _, u := range spec.Units {
		steps = append(steps, unitStep(u))
	}
	for _, st := range steps {
		log(st.Name, "")
		if out, err := h.Run(ctx, st.Cmd); err != nil {
			return from, to, fmt.Errorf("%s: %w%s", st.Name, err, trimOutput(out))
		}
	}
	return from, to, nil
}

func loadEnvFile(h host.Host, p string) ([]string, error) {
	b, err := h.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var env []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			q := v[0]
			v = v[1 : len(v)-1]
			if q == '"' {
				v = strings.NewReplacer(`\"`, `"`, `\n`, "\n", `\\`, `\`).Replace(v)
			} else {
				v = strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(v)
			}
		}
		if k != "" {
			env = append(env, k+"="+v)
		}
	}
	return env, sc.Err()
}

func trimOutput(out []byte) string {
	if s := strings.TrimSpace(string(out)); s != "" {
		return ": " + s
	}
	return ""
}
