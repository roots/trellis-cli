package yamledit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestAppend(t *testing.T) {
	for name, c := range map[string]struct {
		in, want string
		path     []string
	}{
		"flow":                 {"a: [x, y] # who\nb: 1\n", "a: [x, y, NEW] # who\nb: 1\n", []string{"a"}},
		"flow spaced":          {"a: [ x, y ]\n", "a: [ x, y, NEW]\n", []string{"a"}},
		"flow trailing comma":  {"a: [x, ]\n", "a: [x, NEW]\n", []string{"a"}},
		"flow empty":           {"a: []\n", "a: [NEW]\n", []string{"a"}},
		"flow quoted brackets": {"a: [\"x]\", 'it''s ]', don't]\n", "a: [\"x]\", 'it''s ]', don't, NEW]\n", []string{"a"}},
		"flow in flow":         {"a: { b: [x], c: 1 }\n", "a: { b: [x, NEW], c: 1 }\n", []string{"a", "b"}},
		"flow lines":           {"a: [\n  x, # one\n  y # two\n]\nb: 1\n", "a: [\n  x, # one\n  y, # two\n  NEW,\n]\nb: 1\n", []string{"a"}},
		"flow lines comma":     {"a: [\n  x,\n  y, # two\n]\n", "a: [\n  x,\n  y, # two\n  NEW,\n]\n", []string{"a"}},
		"block":                {"a:\n  - x\n  - y # why\n\n# b's\nb: 1\n", "a:\n  - x\n  - y # why\n  - NEW\n\n# b's\nb: 1\n", []string{"a"}},
		"block unindented":     {"a:\n- x\nb: 1\n", "a:\n- x\n- NEW\nb: 1\n", []string{"a"}},
		"block wide dash":      {"a:\n  -   x\n", "a:\n  -   x\n  -   NEW\n", []string{"a"}},
		"block at the end":     {"a:\n  - x", "a:\n  - x\n  - NEW", []string{"a"}},
		"block quoted":         {"a:\n  - \"x # y\" # z\n", "a:\n  - \"x # y\" # z\n  - NEW\n", []string{"a"}},
		"crlf":                 {"a:\r\n  - x\r\nb: 1\r\n", "a:\r\n  - x\r\n  - NEW\r\nb: 1\r\n", []string{"a"}},
		"not ascii":            {"é: { ü: [x] }\n", "é: { ü: [x, NEW] }\n", []string{"é", "ü"}},
		"missing":              {"a:\n  b: 1\n\n# c\nc: 1\n", "a:\n  b: 1\n  l: [NEW]\n\n# c\nc: 1\n", []string{"a", "l"}},
		"missing key":          {"a: 1\n", "a: 1\nb:\n  c:\n    l: [NEW]\n", []string{"b", "c", "l"}},
		"empty value":          {"a:\n  l: # none yet\n  m: 1\n", "a:\n  l: [NEW] # none yet\n  m: 1\n", []string{"a", "l"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := Parse([]byte(c.in))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Append("NEW", c.path...); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(c.want, string(f.Bytes())); diff != "" {
				t.Error(diff)
			}
		})
	}
}

func TestRemove(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"flow first":           {"a: [X, y]\n", "a: [y]\n"},
		"flow middle":          {"a: [w, X, y]\n", "a: [w, y]\n"},
		"flow last":            {"a: [w, X] # who\n", "a: [w] # who\n"},
		"flow only":            {"a: [ X ]\n", "a: []\n"},
		"flow quoted":          {"a: [\"w,\", \"X\", y]\n", "a: [\"w,\", y]\n"},
		"flow lines":           {"a: [\n  w,\n  X, # bye\n]\n", "a: [\n  w, # bye\n]\n"},
		"block first":          {"a:\n  - X # bye\n  - y\n", "a:\n  - y\n"},
		"block last":           {"a:\n  - w\n  - X\n\nb: 1\n", "a:\n  - w\n\nb: 1\n"},
		"block only":           {"a: # who\n  - X\nb: 1\n", "a: [] # who\nb: 1\n"},
		"block end of file":    {"a:\n  - w\n  - X", "a:\n  - w"},
		"block comments":       {"a:\n  # us\n  - w\n  # them\n  - X\n", "a:\n  # us\n  - w\n  # them\n"},
		"block with a comment": {"a:\n  - X # one\n  - Y # two\n", "a:\n  - Y # two\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := Parse([]byte(c.in))
			if err != nil {
				t.Fatal(err)
			}
			ok, err := f.Remove("X", "a")
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			if diff := cmp.Diff(c.want, string(f.Bytes())); diff != "" {
				t.Error(diff)
			}
			if ok, err := f.Remove("X", "a"); ok || err != nil {
				t.Errorf("removed it twice: %v %v", ok, err)
			}
		})
	}
}

