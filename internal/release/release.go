// Package release activates a built release on a server. It runs inside
// trellis-agent as the web user (deploys never need root), so it depends
// only on host and the standard library.
//
// A deploy is a fixed sequence of steps (Steps is a pure function of the
// Spec): unpack the uploaded artifact into releases/<id>, link shared
// paths, run the Before commands, switch `current` atomically, then the
// Upkeep commands, reload or restart Units, run the After commands and
// prune. What the commands and units are comes from the site's type and
// its deploy settings; this package doesn't know about any of them. A
// failure before the switch removes the new release and leaves the site
// untouched.
package release

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/host"
)

// Root is where sites live.
const Root = "/srv/www"

// Spec describes one release of one site.
type Spec struct {
	Site     string `json:"site"`
	ID       string `json:"id"`       // releases/<ID>
	Artifact string `json:"artifact"` // uploaded .tar.gz on the server
	// Shared links paths in the release to paths under shared/.
	Shared []Link `json:"shared"`
	// Before runs in the new release before the switch (a site type's
	// checks, then deploy.release). A failure removes the release.
	Before []Command `json:"before,omitempty"`
	// Upkeep runs in current right after the switch, before Units (e.g.
	// WordPress's database update, while PHP still serves cached code).
	Upkeep []Command `json:"upkeep,omitempty"`
	// Units are reloaded or restarted through web's sudo rule.
	Units []Unit `json:"units,omitempty"`
	// After runs in current last (deploy.after).
	After []Command `json:"after,omitempty"`
	Env   []string  `json:"env,omitempty"` // for commands: TRELLIS_ENV, …
	Keep  int       `json:"keep"`          // releases to keep
}

// Link is a release-relative path and the shared/-relative path it points to.
type Link struct {
	Path   string `json:"path"`
	Target string `json:"target"`
}

// Command runs as web. Exactly one of Argv or Script is set: a Script (one
// line of shell, or a script file's contents) runs with its #! line, or
// with sh -e without one.
type Command struct {
	Name   string   `json:"name"`
	Argv   []string `json:"argv,omitempty"`
	Script string   `json:"script,omitempty"`
	// Optional failures are reported but don't fail the deploy.
	Optional bool `json:"optional,omitempty"`
}

// Unit actions.
const (
	Reload  = "reload"
	Restart = "restart"
)

// Unit is a systemd unit a deploy reloads or restarts.
type Unit struct {
	Name   string `json:"name"`   // e.g. php8.4-fpm.service
	Action string `json:"action"` // Reload or Restart
}

// Step is one command of a deploy.
type Step struct {
	Name string
	Cmd  host.Cmd
	// Live steps run after the switch: the release is already serving, so
	// a failure no longer rolls back.
	Live bool
	// Optional failures are reported but don't fail the deploy.
	Optional bool
}

func (s Spec) siteDir() string    { return path.Join(Root, s.Site) }
func (s Spec) releaseDir() string { return path.Join(s.siteDir(), "releases", s.ID) }

