// Package access resolves the key references in trellis.yml's access:
// (admins, deploy, recipients) into public keys.
package access

import (
	"fmt"
	"io/fs"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/lock"
)

// ResolveKeys expands key references into public keys: github:<user> (from
// trellis.lock), file:<path> (relative to the project), or a literal key
// (ssh-…, ecdsa-…, sk-…, age1…). Duplicates are dropped; order is kept.
func ResolveKeys(refs []string, l *lock.Lock, project fs.FS) ([]string, []error) {
	var keys []string
	var errs []error
	seen := map[string]bool{}
	add := func(k string) {
		k = strings.TrimSpace(k)
		if k != "" && !strings.HasPrefix(k, "#") && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for _, ref := range refs {
		switch {
		case strings.HasPrefix(ref, "github:"):
			ks, ok := l.SSHKeys[ref]
			if !ok {
				errs = append(errs, fmt.Errorf("%s is not in trellis.lock (run `trellis lock`)", ref))
			}
			for _, k := range ks {
				add(k)
			}
		case strings.HasPrefix(ref, "file:"):
			if project == nil {
				errs = append(errs, fmt.Errorf("%s: no project directory", ref))
				continue
			}
			data, err := fs.ReadFile(project, strings.TrimPrefix(ref, "file:"))
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", ref, err))
				continue
			}
			for _, k := range strings.Split(string(data), "\n") {
				add(k)
			}
		case strings.HasPrefix(ref, "ssh-"), strings.HasPrefix(ref, "ecdsa-"), strings.HasPrefix(ref, "sk-"), strings.HasPrefix(ref, "age1"):
			add(ref)
		default:
			errs = append(errs, fmt.Errorf("%q must be github:<user>, file:<path> or a public key", ref))
		}
	}
	return keys, errs
}
