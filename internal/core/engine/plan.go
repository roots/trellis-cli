package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// Op is a planned convergence action.
type Op string

const (
	OpCreate Op = "create"
	OpUpdate Op = "update"
	OpRemove Op = "remove"
	OpRun    Op = "run"
	OpPrune  Op = "prune"
)

// Action is one planned change to a single resource.
type Action struct {
	Op       Op                `json:"op"`
	Resource manifest.Resource `json:"resource"`
	Reasons  []string          `json:"reasons,omitempty"`
	// Diff is an optional unified diff for non-sensitive UTF-8 text file
	// updates. Excluded from Plan.Hash().
	Diff string `json:"diff,omitempty"`
}

func (a Action) ID() manifest.ID { return a.Resource.ID() }

// Plan is the ordered set of changes that converges a host to a manifest.
type Plan struct {
	Node         string   `json:"node"`
	ManifestHash string   `json:"manifest_hash"`
	Generation   int      `json:"generation"`
	Actions      []Action `json:"actions"`
	Unchanged    int      `json:"unchanged"`
	Warnings     []string `json:"warnings,omitempty"`
	Upgradable   []string `json:"upgradable,omitempty"`
}

// Empty reports whether applying p changes nothing.
func (p *Plan) Empty() bool { return len(p.Actions) == 0 }

// Redacted returns a copy of p with every resource redacted and any diff on
// sensitive files stripped. Its Hash is unchanged.
func (p *Plan) Redacted() *Plan {
	c := *p
	c.Actions = make([]Action, len(p.Actions))
	for i, a := range p.Actions {
		a.Resource = a.Resource.Redacted()
		if a.Resource.IsSensitive() {
			a.Diff = ""
		}
		c.Actions[i] = a
	}
	return &c
}