// Validate rejects specs that could escape the site directory or that
// can't run.
func (s Spec) Validate() error {
	for _, v := range []string{s.Site, s.ID} {
		if v == "" || strings.ContainsAny(v, "/\\") || v == "." || v == ".." {
			return fmt.Errorf("invalid site or release id %q", v)
		}
	}
	for _, l := range s.Shared {
		for _, p := range []string{l.Path, l.Target} {
			if p == "" || path.IsAbs(p) || strings.HasPrefix(path.Clean(p), "..") {
				return fmt.Errorf("invalid shared path %q", p)
			}
		}
	}
	if !path.IsAbs(s.Artifact) {
		return fmt.Errorf("invalid artifact path %q", s.Artifact)
	}
	for _, c := range slices.Concat(s.Before, s.Upkeep, s.After) {
		if (len(c.Argv) == 0) == (c.Script == "") {
			return fmt.Errorf("command %q must set exactly one of argv or script", c.Name)
		}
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

// unit reloads or restarts a unit through web's sudo rule, which allows
// exactly the units its site types deploy.
func unit(u Unit) Step {
	return Step{Name: u.Action + " " + u.Name, Live: true,
		Cmd: host.Cmd{Argv: []string{"sudo", "-n", "/usr/bin/systemctl", u.Action, u.Name}}}
}

// Cmd runs c in dir.
func Cmd(c Command, dir string, env []string) host.Cmd {
	if len(c.Argv) > 0 {
		return in(dir, env, c.Argv...)
	}
	if !strings.HasPrefix(c.Script, "#!") {
		return in(dir, env, "/bin/sh", "-ec", c.Script)
	}
	// A script with its own interpreter: write it out, run it, remove it.
	run := `f=$(mktemp) && cat >"$f" && chmod 0700 "$f" && { "$f" </dev/null; s=$?; rm -f "$f"; exit $s; }`
	cmd := in(dir, env, "/bin/sh", "-c", run)
	cmd.Stdin = []byte(c.Script)
	return cmd
}

func switchTo(siteDir, id string) host.Cmd {
	return in(siteDir, nil, "/bin/sh", "-c", `ln -sfn "releases/$1" current.new && mv -T current.new current`, "sh", id)
}

// Steps is the deploy sequence for s.
func Steps(s Spec) []Step {
	site, rel := s.siteDir(), s.releaseDir()
	current := path.Join(site, "current")
	env := append([]string{"TRELLIS_SITE=" + s.Site, "TRELLIS_RELEASE=" + rel, "TRELLIS_CURRENT=" + current}, s.Env...)
	steps := []Step{
		// mkdir (not install -d) so an existing release is an error, not reused.
		{Name: "create " + rel, Cmd: host.Cmd{Argv: []string{"mkdir", "-m", "0755", rel}}},
		{Name: "unpack", Cmd: in(rel, nil, "tar", "-xzf", s.Artifact, "-C", rel)},
	}
	for _, l := range s.Shared {
		link, target := path.Join(rel, l.Path), path.Join(site, l.Target)
		steps = append(steps, Step{Name: "link " + l.Path + " → " + l.Target,
			Cmd: in(rel, nil, "/bin/sh", "-c", `rm -rf "$1" && mkdir -p "$(dirname "$1")" && ln -s "$2" "$1"`, "sh", link, target)})
	}
	for _, c := range s.Before {
		steps = append(steps, Step{Name: c.Name, Optional: c.Optional, Cmd: Cmd(c, rel, env)})
	}
	steps = append(steps, Step{Name: "switch current → " + s.ID, Cmd: switchTo(site, s.ID)})
	for _, c := range s.Upkeep {
		steps = append(steps, Step{Name: c.Name, Live: true, Optional: c.Optional, Cmd: Cmd(c, current, env)})
	}
	for _, u := range s.Units {
		steps = append(steps, unit(u))
	}
	for _, c := range s.After {
		steps = append(steps, Step{Name: c.Name, Live: true, Optional: c.Optional, Cmd: Cmd(c, current, env)})
	}
	keep := s.Keep
	if keep < 1 {
		keep = 5
	}
	steps = append(steps,
		Step{Name: "prune releases (keep " + strconv.Itoa(keep) + ")", Live: true, Optional: true,
			Cmd: in(path.Join(site, "releases"), nil, "/bin/sh", "-c", `ls -1 | sort -r | tail -n +$(($1 + 1)) | xargs -r rm -rf --`, "sh", strconv.Itoa(keep))},
		// Also artifacts failed deploys left behind (an hour old, so never
		// one a deploy is uploading).
		Step{Name: "remove artifacts", Live: true, Optional: true, Cmd: host.Cmd{Argv: []string{"/bin/sh", "-c",
			`rm -f "$1" && find . -maxdepth 1 -name '*.tar.gz' -mmin +60 -delete`, "sh", s.Artifact}, Dir: path.Dir(s.Artifact)}},
	)
	return steps
}

// Activate runs the deploy. log receives each step and its outcome.
func Activate(ctx context.Context, h host.Host, s Spec, log func(step, detail string)) error {
	if err := s.Validate(); err != nil {
		return err
	}
	var warnings []error
	created := false // only ever remove a release this run created
	for i, st := range Steps(s) {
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
			// Not live yet: remove the half-made release; the site is untouched.
			if created {
				_, _ = h.Run(ctx, host.Cmd{Argv: []string{"rm", "-rf", s.releaseDir()}})
			}
			return fmt.Errorf("%w (the site is unchanged)", err)
		default:
			return fmt.Errorf("%w (release %s is live)", err, s.ID)
		}
	}
	if len(warnings) > 0 {
		log("done", fmt.Sprintf("%d warning(s)", len(warnings)))
	}
	return nil
}

func trimOutput(out []byte) string {
	if s := strings.TrimSpace(string(out)); s != "" {
		return ": " + s
	}
	return ""
}

// Previous returns the release before current in releases (sorted by name).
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

// Current is site's current release ("" when it has none, or current is
// a directory: development's mounted files).
func Current(ctx context.Context, h host.Host, site string) string {
	out, err := h.Run(ctx, host.Cmd{Argv: []string{"readlink", path.Join(Root, site, "current")}})
	link := strings.TrimSpace(string(out))
	if err != nil || link == "" {
		return ""
	}
	return path.Base(link)
}

// Rollback switches site's current release to the previous one, then
// reloads or restarts units as a deploy would. It returns the (from, to)
// releases.
func Rollback(ctx context.Context, h host.Host, site string, units []Unit, log func(step, detail string)) (from, to string, err error) {
	s := Spec{Site: site, ID: "x", Artifact: "/x", Units: units}
	if err := s.Validate(); err != nil {
		return "", "", err
	}
	dir := s.siteDir()
	out, err := h.Run(ctx, host.Cmd{Argv: []string{"readlink", path.Join(dir, "current")}})
	if err != nil {
		return "", "", fmt.Errorf("%s has no current release", site)
	}
	from = path.Base(strings.TrimSpace(string(out)))
	out, err = h.Run(ctx, host.Cmd{Argv: []string{"ls", "-1", path.Join(dir, "releases")}})
	if err != nil {
		return "", "", err
	}
	if to, err = Previous(strings.Fields(string(out)), from); err != nil {
		return from, "", err
	}
	steps := []Step{{Name: "switch current → " + to, Cmd: switchTo(dir, to)}}
	for _, u := range units {
		steps = append(steps, unit(u))
	}
	for _, st := range steps {
		log(st.Name, "")
		if out, err := h.Run(ctx, st.Cmd); err != nil {
			return from, to, fmt.Errorf("%s: %w%s", st.Name, err, trimOutput(out))
		}
	}
	return from, to, nil
}
