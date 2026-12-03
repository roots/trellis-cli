// Package yamledit changes YAML files people write: trellis.yml. It edits
// the text where yaml.v3 says a value is, so everything else stays byte for
// byte as it was (comments, blank lines, quotes, order). Every edit is then
// parsed and compared with the change that was asked for, so a file it
// can't edit correctly is an error, never a wrong file.
package yamledit

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ErrByHand is the error for YAML the package can't edit (aliases, text it
// doesn't understand): someone has to.
var ErrByHand = errors.New("can't be edited automatically: edit it by hand")

// File is a YAML file being edited.
type File struct {
	src  []byte
	root *yaml.Node // the top-level mapping
}

// Parse reads src, a YAML mapping.
func Parse(src []byte) (*File, error) {
	f := &File{src: src}
	return f, f.parse()
}

func (f *File) parse() error {
	var doc yaml.Node
	if err := yaml.Unmarshal(f.src, &doc); err != nil {
		return err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return errors.New("not a YAML mapping")
	}
	f.root = doc.Content[0]
	return nil
}

// Bytes is the file as edited.
func (f *File) Bytes() []byte { return f.src }

// Append adds item to the end of the list at path, creating it (and the
// mappings above it) when it isn't there.
func (f *File) Append(item string, path ...string) error {
	n, err := f.find(path)
	if err != nil {
		return err
	}
	if n == nil || isEmpty(n) {
		return f.Set([]string{item}, path...)
	}
	if n.Kind != yaml.SequenceNode {
		return fmt.Errorf("%s isn't a list: %w", strings.Join(path, "."), ErrByHand)
	}
	want, err := f.expect(path, func(v any) any { return append(v.([]any), item) })
	if err != nil {
		return err
	}
	text := flow(item)
	if n.Style&yaml.FlowStyle != 0 {
		open := f.offset(n)
		end := f.closing(open)
		if end < 0 {
			return byHand(path)
		}
		last := end
		for last > open+1 && isSpace(f.src[last-1]) {
			last--
		}
		switch {
		case len(n.Content) == 0:
			text = string(f.src[open:open+1]) + text + string(f.src[end:end+1])
			return f.splice(open, end+1, text, want, path)
		case f.lineOf(open) == f.lineOf(end): // [a, b] on one line
			sep := ", "
			if f.src[last-1] == ',' {
				sep = " "
			}
			return f.splice(last, end, sep+text, want, path)
		}
		// One item a line: as the last one is, with its comma. The last
		// item's comma (or where it goes) is right after it.
		item := n.Content[len(n.Content)-1]
		itemEnd := f.scalarEnd(f.offset(item), true)
		at := f.eol(itemEnd)
		sep := ","
		if itemEnd < len(f.src) && f.src[itemEnd] == ',' {
			sep = ""
		}
		line := f.newline() + f.indentOf(f.offset(item)) + text + ","
		return f.splice(itemEnd, at, sep+string(f.src[itemEnd:at])+line, want, path)
	}
	item0 := n.Content[len(n.Content)-1]
	start := f.offset(item0)
	if item0.Kind != yaml.ScalarNode || item0.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return byHand(path)
	}
	lineStart := f.lineStart(start)
	prefix := string(f.src[lineStart:start])
	if strings.TrimLeft(prefix, " ") == "" || !strings.HasPrefix(strings.TrimLeft(prefix, " "), "-") || strings.Trim(prefix, " -") != "" {
		return byHand(path)
	}
	at := f.eol(f.scalarEnd(start, false))
	return f.splice(at, at, f.newline()+prefix+text, want, path)
}

