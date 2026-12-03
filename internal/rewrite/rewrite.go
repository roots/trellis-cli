// Package rewrite changes a WordPress database's URLs from one
// environment's domains to another's, while its SQL dump streams past.
//
// It works on values, not on the dump's text: each string literal is
// unescaped, rewritten and escaped again. PHP's serialized data, at any
// depth, gets its string lengths fixed. Only hosts in URLs change (after
// //, also as JSON and percent-encoding write it), and only whole hosts:
// example.com.au and jane@example.com aren't example.com's URLs.
package rewrite

import (
	"bytes"
	"slices"
	"strings"
)

// Rules say which hosts become which.
type Rules struct {
	// Hosts maps hosts to the hosts that replace them.
	Hosts map[string]string `json:"hosts"`
	// Under maps domains whose subdomains move too (a subdomain
	// multisite): shop.example.com → shop.example.test.
	Under map[string]string `json:"under,omitempty"`
	// Scheme is what rewritten http: and https: URLs get.
	Scheme string `json:"scheme"`
	// Network also rewrites the domains of a multisite's sites, which
	// WordPress keeps without a scheme, in its blogs and site tables.
	Network bool `json:"network,omitempty"`
}

// Empty reports whether the rules change nothing.
func (r Rules) Empty() bool { return len(r.Hosts) == 0 && len(r.Under) == 0 }

// host is what h becomes.
func (r Rules) host(h string) (string, bool) {
	if to, ok := r.Hosts[h]; ok {
		return to, true
	}
	for from, to := range r.Under {
		if sub, ok := strings.CutSuffix(h, "."+from); ok && sub != "" {
			return sub + "." + to, true
		}
	}
	return "", false
}

// needles are the fewest strings every host the rules change contains:
// a value without any of them has nothing to rewrite.
func (r Rules) needles() [][]byte {
	var all []string
	for h := range r.Hosts {
		all = append(all, h)
	}
	for h := range r.Under {
		all = append(all, h)
	}
	slices.Sort(all)
	all = slices.Compact(all)
	var out [][]byte
	for _, h := range all {
		if !slices.ContainsFunc(all, func(o string) bool { return o != h && strings.Contains(h, o) }) {
			out = append(out, []byte(h))
		}
	}
	return out
}

// Rewriter rewrites values.
type Rewriter struct {
	rules   Rules
	needles [][]byte
	// URLs is how many URLs were rewritten.
	URLs int
	// Unknown are a multisite's domains that the rules don't change.
	Unknown []string
}

// New is a Rewriter for rules.
func New(rules Rules) *Rewriter { return &Rewriter{rules: rules, needles: rules.needles()} }

// contains reports whether v may have something to rewrite.
func (r *Rewriter) contains(v []byte) bool {
	for _, n := range r.needles {
		if bytes.Contains(v, n) {
			return true
		}
	}
	return false
}

// Value rewrites one value: PHP's serialized data, or any other text.
func (r *Rewriter) Value(v []byte) []byte { return r.value(v, 0) }

func (r *Rewriter) value(v []byte, depth int) []byte {
	if !r.contains(v) {
		return v
	}
	out, kind := r.serialized(v, depth)
	switch kind {
	case serialized:
		return out
	case opaque: // serialized, but not safe to change
		return v
	}
	return r.text(v)
}

// text rewrites the URLs in plain text (HTML, JSON, CSS, a bare URL…).
func (r *Rewriter) text(v []byte) []byte {
	var out []byte
	done := 0 // v[:done] is in out
	for at := 0; ; {
		i, n := r.next(v[at:])
		if i < 0 {
			break
		}
		start, end := hostAt(v, at+i, at+i+n)
		at = max(end, at+i+n)
		to, ok := r.rules.host(string(v[start:end]))
		if !ok {
			continue
		}
		slashes := beforeSlashes(v[:start])
		if slashes < 0 {
			continue
		}
		scheme, schemeEnd := schemeBefore(v[:slashes])
		if scheme >= done && scheme >= 0 {
			out = append(append(out, v[done:scheme]...), r.rules.Scheme...)
			out = append(out, v[schemeEnd:start]...)
		} else {
			out = append(out, v[done:start]...)
		}
		out = append(out, to...)
		done = end
		r.URLs++
	}
	if done == 0 {
		return v
	}
	return append(out, v[done:]...)
}

// next finds the first needle in v.
func (r *Rewriter) next(v []byte) (at, length int) {
	at = -1
	for _, n := range r.needles {
		if i := bytes.Index(v, n); i >= 0 && (at < 0 || i < at) {
			at, length = i, len(n)
		}
	}
	return at, length
}

// hostAt is the whole host around v[start:end]: www.example.com.au around
// example.com.
func hostAt(v []byte, start, end int) (int, int) {
	for start > 0 && hostChar(v[start-1]) {
		start--
	}
	// An encoded slash right before the host isn't part of it: %2F, %252F
	// or /.
	if start > 0 {
		for _, e := range []struct {
			before byte
			code   string
		}{{'%', "2f"}, {'%', "252f"}, {'\\', "u002f"}} {
			if v[start-1] == e.before && hasPrefixFold(v[start:end], e.code) {
				start += len(e.code)
				break
			}
		}
	}
	for end < len(v) && hostChar(v[end]) {
		end++
	}
	for end > start && v[end-1] == '.' { // the end of a sentence
		end--
	}
	return start, end
}

func hostChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_'
}

func hasPrefixFold(v []byte, prefix string) bool {
	return len(v) >= len(prefix) && strings.EqualFold(string(v[:len(prefix)]), prefix)
}

func cutSuffixFold(v []byte, suffixes ...string) ([]byte, bool) {
	for _, s := range suffixes {
		if len(v) >= len(s) && strings.EqualFold(string(v[len(v)-len(s):]), s) {
			return v[:len(v)-len(s)], true
		}
	}
	return v, false
}

// beforeSlashes is where the // that b ends with starts, or -1: as it is,
// as JSON writes it (\/\/, /, however deep), or percent-encoded.
func beforeSlashes(b []byte) int {
	for range 2 {
		var ok bool
		if b, ok = cutSuffixFold(b, "/", "%2f", "%252f", "u002f"); !ok {
			return -1
		}
		b = bytes.TrimRight(b, `\`)
	}
	return len(b)
}

// schemeBefore is where the http or https that b ends with (and a colon)
// is, or -1.
func schemeBefore(b []byte) (start, end int) {
	if c, ok := cutSuffixFold(b, "u003a"); ok {
		b = bytes.TrimRight(c, `\`)
	} else if b, ok = cutSuffixFold(b, ":", "%3a", "%253a"); !ok {
		return -1, -1
	}
	rest, ok := cutSuffixFold(b, "https", "http")
	if !ok {
		return -1, -1
	}
	return len(rest), len(b)
}
