// Package access resolves the key references in trellis.yml's access:
// (admins, deploy, recipients) into public keys.
package access

import (
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/lock"
)

// SSH are the SSH keys among keys. A person's key file can have an age key
// too, which decrypts secrets and can't log in.
func SSH(keys []string) []string {
	var out []string
	for _, k := range keys {
		if !IsAge(k) {
			out = append(out, k)
		}
	}
	return out
}

// IsAge reports whether key is an age public key.
func IsAge(key string) bool { return strings.HasPrefix(key, "age1") }

// Blob is a key without its comment, to compare keys by. A line with
// options (from="…") is compared whole.
func Blob(key string) string {
	key = strings.TrimSpace(key)
	if f := strings.Fields(key); isSSH(key) && len(f) >= 2 {
		return f[0] + " " + f[1]
	}
	return key
}

// Comment is an SSH key's comment: whose it is.
func Comment(key string) string {
	if f := strings.Fields(key); isSSH(key) && len(f) > 2 {
		return strings.Join(f[2:], " ")
	}
	return ""
}

// isSSH reports whether a line starts as an SSH public key does.
func isSSH(key string) bool {
	for _, prefix := range []string{"ssh-", "ecdsa-", "sk-"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// Dir holds people's key files in the project: keys/<name>.pub, the SSH
// keys they log in with and any age key they decrypt secrets with.
const Dir = "keys"

// FileRef is the reference to name's key file.
func FileRef(name string) string { return "file:" + FilePath(name) }

// FilePath is name's key file in the project.
func FilePath(name string) string { return Dir + "/" + name + ".pub" }

// Name is whom a reference is to: a key file's name, a GitHub user, or a
// key's comment.
func Name(ref string) string {
	if p, ok := strings.CutPrefix(ref, "file:"); ok {
		return strings.TrimSuffix(path.Base(p), ".pub")
	}
	if u, ok := strings.CutPrefix(ref, "github:"); ok {
		return u
	}
	if c := Comment(ref); c != "" {
		return c
	}
	if len(ref) > 24 {
		return ref[:24] + "…"
	}
	return ref
}

// AddKeys adds keys to a key file. Keys from a source (github:<user>) are
// marked with it, and replace the ones the file has from it. It returns
// the file and which keys were added to it and removed from it.
func AddKeys(file []byte, source string, keys []string) (out []byte, added, removed []string) {
	have := map[string]bool{}
	var lines []string
	fresh := map[string]bool{}
	for _, k := range keys {
		fresh[Blob(k)] = true
	}
	for _, line := range strings.Split(strings.TrimRight(string(file), "\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if source != "" && Comment(line) == source && !fresh[Blob(line)] {
			removed = append(removed, line)
			continue
		}
		if line == "" && len(lines) == 0 {
			continue
		}
		have[Blob(line)] = true
		lines = append(lines, line)
	}
	for _, k := range keys {
		if have[Blob(k)] {
			continue
		}
		have[Blob(k)] = true
		if source != "" && !IsAge(k) {
			k = Blob(k) + " " + source
		}
		lines = append(lines, k)
		added = append(added, k)
	}
	return []byte(strings.Join(lines, "\n") + "\n"), added, removed
}

// RemoveKey removes key from a key file, and returns the line that had it.
func RemoveKey(file []byte, key string) (out []byte, removed string) {
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(string(file), "\n"), "\n") {
		if Blob(line) == Blob(key) {
			removed = line
			continue
		}
		lines = append(lines, line)
	}
	return []byte(strings.Join(lines, "\n") + "\n"), removed
}

// Has reports whether a key file has a key from source (github:<user>).
func Has(file []byte, source string) bool {
	for _, line := range strings.Split(string(file), "\n") {
		if Comment(strings.TrimSpace(line)) == source {
			return true
		}
	}
	return false
}

// ResolveKeys expands key references into public keys: github:<user> (from
// trellis.lock), file:<path> (relative to the project), or a literal key
// (ssh-…, ecdsa-…, sk-…, age1…). Duplicates are dropped; order is kept.
func ResolveKeys(refs []string, l *lock.Lock, project fs.FS) ([]string, []error) {
	var keys []string
	var errs []error
	seen := map[string]bool{}
	add := func(k string) {
		k = strings.TrimSpace(k)
		if k != "" && !strings.HasPrefix(k, "#") && !seen[Blob(k)] {
			seen[Blob(k)] = true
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
		case isSSH(ref), IsAge(ref):
			add(ref)
		default:
			errs = append(errs, fmt.Errorf("%q must be github:<user>, file:<path> or a public key", ref))
		}
	}
	return keys, errs
}
