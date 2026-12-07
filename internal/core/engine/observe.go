package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// LoadGeneration reads the last applied generation (nil if none).
func LoadGeneration(h host.Host, paths state.Paths) (*state.Generation, error) {
	b, err := h.ReadFile(paths.CurrentPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return state.UnmarshalGeneration(b)
}

// Observe collects live host state for every resource in desired and in the
// previous generation (for pruning). Issues a constant number of system calls
// plus one batched Observe per registered provider namespace.
func Observe(ctx context.Context, h host.Host, desired *manifest.Manifest, paths state.Paths, reg *Registry) (*state.Observed, error) {
	prev, err := LoadGeneration(h, paths)
	if err != nil {
		return nil, fmt.Errorf("read previous generation: %w", err)
	}
	obs := state.NewObserved()
	obs.Previous = prev
	if fi, err := h.Stat(state.RebootRequiredPath, false); err == nil && fi.Exists {
		obs.RebootRequired = true
	}

	resources := slices.Clone(desired.Resources)
	for _, r := range prev.Owned() {
		if desired.Get(r.ID()) == nil {
			resources = append(resources, r)
		}
	}

	filePaths := map[string]bool{} // path -> hash wanted
	wantTextFile := map[string]*manifest.File{}
	pkgs := map[string]bool{}
	units := map[string]bool{}
	byProvider := map[string][]manifest.Resource{}

	for i := range resources {
		r := &resources[i]
		switch {
		case r.Kind == manifest.KindFile:
			filePaths[r.File.Path] = filePaths[r.File.Path] || !r.File.Absent
			if !r.File.Absent && !r.File.Sensitive && r.File.ContentBase64 == "" && desired.Get(r.ID()) != nil {
				wantTextFile[r.File.Path] = r.File
			}
		case r.Kind == manifest.KindDownload:
			filePaths[r.Download.Path] = filePaths[r.Download.Path] || (r.Download.SHA256 != "" && r.Download.Member == "")
		case r.Kind == manifest.KindPackage:
			pkgs[r.Package.Name] = true
		case r.Kind == manifest.KindUnit:
			units[r.Unit.Unit] = true
		case r.Kind.IsExtension():
			ns := r.Kind.Namespace()
			byProvider[ns] = append(byProvider[ns], *r)
		}
	}

	for _, p := range slices.Sorted(maps.Keys(filePaths)) {
		fi, err := h.Stat(p, filePaths[p])
		if err != nil {
			return nil, fmt.Errorf("stat %s: %w", p, err)
		}
		// Read existing bytes only for non-sensitive text files that changed,
		// so Plan can include a unified diff without extra reads on no-ops.
		if f, ok := wantTextFile[p]; ok && fi.Exists && !fi.IsDir {
			if wantHash, err := f.SHA256(); err == nil && fi.SHA256 != wantHash {
				if data, err := h.ReadFile(p); err == nil && len(data) <= maxDiffBytes {
					fi.Content = data
				}
			}
		}
		obs.Files[p] = fi
	}

	if len(pkgs) > 0 {
		out, _ := h.Run(ctx, dpkgQueryCmd(slices.Sorted(maps.Keys(pkgs))))
		obs.Packages = parseDpkg(out)
		obs.Upgradable = upgradable(ctx, h, paths)
	}

	if len(units) > 0 {
		out, err := h.Run(ctx, systemctlShowCmd(slices.Sorted(maps.Keys(units))))
		if err != nil {
			return nil, err
		}
		obs.Units = parseSystemctlShow(out)
	}

	for _, ns := range slices.Sorted(maps.Keys(byProvider)) {
		p := reg.Get(ns)
		if p == nil {
			return nil, &ProviderMissingError{Missing: []string{ns}}
		}
		po, err := p.Observe(ctx, h, byProvider[ns])
		if err != nil {
			return nil, fmt.Errorf("provider %s observe: %w", ns, err)
		}
		if po != nil {
			obs.Providers[ns] = po
		}
	}

	return obs, nil
}