// Remove removes item from the list at path. An emptied list stays, as [].
// It reports whether the item was there.
func (f *File) Remove(item string, path ...string) (bool, error) {
	n, err := f.find(path)
	if err != nil || n == nil || n.Kind != yaml.SequenceNode {
		return false, err
	}
	i := -1
	for j, c := range n.Content {
		if c.Kind == yaml.ScalarNode && c.Value == item {
			i = j
			break
		}
	}
	if i < 0 {
		return false, nil
	}
	want, err := f.expect(path, func(v any) any {
		list := v.([]any)
		return append(append([]any{}, list[:i]...), list[i+1:]...)
	})
	if err != nil {
		return false, err
	}
	start := f.offset(n.Content[i])
	if n.Style&yaml.FlowStyle != 0 {
		end := f.scalarEnd(start, true)
		switch {
		case i+1 < len(n.Content): // and the comma, up to the next item
			end = f.offset(n.Content[i+1])
		case i > 0: // and the comma before it
			start = f.scalarEnd(f.offset(n.Content[i-1]), true)
			if end < len(f.src) && f.src[end] == ',' { // a trailing comma stays
				end++
				return true, f.splice(start, end, ",", want, path)
			}
		default:
			open := f.offset(n)
			c := f.closing(open)
			if c < 0 {
				return false, byHand(path)
			}
			return true, f.splice(open, c+1, "[]", want, path)
		}
		return true, f.splice(start, end, "", want, path)
	}
	if len(n.Content) == 1 {
		// The key's line becomes "key: []", as a block list can't be empty.
		key := f.key(path)
		if key == nil {
			return false, byHand(path)
		}
		colon := f.offset(key) + len(key.Value)
		if key.Style != 0 || colon >= len(f.src) || f.src[colon] != ':' {
			return false, byHand(path)
		}
		from, to := f.lineStart(start), f.nextLine(f.scalarEnd(start, false))
		src := string(f.src[:colon+1]) + " []" + string(f.src[colon+1:from]) + string(f.src[to:])
		return true, f.replace([]byte(src), want, path)
	}
	from, to := f.lineStart(start), f.nextLine(f.scalarEnd(start, false))
	if f.src[to-1] != '\n' && from > 0 {
		// The last line: take the line break before it.
		from = f.eol(f.lineStart(from - 1))
	}
	return true, f.splice(from, to, "", want, path)
}

// Set sets the value at path (a string, or a list of them), creating the
// mappings above it. An existing value must be a scalar.
func (f *File) Set(value any, path ...string) error {
	if len(path) == 0 {
		return errors.New("no path")
	}
	var generic any
	switch v := value.(type) {
	case string:
		generic = v
	case []string:
		list := []any{}
		for _, s := range v {
			list = append(list, s)
		}
		generic = list
	default:
		return fmt.Errorf("can't write a %T", value)
	}
	want, err := f.expect(path, func(any) any { return generic })
	if err != nil {
		return err
	}
	text := flow(value)

	// The deepest mapping on the path that's there.
	n, depth := f.root, 0
	for depth < len(path) {
		c := child(n, path[depth])
		if c == nil {
			break
		}
		if c.Kind == yaml.AliasNode {
			return byHand(path)
		}
		depth++
		if depth == len(path) { // it's there: replace it
			if isEmpty(c) {
				return f.afterKey(path, " "+text, want)
			}
			if c.Kind != yaml.ScalarNode || c.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
				return byHand(path)
			}
			start := f.offset(c)
			return f.splice(start, f.scalarEnd(start, f.inFlow(path)), text, want, path)
		}
		if isEmpty(c) { // "production:" with nothing in it yet
			key := f.key(path[:depth])
			col := key.Column - 1
			return f.afterKey(path[:depth], f.nest(path[depth:], text, col+2), want)
		}
		if c.Kind != yaml.MappingNode {
			return fmt.Errorf("%s isn't a mapping: %w", strings.Join(path[:depth], "."), ErrByHand)
		}
		n = c
	}

	rest := path[depth:]
	if n.Style&yaml.FlowStyle != 0 {
		open := f.offset(n)
		end := f.closing(open)
		if end < 0 {
			return byHand(path)
		}
		entry := flowNest(rest, text)
		if len(n.Content) == 0 {
			return f.splice(open, end+1, "{ "+entry+" }", want, path)
		}
		last := end
		for last > open+1 && isSpace(f.src[last-1]) {
			last--
		}
		sep := ", "
		if f.src[last-1] == ',' {
			sep = " "
		}
		return f.splice(last, last, sep+entry, want, path)
	}
	col := n.Column - 1
	at := f.blockEnd(n, col)
	return f.splice(at, at, f.nest(rest, text, col), want, path)
}

// nest writes path: text as block mappings indented by col, each on a new
// line.
func (f *File) nest(path []string, text string, col int) string {
	var b strings.Builder
	for i, k := range path {
		b.WriteString(f.newline() + strings.Repeat(" ", col+2*i) + flow(k) + ":")
	}
	b.WriteString(" " + text)
	return b.String()
}

func flowNest(path []string, text string) string {
	s := text
	for i := len(path) - 1; i >= 0; i-- {
		s = flow(path[i]) + ": " + s
		if i > 0 {
			s = "{ " + s + " }"
		}
	}
	return s
}

