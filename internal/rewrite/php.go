package rewrite

import (
	"bytes"
	"strconv"
)

// kind is what a value turned out to be.
type kind int

const (
	plain      kind = iota // not PHP's serialized data
	serialized             // rewritten
	opaque                 // serialized data that can't be rewritten safely
)

// maxDepth bounds nesting: deeper data is left as it is.
const maxDepth = 500

// serialized rewrites v if it's one whole PHP serialized value.
func (r *Rewriter) serialized(v []byte, depth int) ([]byte, kind) {
	if len(v) < 4 || v[1] != ':' || bytes.IndexByte([]byte("sSaOC"), v[0]) < 0 {
		return nil, plain // scalars have no URLs
	}
	p := phpParser{r: r, depth: depth, urls: r.URLs}
	out, rest, ok := p.value(v)
	if !ok || len(rest) > 0 {
		r.URLs = p.urls
		if p.tooDeep {
			return nil, opaque
		}
		return nil, plain
	}
	return out, serialized
}

type phpParser struct {
	r       *Rewriter
	depth   int
	urls    int // rewritten before this value
	tooDeep bool
}

// value rewrites the serialized value v starts with, and returns what's
// after it.
func (p *phpParser) value(v []byte) (out, rest []byte, ok bool) {
	if len(v) < 2 {
		return nil, nil, false
	}
	if p.depth >= maxDepth {
		p.tooDeep = true
		return nil, nil, false
	}
	p.depth++
	defer func() { p.depth-- }()
	if v[0] == 'N' {
		return v[:2], v[2:], v[1] == ';'
	}
	if v[1] != ':' {
		return nil, nil, false
	}
	switch v[0] {
	case 'b', 'i', 'd', 'r', 'R':
		i := bytes.IndexByte(v, ';')
		if i < 3 {
			return nil, nil, false
		}
		return v[:i+1], v[i+1:], true
	case 's': // s:3:"abc";
		s, rest, ok := quoted(v[2:])
		if !ok || len(rest) == 0 || rest[0] != ';' {
			return nil, nil, false
		}
		n := p.r.value(s, p.depth)
		out = strconv.AppendInt([]byte("s:"), int64(len(n)), 10)
		out = append(append(append(out, `:"`...), n...), `";`...)
		return out, rest[1:], true
	case 'S': // S:3:"a\62c"; counts bytes after unescaping: left alone
		n, body, ok := length(v[2:])
		if !ok || len(body) == 0 || body[0] != '"' {
			return nil, nil, false
		}
		i := 1
		for range n {
			switch {
			case i < len(body) && body[i] == '\\':
				i += 3
			default:
				i++
			}
		}
		if i+1 >= len(body) || body[i] != '"' || body[i+1] != ';' {
			return nil, nil, false
		}
		end := len(v) - len(body) + i + 2
		return v[:end], v[end:], true
	case 'E': // E:11:"Suit:Hearts"; an enum's case
		_, rest, ok := quoted(v[2:])
		if !ok || len(rest) == 0 || rest[0] != ';' {
			return nil, nil, false
		}
		end := len(v) - len(rest) + 1
		return v[:end], v[end:], true
	case 'C': // C:3:"Foo":5:{…}: the class's own format, left alone
		_, rest, ok := quoted(v[2:])
		if !ok || len(rest) == 0 || rest[0] != ':' {
			return nil, nil, false
		}
		n, body, ok := length(rest[1:])
		if !ok || len(body) < n+2 || body[0] != '{' || body[n+1] != '}' {
			return nil, nil, false
		}
		end := len(v) - len(body) + n + 2
		return v[:end], v[end:], true
	case 'a': // a:2:{key;value;key;value}
		n, body, ok := length(v[2:])
		if !ok {
			return nil, nil, false
		}
		return p.members(v[:len(v)-len(body)], body, n)
	case 'O': // O:3:"Foo":2:{…}
		_, rest, ok := quoted(v[2:])
		if !ok || len(rest) == 0 || rest[0] != ':' {
			return nil, nil, false
		}
		n, body, ok := length(rest[1:])
		if !ok {
			return nil, nil, false
		}
		return p.members(v[:len(v)-len(body)], body, n)
	}
	return nil, nil, false
}

// members rewrites {n keys and values}.
func (p *phpParser) members(head, body []byte, n int) (out, rest []byte, ok bool) {
	if len(body) == 0 || body[0] != '{' || n > len(body) {
		return nil, nil, false
	}
	out = append(append(out, head...), '{')
	body = body[1:]
	for range 2 * n {
		var one []byte
		if one, body, ok = p.value(body); !ok {
			return nil, nil, false
		}
		out = append(out, one...)
	}
	if len(body) == 0 || body[0] != '}' {
		return nil, nil, false
	}
	return append(out, '}'), body[1:], true
}

// quoted reads 3:"abc".
func quoted(v []byte) (s, rest []byte, ok bool) {
	n, body, ok := length(v)
	if !ok || len(body) < n+2 || body[0] != '"' || body[n+1] != '"' {
		return nil, nil, false
	}
	return body[1 : n+1], body[n+2:], true
}

// length reads a number and its colon.
func length(v []byte) (n int, rest []byte, ok bool) {
	i := bytes.IndexByte(v[:min(len(v), 12)], ':')
	if i <= 0 {
		return 0, nil, false
	}
	for _, c := range v[:i] {
		if c < '0' || c > '9' {
			return 0, nil, false
		}
	}
	n, err := strconv.Atoi(string(v[:i]))
	return n, v[i+1:], err == nil
}
