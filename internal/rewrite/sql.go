package rewrite

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"regexp"
	"slices"
)

// Copy copies an SQL dump from r to w, rewriting its string literals.
func (rw *Rewriter) Copy(w io.Writer, r io.Reader) error {
	s := &scanner{rw: rw, r: bufio.NewReaderSize(r, 1<<20), w: bufio.NewWriterSize(w, 1<<20)}
	if err := s.run(); err != nil {
		return err
	}
	return s.w.Flush()
}

// scanner finds the string literals in SQL text.
type scanner struct {
	rw *Rewriter
	r  *bufio.Reader
	w  *bufio.Writer
	// head is the start of the current statement, which names its table.
	head []byte
	// network reports that the statement fills a multisite's table of
	// domains; known once its first literal is reached.
	network, headRead    bool
	lit, unescaped, escd []byte
}

const maxHead = 256

func (s *scanner) code(c byte) {
	switch {
	case c == ';':
		s.head, s.headRead, s.network = s.head[:0], false, false
	case len(s.head) < maxHead && (len(s.head) > 0 || c > ' '):
		s.head = append(s.head, c)
	}
	_ = s.w.WriteByte(c)
}

func (s *scanner) run() error {
	for {
		c, err := s.r.ReadByte()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch c {
		case '\'', '"':
			err = s.literal(c)
		case '`':
			err = s.identifier()
		case '#':
			err = s.comment(c, "\n")
		case '-':
			// -- starts a comment only before a space or the line's end.
			if p, _ := s.r.Peek(2); len(p) > 0 && p[0] == '-' && (len(p) == 1 || p[1] <= ' ') {
				err = s.comment(c, "\n")
			} else {
				s.code(c)
			}
		case '/':
			// /*! … */ and /*M! … */ are run: they're code.
			p, _ := s.r.Peek(3)
			if len(p) > 0 && p[0] == '*' && !bytes.HasPrefix(p[1:], []byte("!")) && !bytes.HasPrefix(p[1:], []byte("M!")) {
				err = s.comment(c, "*/")
			} else {
				s.code(c)
			}
		default:
			s.code(c)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil // cut off; what checks completeness says so
			}
			return err
		}
	}
}

// comment copies a comment up to and including end.
func (s *scanner) comment(first byte, end string) error {
	_ = s.w.WriteByte(first)
	if end == "*/" { // not /*/
		c, err := s.r.ReadByte()
		if err != nil {
			return err
		}
		_ = s.w.WriteByte(c)
	}
	last := end[len(end)-1]
	var prev byte
	for {
		b, err := s.r.ReadSlice(last)
		_, _ = s.w.Write(b)
		if err == bufio.ErrBufferFull {
			prev = b[len(b)-1]
			continue
		}
		if err != nil {
			return err
		}
		if len(b) > 1 {
			prev = b[len(b)-2]
		}
		if len(end) == 1 || prev == end[0] {
			return nil
		}
		prev = last
	}
}

// identifier copies a `name`.
func (s *scanner) identifier() error {
	s.code('`')
	for {
		c, err := s.r.ReadByte()
		if err != nil {
			return err
		}
		if c == ';' { // not a statement's end in here
			_ = s.w.WriteByte(c)
			continue
		}
		s.code(c)
		if c == '`' {
			return nil
		}
	}
}

// literal rewrites the string literal that quote starts.
func (s *scanner) literal(quote byte) error {
	_ = s.w.WriteByte(quote)
	s.lit = s.lit[:0]
	for {
		b, err := s.r.ReadSlice(quote)
		s.lit = append(s.lit, b...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			_, _ = s.w.Write(s.lit)
			return err
		}
		if escaped(s.lit[:len(s.lit)-1]) {
			continue
		}
		// A doubled quote is one quote in the string.
		if p, _ := s.r.Peek(1); len(p) == 1 && p[0] == quote {
			c, _ := s.r.ReadByte()
			s.lit = append(s.lit, c)
			continue
		}
		break
	}
	raw := s.lit[:len(s.lit)-1]
	if s.rw.contains(raw) || s.networkTable() {
		s.unescaped = unescape(s.unescaped[:0], raw, quote)
		v := s.unescaped
		if s.networkTable() {
			v = s.rw.domain(v)
		}
		if n := s.rw.Value(v); !bytes.Equal(n, s.unescaped) {
			s.escd = escape(s.escd[:0], n)
			raw = s.escd
		}
	}
	_, _ = s.w.Write(raw)
	return s.w.WriteByte(quote)
}

// escaped reports whether b ends in an odd number of backslashes.
func escaped(b []byte) bool {
	n := 0
	for n < len(b) && b[len(b)-1-n] == '\\' {
		n++
	}
	return n%2 == 1
}

var networkTableRe = regexp.MustCompile("(?i)^(?:INSERT|REPLACE)\\s+(?:IGNORE\\s+)?INTO\\s+`?(?:[^`\\s(]*_)?(?:blogs|site)`?[\\s(]")

// networkTable reports whether the statement fills a multisite's blogs or
// site table, which hold its sites' domains.
func (s *scanner) networkTable() bool {
	if !s.rw.rules.Network {
		return false
	}
	if !s.headRead {
		s.headRead, s.network = true, networkTableRe.Match(s.head)
	}
	return s.network
}

var domainRe = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z][a-z0-9-]*$`)

// domain rewrites a value that is a multisite's domain, and remembers
// those the rules don't cover.
func (rw *Rewriter) domain(v []byte) []byte {
	if to, ok := rw.rules.host(string(v)); ok {
		rw.URLs++
		return []byte(to)
	}
	if d := string(v); domainRe.MatchString(d) && !slices.Contains(rw.Unknown, d) {
		rw.Unknown = append(rw.Unknown, d)
	}
	return v
}

// unescape reads a string literal as MariaDB does.
func unescape(dst, s []byte, quote byte) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == quote && i+1 < len(s) && s[i+1] == quote:
			i++
		case c == '\\' && i+1 < len(s):
			i++
			switch c = s[i]; c {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case '0':
				c = 0
			case 'Z':
				c = 26
			case 'b':
				c = 8
			case '%', '_': // kept escaped, for LIKE
				dst = append(dst, '\\')
			}
		}
		dst = append(dst, c)
	}
	return dst
}

// escape writes a string literal as mariadb-dump does.
func escape(dst, s []byte) []byte {
	for _, c := range s {
		switch c {
		case 0:
			dst = append(dst, '\\', '0')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case 26:
			dst = append(dst, '\\', 'Z')
		case '\\', '\'', '"':
			dst = append(dst, '\\', c)
		default:
			dst = append(dst, c)
		}
	}
	return dst
}