// afterKey inserts text after the colon of the key at path, whose value is
// empty.
func (f *File) afterKey(path []string, text string, want any) error {
	key := f.key(path)
	if key == nil || key.Style != 0 {
		return byHand(path)
	}
	colon := f.offset(key) + len(key.Value)
	if colon >= len(f.src) || f.src[colon] != ':' {
		return byHand(path)
	}
	at := colon + 1
	if strings.HasPrefix(text, "\n") || strings.HasPrefix(text, "\r\n") {
		at = f.eol(at) // after the key's own comment
	}
	return f.splice(at, at, text, want, path)
}

// blockEnd is the end of the last line of block mapping n, whose keys are
// at column col: before the blank lines and comments that follow it.
func (f *File) blockEnd(n *yaml.Node, col int) int {
	end := f.eol(f.offset(deepest(n)))
	for at := f.nextLine(end); at < len(f.src); at = f.nextLine(at) {
		eol := f.eol(at)
		line := strings.TrimRight(string(f.src[at:eol]), " \t")
		indent := len(line) - len(strings.TrimLeft(line, " "))
		switch {
		case line == "":
		case indent > col || indent == col && !strings.HasPrefix(line[indent:], "#") && strings.ContainsAny(line[indent:indent+1], "]}"):
			end = eol // the rest of its last value
		case line[indent] == '#':
			// A comment: n's only if more of n follows.
		default:
			return end
		}
	}
	return end
}

// deepest is the last node in n, in document order.
func deepest(n *yaml.Node) *yaml.Node {
	for len(n.Content) > 0 {
		n = n.Content[len(n.Content)-1]
	}
	return n
}

// find returns the node at path (nil when there's none).
func (f *File) find(path []string) (*yaml.Node, error) {
	n := f.root
	for i, k := range path {
		n = child(n, k)
		if n == nil {
			return nil, nil
		}
		if n.Kind == yaml.AliasNode {
			return nil, byHand(path[:i+1])
		}
	}
	return n, nil
}

// key returns the key node of path.
func (f *File) key(path []string) *yaml.Node {
	n := f.root
	for i, k := range path {
		for j := 0; j+1 < len(n.Content); j += 2 {
			if n.Content[j].Value != k {
				continue
			}
			if i == len(path)-1 {
				return n.Content[j]
			}
			n = n.Content[j+1]
			break
		}
	}
	return nil
}

// inFlow reports whether path's value is inside a flow mapping.
func (f *File) inFlow(path []string) bool {
	n := f.root
	for _, k := range path {
		if n.Style&yaml.FlowStyle != 0 {
			return true
		}
		if n = child(n, k); n == nil {
			return false
		}
	}
	return false
}

