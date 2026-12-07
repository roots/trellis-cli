package manifest

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// Describe is a one-line human summary of a resource's desired state.
func (r *Resource) Describe() string {
	switch r.Kind {
	case KindPackage:
		if r.Package.Version != "" {
			return r.Package.Name + "=" + r.Package.Version
		}
		return r.Package.Name
	case KindFile:
		if r.File.Absent {
			return r.File.Path + " (absent)"
		}
		return fmt.Sprintf("%s %s %s:%s", r.File.Path, r.File.Mode, r.File.Owner, r.File.Group)
	case KindDownload:
		d := r.Download.Path + " ← " + r.Download.URL
		if r.Download.URL == "" {
			d = r.Download.Path + " ← per architecture: " + strings.Join(slices.Sorted(maps.Keys(r.Download.Arch)), ", ")
		}
		if r.Download.Member != "" {
			d += " (" + r.Download.Member + ")"
		}
		if r.Download.SHA256 != "" || (r.Download.URL == "" && archPinned(r.Download.Arch)) {
			d += " (sha256 pinned)"
		} else {
			d += " (unpinned)"
		}
		return d
	case KindUnit:
		s := r.Unit.Unit
		if r.Unit.Enabled != nil && *r.Unit.Enabled {
			s += " enabled"
		}
		if r.Unit.Active {
			s += " active"
		}
		return s
	case KindExec:
		return r.Name + ": " + strings.Join(r.Exec.Command, " ")
	default:
		return r.Name
	}
}

// Render writes a readable, deterministic listing of m. File contents are
// included unless sensitive or binary.
func (m *Manifest) Render(w io.Writer, withContent bool) {
	header := m.Node
	if m.OS != "" {
		header += " (" + m.OS + ")"
	}
	fmt.Fprintf(w, "# node %s [%s]\n# hash %s\n", header, m.Spec, m.Hash())
	if m.Requires != nil && len(m.Requires.Providers) > 0 {
		fmt.Fprintf(w, "# providers %s\n", strings.Join(m.Requires.Providers, ", "))
	}
	for _, warn := range m.Warnings {
		fmt.Fprintf(w, "# warning: %s\n", warn)
	}
	var phase Phase
	for i := range m.Resources {
		r := &m.Resources[i]
		if r.Phase != phase {
			phase = r.Phase
			fmt.Fprintf(w, "\n== %s\n", phase)
		}
		fmt.Fprintf(w, "%-16s %s\n", r.Kind, r.Describe())
		for _, n := range r.Notify {
			if n.Unit != "" {
				fmt.Fprintf(w, "                 ↳ %s %s", n.Action, n.Unit)
			} else {
				fmt.Fprintf(w, "                 ↳ run %s", strings.Join(n.Command, " "))
			}
			if len(n.Check) > 0 {
				fmt.Fprintf(w, " (check: %s)", strings.Join(n.Check, " "))
			}
			_, _ = fmt.Fprintln(w)
		}
		if withContent && r.Kind == KindFile && !r.File.Absent {
			if r.File.Sensitive {
				b, _ := r.File.Bytes()
				fmt.Fprintf(w, "    │ <sensitive: %d bytes>\n", len(b))
				continue
			}
			if r.File.ContentBase64 != "" {
				b, _ := r.File.Bytes()
				fmt.Fprintf(w, "    │ <binary: %d bytes>\n", len(b))
				continue
			}
			if strings.HasPrefix(r.File.Content, "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
				fmt.Fprintf(w, "    │ <pgp key: %d bytes>\n", len(r.File.Content))
				continue
			}
			for _, line := range strings.Split(strings.TrimRight(r.File.Content, "\n"), "\n") {
				fmt.Fprintf(w, "    │ %s\n", line)
			}
		}
	}
}

func archPinned(arch map[string]Source) bool {
	for _, src := range arch {
		if src.SHA256 == "" {
			return false
		}
	}
	return len(arch) > 0
}
