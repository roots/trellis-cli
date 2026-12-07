package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// RedactedPrefix marks a secret value replaced by its salted SHA-256 digest.
const RedactedPrefix = "redacted:sha256:"

// IsRedacted reports whether v is already redacted.
func IsRedacted(v string) bool { return strings.HasPrefix(v, RedactedPrefix) }

// RedactValue hashes v salted with resource id (core/v1 Section 7.1).
// It is idempotent and leaves empty strings unchanged.
func RedactValue(id ID, v string) string {
	if v == "" || IsRedacted(v) {
		return v
	}
	h := sha256.New()
	h.Write([]byte(id.String()))
	h.Write([]byte{0})
	h.Write([]byte(v))
	return RedactedPrefix + hex.EncodeToString(h.Sum(nil))
}

// Redacted returns a deep copy of r with all sensitive fields replaced by
// salted SHA-256 hashes (core/v1 Section 7.2).
func (r Resource) Redacted() Resource {
	id := r.ID()
	switch {
	case r.Kind == KindFile && r.File != nil && r.File.Sensitive:
		f := *r.File
		if f.Content != "" {
			f.Content = RedactValue(id, f.Content)
		}
		if f.ContentBase64 != "" {
			f.ContentBase64 = RedactValue(id, f.ContentBase64)
		}
		r.File = &f
	case r.Kind == KindExec && r.Exec != nil && len(r.Exec.Env) > 0:
		x := *r.Exec
		x.Env = make(map[string]string, len(r.Exec.Env))
		for k, v := range r.Exec.Env {
			if IsRedacted(v) {
				x.Env[k] = v
			} else {
				x.Env[k] = RedactValue(id, k+"="+v)
			}
		}
		r.Exec = &x
	}
	if len(r.Sensitive) > 0 && len(r.Ext) > 0 {
		r.Ext = redactPointers(id, r.Ext, r.Sensitive)
	}
	return r
}

// redactPointers applies RFC 6901 JSON Pointer redaction to raw JSON spec.
func redactPointers(id ID, raw json.RawMessage, pointers []string) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return raw
	}
	for _, ptr := range pointers {
		tokens := parsePointer(ptr)
		if len(tokens) == 0 {
			continue
		}
		redactAt(id, ptr, root, tokens)
	}
	b, err := CanonicalJSON(root)
	if err != nil {
		return raw
	}
	return b
}

func parsePointer(ptr string) []string {
	if !strings.HasPrefix(ptr, "/") {
		return nil
	}
	parts := strings.Split(ptr[1:], "/")
	for i, p := range parts {
		// RFC 6901: ~1 -> /, then ~0 -> ~
		p = strings.ReplaceAll(p, "~1", "/")
		p = strings.ReplaceAll(p, "~0", "~")
		parts[i] = p
	}
	return parts
}

func redactAt(id ID, ptr string, cur any, tokens []string) {
	if len(tokens) == 0 || cur == nil {
		return
	}
	tok := tokens[0]
	last := len(tokens) == 1
	switch node := cur.(type) {
	case map[string]any:
		v, ok := node[tok]
		if !ok || v == nil {
			return
		}
		if last {
			if s, ok := redactScalar(id, ptr, v); ok {
				node[tok] = s
			}
			return
		}
		redactAt(id, ptr, v, tokens[1:])
	case []any:
		idx, err := strconv.Atoi(tok)
		if err != nil || idx < 0 || idx >= len(node) || node[idx] == nil {
			return
		}
		if last {
			if s, ok := redactScalar(id, ptr, node[idx]); ok {
				node[idx] = s
			}
			return
		}
		redactAt(id, ptr, node[idx], tokens[1:])
	}
}

func redactScalar(id ID, ptr string, v any) (string, bool) {
	switch x := v.(type) {
	case string:
		if x == "" || IsRedacted(x) {
			return x, false
		}
		return RedactValue(id, ptr+"="+x), true
	case bool, json.Number:
		b, err := CanonicalJSON(x)
		if err != nil {
			return "", false
		}
		return RedactValue(id, ptr+"="+string(b)), true
	default:
		return "", false
	}
}

// Digest returns the core/v1 resource content hash:
// hex(sha256(JCS(r.Redacted()))).
func (r *Resource) Digest() string {
	red := r.Redacted()
	b, err := CanonicalJSON(red)
	if err != nil {
		panic("manifest.Resource.Digest: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Redacted returns a copy of m with every resource redacted.
func (m *Manifest) Redacted() *Manifest {
	out := New(m.Node)
	out.Spec = m.Spec
	out.OS = m.OS
	if m.Requires != nil {
		out.Requires = &Requires{Providers: slices.Clone(m.Requires.Providers)}
	}
	out.Warnings = slices.Clone(m.Warnings)
	out.Resources = make([]Resource, len(m.Resources))
	for i := range m.Resources {
		out.Resources[i] = m.Resources[i].Redacted()
	}
	out.reindex()
	return out
}

// Hash returns the core/v1 manifest hash over finalized resources:
// hex(sha256(concat(r.Digest() for r in resources))).
func (m *Manifest) Hash() string {
	h := sha256.New()
	for i := range m.Resources {
		h.Write([]byte(m.Resources[i].Digest()))
	}
	return hex.EncodeToString(h.Sum(nil))
}