func child(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// isEmpty reports a key with nothing after it ("production:").
func isEmpty(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null" && n.Value == ""
}

// expect is the whole document with the value at path changed by change.
func (f *File) expect(path []string, change func(any) any) (any, error) {
	var doc any
	if err := yaml.Unmarshal(f.src, &doc); err != nil {
		return nil, err
	}
	m, ok := doc.(map[string]any)
	if !ok {
		return nil, byHand(path)
	}
	for _, k := range path[:len(path)-1] {
		next, ok := m[k].(map[string]any)
		if !ok {
			if m[k] != nil {
				return nil, fmt.Errorf("%s isn't a mapping: %w", strings.Join(path, "."), ErrByHand)
			}
			next = map[string]any{}
			m[k] = next
		}
		m = next
	}
	last := path[len(path)-1]
	m[last] = change(m[last])
	return doc, nil
}

// splice replaces src[from:to] with text, if that's what makes the document
// want.
func (f *File) splice(from, to int, text string, want any, path []string) error {
	src := make([]byte, 0, len(f.src)+len(text))
	src = append(src, f.src[:from]...)
	src = append(src, text...)
	src = append(src, f.src[to:]...)
	return f.replace(src, want, path)
}

func (f *File) replace(src []byte, want any, path []string) error {
	var got any
	if err := yaml.Unmarshal(src, &got); err != nil || !reflect.DeepEqual(got, want) {
		return byHand(path)
	}
	old := f.src
	f.src = src
	if err := f.parse(); err != nil {
		f.src = old
		return byHand(path)
	}
	return nil
}

func byHand(path []string) error {
	return fmt.Errorf("%s %w", strings.Join(path, "."), ErrByHand)
}

// offset is where node n starts in src.
func (f *File) offset(n *yaml.Node) int {
	at := 0
	for line := 1; line < n.Line; line++ {
		i := bytes.IndexByte(f.src[at:], '\n')
		if i < 0 {
			return len(f.src)
		}
		at += i + 1
	}
	// Columns count characters.
	for col := 1; col < n.Column && at < len(f.src); col++ {
		at++
		for at < len(f.src) && f.src[at]&0xC0 == 0x80 {
			at++
		}
	}
	return at
}

func (f *File) lineStart(at int) int { return bytes.LastIndexByte(f.src[:at], '\n') + 1 }

func (f *File) lineOf(at int) int { return bytes.Count(f.src[:at], []byte("\n")) }

// eol is the end of at's line, before its line break.
func (f *File) eol(at int) int {
	i := bytes.IndexByte(f.src[at:], '\n')
	switch {
	case i < 0:
		return len(f.src)
	case i > 0 && f.src[at+i-1] == '\r':
		i--
	}
	return at + i
}

// nextLine is the start of the line after at's.
func (f *File) nextLine(at int) int {
	i := bytes.IndexByte(f.src[at:], '\n')
	if i < 0 {
		return len(f.src)
	}
	return at + i + 1
}

func (f *File) indentOf(at int) string {
	start := f.lineStart(at)
	end := start
	for end < len(f.src) && f.src[end] == ' ' {
		end++
	}
	return string(f.src[start:end])
}

// newline is the file's line break.
func (f *File) newline() string {
	if bytes.Contains(f.src, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// scalarEnd is the end of the scalar starting at start: its closing quote,
// or a plain one's last character (which in a flow collection can't be one
// of its indicators).
func (f *File) scalarEnd(start int, inFlow bool) int {
	if start >= len(f.src) {
		return start
	}
	if q := f.src[start]; q == '"' || q == '\'' {
		return f.quoteEnd(start)
	}
	end := start
	for i := start; i < len(f.src); i++ {
		c := f.src[i]
		if c == '\n' || c == '\r' || c == '#' && i > start && isSpace(f.src[i-1]) || inFlow && strings.IndexByte(",]}", c) >= 0 {
			break
		}
		if !isSpace(c) {
			end = i + 1
		}
	}
	return end
}

// quoteEnd is after the quoted scalar starting at start.
func (f *File) quoteEnd(start int) int {
	q := f.src[start]
	for i := start + 1; i < len(f.src); i++ {
		switch {
		case q == '"' && f.src[i] == '\\':
			i++
		case f.src[i] == q && q == '\'' && i+1 < len(f.src) && f.src[i+1] == q:
			i++
		case f.src[i] == q:
			return i + 1
		}
	}
	return len(f.src)
}

// closing is the offset of the bracket that closes the flow collection
// starting at open, or -1.
func (f *File) closing(open int) int {
	if open >= len(f.src) || f.src[open] != '[' && f.src[open] != '{' {
		return -1
	}
	depth := 0
	plain := false // inside a plain scalar, where quotes are ordinary
	for i := open; i < len(f.src); i++ {
		switch c := f.src[i]; {
		case c == '[' || c == '{':
			depth++
			plain = false
		case c == ']' || c == '}':
			if depth--; depth == 0 {
				return i
			}
			plain = false
		case c == ',' || c == '\n':
			plain = false
		case c == ':' && i+1 < len(f.src) && isSpace(f.src[i+1]):
			plain = false
		case c == '#' && isSpace(f.src[i-1]):
			i = f.eol(i) - 1
		case (c == '"' || c == '\'') && !plain:
			i = f.quoteEnd(i) - 1
			plain = true
		case !isSpace(c):
			plain = true
		}
	}
	return -1
}

// isPlain reports whether v needs no quotes anywhere: yaml.v3 writes it
// without any, and reads it back in a flow list.
func isPlain(v string) bool {
	if b, err := yaml.Marshal(v); err != nil || strings.TrimSpace(string(b)) != v {
		return false
	}
	var got []any
	return yaml.Unmarshal([]byte("["+v+"]"), &got) == nil && len(got) == 1 && got[0] == any(v)
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// flow writes v (a string, or a list of them) on one line, quoted only
// where it needs to be.
func flow(v any) string {
	switch v := v.(type) {
	case []string:
		items := make([]string, len(v))
		for i, s := range v {
			items[i] = flow(s)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case string:
		if isPlain(v) {
			return v
		}
		// As an item of a flow list, which is the strictest place it can go.
		n := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}}}
		b, err := yaml.Marshal(n)
		s := strings.TrimSpace(string(b))
		if err != nil || !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") || strings.Contains(s, "\n") {
			return fmt.Sprintf("%q", v)
		}
		return s[1 : len(s)-1]
	}
	panic(fmt.Sprintf("yamledit: %T", v))
}
