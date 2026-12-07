package engine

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
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// Event reports progress during apply.
type Event struct {
	Op      string `json:"op"`
	Target  string `json:"target"`
	Message string `json:"message,omitempty"`
}

func (e Event) String() string {
	s := fmt.Sprintf("  %-8s %s", e.Op, e.Target)
	if e.Message != "" {
		s += "  (" + e.Message + ")"
	}
	return s
}

// Options configures Apply.
type Options struct {
	Paths     state.Paths
	Providers *Registry
	Log       func(Event)
	Now       func() time.Time
}

// Result summarises an apply run.
type Result struct {
	Generation int      `json:"generation"`
	Changed    int      `json:"changed"`
	Notified   []string `json:"notified,omitempty"`
}

// Apply executes plan p on h, converging it to desired (core/v1 Section 8.2):
//  1. Phases 1..5 (repos, packages, identity, files, services)
//  2. Prune removed resources in reverse phase order (post -> repos)
//  3. Flush deferred unit notifications (gated by check + file rollback)
//  4. Phase 6 (post): stateful providers and exec resources
//  5. Flush unit notifications triggered in post
//  6. Record redacted generation (with pending items on failure)
func Apply(ctx context.Context, h host.Host, desired *manifest.Manifest, p *Plan, prev *state.Generation, opts Options) (*Result, error) {
	if opts.Log == nil {
		opts.Log = func(Event) {}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	r := &run{
		ctx:           ctx,
		h:             h,
		opts:          opts,
		paths:         opts.Paths,
		reg:           opts.Providers,
		desired:       desired,
		backups:       map[string]backup{},
		completed:     map[manifest.ID]bool{},
		started:       map[string]bool{},
		stopped:       map[string]bool{},
		triggers:      map[string][]string{},
		deferred:      map[string]manifest.Notify{},
		firstConverge: prev == nil || (prev.Failed && prev.Number == 1),
	}
	for i := range desired.Resources {
		r.completed[desired.Resources[i].ID()] = true
	}
	for _, a := range p.Actions {
		if a.Op != OpPrune {
			r.completed[a.ID()] = false
		}
	}

	err := r.removeStalePolicy()
	if err == nil {
		err = r.execute(p)
	}
	if recErr := r.record(desired, prev, p.Generation, err != nil); recErr != nil {
		return nil, fmt.Errorf("record generation: %w", recErr)
	}
	if err != nil {
		return nil, err
	}
	return &Result{Generation: p.Generation, Changed: len(p.Actions), Notified: r.notified}, nil
}

type backup struct {
	info state.FileInfo
	data []byte
}

type run struct {
	ctx           context.Context
	h             host.Host
	opts          Options
	paths         state.Paths
	reg           *Registry
	desired       *manifest.Manifest
	installed     bool
	backups       map[string]backup
	completed     map[manifest.ID]bool
	started       map[string]bool
	stopped       map[string]bool
	relink        bool
	firstConverge bool
	triggers      map[string][]string
	deferred      map[string]manifest.Notify
	order         []string
	notified      []string
}

func (r *run) log(op, target, msg string) {
	r.opts.Log(Event{Op: op, Target: target, Message: msg})
}

func (r *run) execute(p *Plan) error {
	byPhase := map[manifest.Phase][]Action{}
	var prunes []Action
	for _, a := range p.Actions {
		if a.Op == OpPrune {
			prunes = append(prunes, a)
		} else {
			byPhase[a.Resource.Phase] = append(byPhase[a.Resource.Phase], a)
		}
	}

	prePost := []manifest.Phase{
		manifest.PhaseRepos,
		manifest.PhasePackages,
		manifest.PhaseIdentity,
		manifest.PhaseFiles,
		manifest.PhaseServices,
	}
	for _, phase := range prePost {
		acts := byPhase[phase]
		if phase == manifest.PhaseFiles && r.installed {
			extra, err := r.recheckAbsent(acts)
			if err != nil {
				return err
			}
			acts = append(acts, extra...)
		}
		if phase == manifest.PhaseServices {
			if err := r.startDeferred(); err != nil {
				return err
			}
			if r.installed {
				var err error
				if acts, err = r.recheckServices(acts); err != nil {
					return err
				}
			}
		}
		if len(acts) == 0 {
			continue
		}
		if err := r.phase(acts); err != nil {
			return err
		}
	}
	if err := r.prune(prunes); err != nil {
		return err
	}
	if err := r.flushDeferred(); err != nil {
		return err
	}

	// Phase 6 (post): notifications triggered during post always run, even
	// if a unit was freshly started during services.
	r.started = map[string]bool{}
	if postActs := byPhase[manifest.PhasePost]; len(postActs) > 0 {
		if err := r.phase(postActs); err != nil {
			return err
		}
		if err := r.flushDeferred(); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) recheckServices(acts []Action) ([]Action, error) {
	var units []string
	for _, a := range acts {
		if a.Resource.Kind == manifest.KindUnit && (slices.Contains(a.Reasons, "start") || slices.Contains(a.Reasons, "enable")) {
			units = append(units, a.Resource.Unit.Unit)
		}
	}
	if len(units) == 0 {
		return acts, nil
	}
	out, err := r.h.Run(r.ctx, systemctlShowCmd(units))
	if err != nil {
		return nil, err
	}
	live := parseSystemctlShow(out)
	kept := acts[:0:0]
	for _, a := range acts {
		if u, ok := live[a.Resource.Unit.Unit]; ok && a.Resource.Kind == manifest.KindUnit {
			a.Reasons = slices.DeleteFunc(slices.Clone(a.Reasons), func(s string) bool {
				return (s == "start" && u.Active()) || (s == "enable" && u.Enabled())
			})
			if len(a.Reasons) == 0 {
				r.completed[a.ID()] = true
				continue
			}
		}
		kept = append(kept, a)
	}
	return kept, nil
}

func (r *run) phase(acts []Action) error {
	var pkgs []Action
	for _, a := range acts {
		if a.Resource.Kind == manifest.KindPackage {
			pkgs = append(pkgs, a)
			continue
		}
		if err := r.applyOne(a); err != nil {
			return fmt.Errorf("%s: %w", a.ID(), err)
		}
		r.completed[a.ID()] = true
	}
	if r.relink {
		r.relink = false
		if _, err := r.h.Run(r.ctx, host.Cmd{Argv: []string{"systemctl", "daemon-reload"}}); err != nil {
			return err
		}
	}
	if len(pkgs) > 0 {
		if err := r.installPackages(pkgs); err != nil {
			return err
		}
	}
	return r.notify(acts)
}

func (r *run) installPackages(acts []Action) error {
	pkgs := make([]manifest.Package, len(acts))
	names := make([]string, len(acts))
	for i, a := range acts {
		pkgs[i] = *a.Resource.Package
		names[i] = a.Resource.Name
	}
	r.prefetch(pkgs)
	deferStarts, err := r.canDeferStarts(pkgs)
	if err != nil {
		return err
	}
	if deferStarts {
		r.log("install", strings.Join(names, " "), "daemons start after configuration")
		err = r.installDeferred(pkgs)
	} else {
		r.log("install", strings.Join(names, " "), "")
		err = r.install(pkgs)
	}
	if err != nil {
		return err
	}
	r.installed = true
	for _, a := range acts {
		r.completed[a.ID()] = true
	}
	return nil
}

func (r *run) recheckAbsent(planned []Action) ([]Action, error) {
	inPlan := map[manifest.ID]bool{}
	for _, a := range planned {
		inPlan[a.ID()] = true
	}
	var extra []Action
	for _, res := range r.desired.Resources {
		if res.Kind != manifest.KindFile || !res.File.Absent || inPlan[res.ID()] {
			continue
		}
		fi, err := r.h.Stat(res.File.Path, false)
		if err != nil {
			return nil, err
		}
		if fi.Exists {
			extra = append(extra, Action{Op: OpRemove, Resource: res, Reasons: []string{"created by package install"}})
		}
	}
	return extra, nil
}

func (r *run) notify(acts []Action) error {
	var cmds []manifest.Notify
	seen := map[string]bool{}
	for _, a := range acts {
		for _, n := range a.Resource.Notify {
			key := n.Key()
			if a.Resource.Kind == manifest.KindFile {
				r.triggers[key] = append(r.triggers[key], a.Resource.File.Path)
			}
			if n.Unit != "" {
				r.queue(n)
				continue
			}
			if !seen[key] {
				seen[key] = true
				cmds = append(cmds, n)
			}
		}
	}
	for _, n := range cmds {
		if err := r.check(n); err != nil {
			return err
		}
		r.log("run", strings.Join(n.Command, " "), "")
		if _, err := r.h.Run(r.ctx, host.Cmd{Argv: n.Command, Env: AptEnv}); err != nil {
			return errors.Join(err, r.rollback(n.Key()))
		}
	}
	return nil
}

func (r *run) queue(n manifest.Notify) {
	cur, ok := r.deferred[n.Unit]
	if !ok {
		r.order = append(r.order, n.Unit)
		r.deferred[n.Unit] = n
		return
	}
	if n.Action == manifest.Restart {
		cur.Action = manifest.Restart
	}
	if len(cur.Check) == 0 {
		cur.Check = n.Check
	}
	r.deferred[n.Unit] = cur
}

func (r *run) check(n manifest.Notify) error {
	if len(n.Check) == 0 {
		return nil
	}
	if _, err := r.h.Run(r.ctx, host.Cmd{Argv: n.Check}); err != nil {
		rbErr := r.rollback(n.Key())
		return errors.Join(&CheckFailedError{
			Check:    n.Check,
			Restored: len(r.triggers[n.Key()]),
			Err:      err,
		}, rbErr)
	}
	return nil
}

func (r *run) rollback(key string) error {
	var errs []error
	for _, p := range r.triggers[key] {
		b, ok := r.backups[p]
		if !ok {
			continue
		}
		r.log("rollback", p, "")
		if b.info.Exists {
			errs = append(errs, r.h.WriteFile(p, b.data, b.info.Mode.FS(), b.info.Owner, b.info.Group, nil))
		} else {
			errs = append(errs, r.h.Remove(p))
		}
		r.completed[manifest.ID{Kind: manifest.KindFile, Name: p}] = false
	}
	return errors.Join(errs...)
}

func (r *run) flushDeferred() error {
	for _, unit := range r.order {
		n := r.deferred[unit]
		if r.started[unit] || r.stopped[unit] {
			continue
		}
		if err := r.check(n); err != nil {
			return err
		}
		verb := "try-reload-or-restart"
		if n.Action == manifest.Restart {
			verb = "try-restart"
		}
		r.log("notify", unit, string(n.Action))
		if _, err := r.h.Run(r.ctx, host.Cmd{Argv: []string{"systemctl", verb, unit}}); err != nil {
			return err
		}
		r.notified = append(r.notified, string(n.Action)+" "+unit)
	}
	r.order, r.deferred = nil, map[string]manifest.Notify{}
	return nil
}

func (r *run) backupFile(p string) error {
	if _, ok := r.backups[p]; ok {
		return nil
	}
	fi, err := r.h.Stat(p, false)
	if err != nil {
		return err
	}
	b := backup{info: fi}
	if fi.Exists && !fi.IsDir {
		if b.data, err = r.h.ReadFile(p); err != nil {
			return err
		}
	}
	r.backups[p] = b
	return nil
}

func (r *run) applyOne(a Action) error {
	res := &a.Resource
	r.log(string(a.Op), res.Describe(), strings.Join(a.Reasons, ", "))
	switch {
	case res.Kind == manifest.KindFile:
		f := res.File
		if err := r.backupFile(f.Path); err != nil {
			return err
		}
		if f.Absent {
			return r.h.Remove(f.Path)
		}
		data, err := f.Bytes()
		if err != nil {
			return err
		}
		var validate func(string) error
		if len(f.Validate) > 0 {
			validate = func(staged string) error {
				argv := make([]string, len(f.Validate))
				for i, s := range f.Validate {
					argv[i] = strings.ReplaceAll(s, "%s", staged)
				}
				_, err := r.h.Run(r.ctx, host.Cmd{Argv: argv})
				return err
			}
		}
		return r.h.WriteFile(f.Path, data, f.Mode.FS(), f.Owner, f.Group, validate)

	case res.Kind == manifest.KindDownload:
		return r.download(res.Download)

	case res.Kind == manifest.KindUnit:
		u := res.Unit
		for _, reason := range a.Reasons {
			argv := []string{"systemctl", reason, u.Unit}
			if reason == "enable" || reason == "disable" {
				argv = []string{"systemctl", reason, "--no-reload", u.Unit}
				r.relink = true
			}
			if _, err := r.h.Run(r.ctx, host.Cmd{Argv: argv}); err != nil {
				return err
			}
			if reason == "start" {
				r.started[u.Unit] = true
			}
		}
		return nil

	case res.Kind == manifest.KindExec:
		cmd := host.Cmd{Argv: res.Exec.Command}
		for _, k := range slices.Sorted(maps.Keys(res.Exec.Env)) {
			cmd.Env = append(cmd.Env, k+"="+res.Exec.Env[k])
		}
		_, err := r.h.Run(r.ctx, cmd)
		return err

	case res.Kind.IsExtension():
		ns := res.Kind.Namespace()
		prov := r.reg.Get(ns)
		if prov == nil {
			return &ProviderMissingError{Missing: []string{ns}}
		}
		return prov.Apply(r.ctx, r.h, a)
	}
	return fmt.Errorf("unsupported kind %s", res.Kind)
}

func (r *run) download(d *manifest.Download) error {
	data, err := r.h.Fetch(r.ctx, d.URL)
	if err != nil {
		return err
	}
	if d.SHA256 != "" {
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, d.SHA256) {
			return fmt.Errorf("sha256 mismatch for %s: got %s, want %s", d.URL, got, d.SHA256)
		}
	}
	if d.Member != "" {
		if data, err = tarMember(data, d.Member); err != nil {
			return fmt.Errorf("%s: %w", d.URL, err)
		}
	}
	return r.h.WriteFile(d.Path, data, d.Mode.FS(), "root", "root", nil)
}

func (r *run) prune(acts []Action) error {
	if len(acts) == 0 {
		return nil
	}
	var phases []manifest.Phase
	byPhase := map[manifest.Phase][]Action{}
	for _, a := range acts {
		if _, ok := byPhase[a.Resource.Phase]; !ok {
			phases = append(phases, a.Resource.Phase)
		}
		byPhase[a.Resource.Phase] = append(byPhase[a.Resource.Phase], a)
	}
	for _, phase := range phases {
		group := byPhase[phase]
		var pkgs []string
		for _, a := range group {
			if a.Resource.Kind == manifest.KindPackage {
				pkgs = append(pkgs, a.Resource.Name)
				continue
			}
			r.log("prune", a.Resource.Describe(), "")
			if err := r.pruneOne(a.Resource); err != nil {
				return fmt.Errorf("prune %s: %w", a.ID(), err)
			}
		}
		if len(pkgs) > 0 {
			r.log("prune", strings.Join(pkgs, " "), "")
			if _, err := r.h.Run(r.ctx, aptRemoveCmd(pkgs)); err != nil {
				return err
			}
		}
		if err := r.notify(group); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) pruneOne(res manifest.Resource) error {
	switch {
	case res.Kind == manifest.KindFile:
		if u := res.File.DefinesUnit; u != "" && !r.stopped[u] {
			r.stopped[u] = true
			if err := r.stopUnit(u); err != nil {
				return err
			}
		}
		if r.claimed(res.File.Path) {
			return nil
		}
		if err := r.backupFile(res.File.Path); err != nil {
			return err
		}
		return r.h.Remove(res.File.Path)
	case res.Kind == manifest.KindDownload:
		if r.claimed(res.Download.Path) {
			return nil
		}
		return r.h.Remove(res.Download.Path)
	case res.Kind == manifest.KindUnit:
		r.stopped[res.Unit.Unit] = true
		_, err := r.h.Run(r.ctx, host.Cmd{Argv: []string{"systemctl", "disable", "--now", res.Unit.Unit}})
		return ignoreMissingUnit(err)
	case res.Kind.IsExtension():
		ns := res.Kind.Namespace()
		prov := r.reg.Get(ns)
		if prov == nil {
			return &ProviderMissingError{Missing: []string{ns}}
		}
		return prov.Prune(r.ctx, r.h, res, r.desired, r.claimed)
	}
	return nil
}

func (r *run) claimed(p string) bool {
	for i := range r.desired.Resources {
		d := &r.desired.Resources[i]
		switch {
		case d.File != nil && !d.File.Absent && d.File.Path == p:
			return true
		case d.Download != nil && d.Download.Path == p:
			return true
		case d.Kind.IsExtension():
			if prov := r.reg.Get(d.Kind.Namespace()); prov != nil {
				if slices.Contains(prov.OwnedPaths(d), p) {
					return true
				}
			}
		}
	}
	return false
}

func (r *run) stopUnit(unit string) error {
	_, err := r.h.Run(r.ctx, host.Cmd{Argv: []string{"systemctl", "stop", unit}})
	return ignoreMissingUnit(err)
}

func ignoreMissingUnit(err error) error {
	if err != nil && (strings.Contains(err.Error(), "not loaded") || strings.Contains(err.Error(), "does not exist")) {
		return nil
	}
	return err
}

func (r *run) record(desired *manifest.Manifest, prev *state.Generation, number int, failed bool) error {
	g := &state.Generation{Number: number, Time: r.opts.Now().UTC(), Failed: failed}
	if !failed {
		g.Manifest = desired.Redacted()
	} else {
		applied := manifest.New(desired.Node)
		applied.OS = desired.OS
		var pending []manifest.Resource
		for i := range desired.Resources {
			res := desired.Resources[i]
			if r.completed[res.ID()] {
				_ = applied.Add(res.Redacted())
			} else if old := prev.Applied(res.ID()); old != nil {
				_ = applied.Add(*old)
				pending = append(pending, res.Redacted())
			} else {
				pending = append(pending, res.Redacted())
			}
		}
		for id, res := range prev.Owned() {
			if desired.Get(id) == nil && applied.Get(id) == nil {
				pending = append(pending, res)
			}
		}
		applied.Finalize()
		slices.SortFunc(pending, func(a, b manifest.Resource) int {
			return strings.Compare(a.ID().String(), b.ID().String())
		})
		g.Manifest, g.Pending = applied, pending
	}
	b, err := g.Marshal()
	if err != nil {
		return err
	}
	if err := r.h.WriteFile(r.paths.GenerationPath(number), b, 0o600, "root", "root", nil); err != nil {
		return err
	}
	return r.h.WriteFile(r.paths.CurrentPath, b, 0o600, "root", "root", nil)
}

func tarMember(tgz []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("no %s in archive", name)
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && strings.TrimPrefix(path.Clean(h.Name), "./") == name {
			return io.ReadAll(io.LimitReader(tr, 512<<20))
		}
	}
}