func TestSet(t *testing.T) {
	for name, c := range map[string]struct {
		in, want string
		value    any
		path     []string
	}{
		"replace":            {"a: { host: 1.2.3.4, b: 1 }\n", "a: { host: 5.6.7.8, b: 1 }\n", "5.6.7.8", []string{"a", "host"}},
		"replace quoted":     {"a: \"x # y\" # z\n", "a: new # z\n", "new", []string{"a"}},
		"a number":           {"a: x\n", "a: \"10\"\n", "10", []string{"a"}},
		"needs quotes":       {"a: x\n", "a: 'b: c'\n", "b: c", []string{"a"}},
		"list":               {"a:\n  b: 1\n", "a:\n  b: 1\n  l: [x, 'y, z']\n", []string{"x", "y, z"}, []string{"a", "l"}},
		"new in flow":        {"a: { b: 1 }\n", "a: { b: 1, c: { d: x } }\n", "x", []string{"a", "c", "d"}},
		"new in empty flow":  {"a: {}\n", "a: { b: x }\n", "x", []string{"a", "b"}},
		"empty mapping":      {"a:\n  b: # later\n  c:\n    d: 1\n", "a:\n  b: # later\n    host: x\n  c:\n    d: 1\n", "x", []string{"a", "b", "host"}},
		"after a literal":    {"a:\n  run: |\n    one\n    # not a comment\n\n# b's\nb: 1\n", "a:\n  run: |\n    one\n    # not a comment\n  c: x\n\n# b's\nb: 1\n", "x", []string{"a", "c"}},
		"after a flow":       {"a:\n  l: [\n    x,\n  ]\nb: 1\n", "a:\n  l: [\n    x,\n  ]\n  c: x\nb: 1\n", "x", []string{"a", "c"}},
		"after a comment":    {"a:\n  # host: later\n  b:\n    c: 1\n  # the end\nd: 1\n", "a:\n  # host: later\n  b:\n    c: 1\n  host: x\n  # the end\nd: 1\n", "x", []string{"a", "host"}},
		"no final newline":   {"a:\n  b: 1", "a:\n  b: 1\n  c: x", "x", []string{"a", "c"}},
		"key needing quotes": {"a:\n  b: 1\n", "a:\n  b: 1\n  '*.example.com': x\n", "x", []string{"a", "*.example.com"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := Parse([]byte(c.in))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Set(c.value, c.path...); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(c.want, string(f.Bytes())); diff != "" {
				t.Error(diff)
			}
		})
	}
}

// What can't be edited safely is an error, and leaves the file alone.
func TestByHand(t *testing.T) {
	for name, c := range map[string]struct {
		in   string
		edit func(*File) error
	}{
		"alias":          {"t: &t [x]\na: *t\n", func(f *File) error { return f.Append("y", "a") }},
		"anchored list":  {"t: &t [x]\na: *t\n", func(f *File) error { return f.Append("y", "t") }},
		"in an alias":    {"t: &t { l: [x] }\na: *t\n", func(f *File) error { return f.Set("y", "a", "z") }},
		"merged":         {"t: &t\n  l: [x]\na:\n  <<: *t\n", func(f *File) error { return f.Append("y", "t", "l") }}, // would change a too
		"not a list":     {"a: x\n", func(f *File) error { return f.Append("y", "a") }},
		"not a mapping":  {"a: x\n", func(f *File) error { return f.Set("y", "a", "b") }},
		"a list of maps": {"a:\n  - b: 1\n", func(f *File) error { return f.Append("y", "a") }},
		"over a list":    {"a: [x]\n", func(f *File) error { return f.Set("y", "a") }},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := Parse([]byte(c.in))
			if err != nil {
				t.Fatal(err)
			}
			if err := c.edit(f); !errors.Is(err, ErrByHand) {
				t.Errorf("err = %v", err)
			}
			if string(f.Bytes()) != c.in {
				t.Errorf("changed the file: %s", f.Bytes())
			}
		})
	}
	for _, in := range []string{"", "- x\n", "x\n", "a: [\n"} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Errorf("parsed %q", in)
		}
	}
}

// Edits to real trellis.yml files change the lines they mean to and
// nothing else, and undo each other.
func TestProjects(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("..", "testdata", "projects", "*", "trellis.yml"))
	more, _ := filepath.Glob(filepath.Join("..", "scaffold", "testdata", "*.yml"))
	files = append(files, more...)
	if len(files) < 4 {
		t.Fatalf("only %d files", len(files))
	}
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Append("file:keys/new.pub", "access", "admins"); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if d := strings.Count(string(f.Bytes()), "\n") - strings.Count(string(b), "\n"); d != 0 {
			t.Errorf("%s: %d more lines", path, d)
		}
		if _, err := f.Remove("file:keys/new.pub", "access", "admins"); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if diff := cmp.Diff(string(b), string(f.Bytes())); diff != "" {
			t.Errorf("%s: adding then removing left a change:\n%s", path, diff)
		}
		if err := f.Append("file:keys/new.pub", "environments", "production", "access", "deploy"); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if !strings.Contains(string(f.Bytes()), "\n    access:\n      deploy: [file:keys/new.pub]\n") {
			t.Errorf("%s:\n%s", path, f.Bytes())
		}
	}
}
