package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"unicode/utf8"

	"github.com/roots/trellis-cli/pkg/converge/host"
	"github.com/roots/trellis-cli/pkg/converge/manifest"
	"github.com/roots/trellis-cli/pkg/converge/state"
)

// Bounds on the current content attached to a plan: per file and in total.
const (
	maxCurrentSize  = 256 << 10
	maxCurrentTotal = 8 << 20
)

// AddCurrentContent sets Current on actions that change a file's content to
// what the file holds now, so a client can show a diff. It only sends what
// anyone with a shell on the server can already read. The file must:
//   - not be sensitive, now or in the last applied generation (a template
//     that stops using a secret still has the old one on disk);
//   - be world-readable in the manifest, and a world-readable regular file
//     on the host as obs saw it (symlinks aren't hashed when observed);
//   - still have the content obs hashed, so a path swapped for a symlink
//     since then is skipped;
//   - be small, valid UTF-8 text without NUL bytes.
//
// It's for display; Hash doesn't cover it.
func AddCurrentContent(h host.Host, p *Plan, obs *state.Observed) {
	total := 0
	for i := range p.Actions {
		a := &p.Actions[i]
		f := a.Resource.File
		if a.Op != OpUpdate || a.Resource.Kind != manifest.KindFile || f == nil || f.Absent ||
			f.Sensitive || f.Mode&0o004 == 0 || !slices.Contains(a.Reasons, "content") {
			continue
		}
		if prev := obs.Previous.Applied(a.ID()); prev != nil && prev.File != nil && prev.File.Sensitive {
			continue
		}
		live, ok := obs.Files[f.Path]
		if !ok || !live.Exists || live.IsDir || live.SHA256 == "" || live.Mode&0o004 == 0 {
			continue
		}
		b, err := h.ReadFile(f.Path)
		if err != nil || len(b) > maxCurrentSize || total+len(b) > maxCurrentTotal ||
			!utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			continue
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != live.SHA256 {
			continue
		}
		total += len(b)
		s := string(b)
		a.Current = &s
	}
}