// Hash computes the 16-hex-char core/v1 plan approval hash (Section 7.3).
func (p *Plan) Hash() string {
	h := sha256.New()
	h.Write([]byte(p.ManifestHash))
	for _, a := range p.Actions {
		fmt.Fprintf(h, "\n%s %s %s", a.Op, a.ID(), a.Resource.Digest())
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Compute diffs desired against obs. It is a pure function.
func Compute(desired *manifest.Manifest, obs *state.Observed, reg *Registry) *Plan {
	p := &Plan{
		Node:         desired.Node,
		ManifestHash: desired.Hash(),
		Generation:   1,
		Actions:      []Action{},
		Warnings:     slices.Clone(desired.Warnings),
		Upgradable:   obs.Upgradable,
	}
	if obs.RebootRequired {
		p.Warnings = append(p.Warnings, "the host requires a reboot to finish installing updates")
	}
	if n := len(obs.Upgradable); n > 0 {
		names := obs.Upgradable
		if n > 8 {
			names = append(slices.Clip(names[:8]), fmt.Sprintf("and %d more", n-8))
		}
		p.Warnings = append(p.Warnings, fmt.Sprintf("updates are waiting for %d packages (%s)", n, strings.Join(names, ", ")))
	}
	prev := obs.Previous
	if prev != nil {
		p.Generation = prev.Number + 1
	}

	for i := range desired.Resources {
		r := desired.Resources[i]
		op, reasons, diffText := diffResource(&r, obs, prev, reg)
		if op == "" {
			p.Unchanged++
			continue
		}
		p.Actions = append(p.Actions, Action{Op: op, Resource: r, Reasons: reasons, Diff: diffText})
	}

	var prunes []Action
	for id, r := range prev.Owned() {
		if desired.Get(id) != nil {
			continue
		}
		if r.Kind == manifest.KindExec {
			continue
		}
		if r.Kind.IsExtension() {
			ns := r.Kind.Namespace()
			prov := reg.Get(ns)
			if prov == nil {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%s is no longer managed, but provider %q is not loaded; kept", id, ns))
				continue
			}
			var po any
			if m := obs.Providers[ns]; m != nil {
				po = m[id]
			}
			dec := prov.PrunePolicy(&r, desired, po)
			switch dec.Action {
			case PruneKeep:
				continue
			case PruneWarn:
				if dec.Message != "" {
					p.Warnings = append(p.Warnings, dec.Message)
				}
				continue
			case PruneDelete:
				prunes = append(prunes, Action{Op: OpPrune, Resource: r, Reasons: []string{"no longer in manifest"}})
				continue
			}
		}
		if present(&r, obs) {
			prunes = append(prunes, Action{Op: OpPrune, Resource: r, Reasons: []string{"no longer in manifest"}})
		}
	}
	slices.SortFunc(prunes, func(a, b Action) int {
		if ai, bi := a.Resource.Phase.Index(), b.Resource.Phase.Index(); ai != bi {
			return bi - ai // reverse phase order
		}
		return strings.Compare(a.ID().String(), b.ID().String())
	})
	p.Actions = append(p.Actions, prunes...)
	return p
}

func diffResource(r *manifest.Resource, obs *state.Observed, prev *state.Generation, reg *Registry) (Op, []string, string) {
	switch {
	case r.Kind == manifest.KindPackage:
		have, ok := obs.Packages[r.Package.Name]
		if !ok {
			return OpCreate, []string{"not installed"}, ""
		}
		if want := r.Package.Version; want != "" && want != have {
			return OpUpdate, []string{fmt.Sprintf("version %s -> %s", have, want)}, ""
		}

	case r.Kind == manifest.KindFile:
		f := r.File
		fi := obs.Files[f.Path]
		if f.Absent {
			if fi.Exists {
				return OpRemove, []string{"exists"}, ""
			}
			return "", nil, ""
		}
		if !fi.Exists {
			return OpCreate, []string{"missing"}, ""
		}
		var reasons []string
		var diffText string
		wantHash, err := f.SHA256()
		if err != nil || fi.SHA256 != wantHash {
			reasons = append(reasons, "content")
			if !f.Sensitive && f.ContentBase64 == "" && len(fi.Content) > 0 {
				diffText = UnifiedDiff(f.Path, fi.Content, []byte(f.Content))
			}
		}
		if fi.Mode != f.Mode {
			reasons = append(reasons, fmt.Sprintf("mode %s -> %s", fi.Mode, f.Mode))
		}
		if fi.Owner != f.Owner || fi.Group != f.Group {
			reasons = append(reasons, fmt.Sprintf("owner %s:%s -> %s:%s", fi.Owner, fi.Group, f.Owner, f.Group))
		}
		if len(reasons) > 0 {
			return OpUpdate, reasons, diffText
		}

	case r.Kind == manifest.KindDownload:
		d := r.Download
		fi := obs.Files[d.Path]
		if !fi.Exists {
			return OpCreate, []string{"missing"}, ""
		}
		var reasons []string
		old := prev.Applied(r.ID())
		switch {
		case d.Member != "":
			if old == nil || old.Download == nil {
				reasons = append(reasons, "not installed by engine")
			} else if old.Download.SHA256 != d.SHA256 {
				reasons = append(reasons, "sha256 changed")
			}
		case d.SHA256 != "" && fi.SHA256 != d.SHA256:
			reasons = append(reasons, "sha256 mismatch")
		}
		if fi.Mode != d.Mode {
			reasons = append(reasons, fmt.Sprintf("mode %s -> %s", fi.Mode, d.Mode))
		}
		if old != nil && old.Download != nil && old.Download.URL != d.URL {
			reasons = append(reasons, "url changed")
		}
		if len(reasons) > 0 {
			return OpUpdate, reasons, ""
		}

	case r.Kind == manifest.KindUnit:
		u := obs.Units[r.Unit.Unit]
		var reasons []string
		if r.Unit.Enabled != nil && *r.Unit.Enabled != u.Enabled() {
			if *r.Unit.Enabled {
				reasons = append(reasons, "enable")
			} else {
				reasons = append(reasons, "disable")
			}
		}
		if r.Unit.Active != u.Active() {
			if r.Unit.Active {
				reasons = append(reasons, "start")
			} else {
				reasons = append(reasons, "stop")
			}
		}
		if len(reasons) > 0 {
			return OpUpdate, reasons, ""
		}

	case r.Kind == manifest.KindExec:
		old := prev.Applied(r.ID())
		if old == nil || old.Exec == nil {
			return OpRun, []string{"never ran"}, ""
		}
		if old.Exec.Inputs != r.Exec.Inputs || !slices.Equal(old.Exec.Command, r.Exec.Command) {
			return OpRun, []string{"inputs changed"}, ""
		}
		if !maps.Equal(old.Redacted().Exec.Env, r.Redacted().Exec.Env) {
			return OpRun, []string{"env changed"}, ""
		}

	case r.Kind.IsExtension():
		ns := r.Kind.Namespace()
		if prov := reg.Get(ns); prov != nil {
			var po any
			if m := obs.Providers[ns]; m != nil {
				po = m[r.ID()]
			}
			op, reasons := prov.Diff(r, po, prev)
			return op, reasons, ""
		}
	}
	return "", nil, ""
}

func present(r *manifest.Resource, obs *state.Observed) bool {
	switch r.Kind {
	case manifest.KindPackage:
		_, ok := obs.Packages[r.Package.Name]
		return ok
	case manifest.KindFile:
		return !r.File.Absent && obs.Files[r.File.Path].Exists
	case manifest.KindDownload:
		return obs.Files[r.Download.Path].Exists
	case manifest.KindUnit:
		u := obs.Units[r.Unit.Unit]
		return u.Active() || u.Enabled()
	}
	return false
}
