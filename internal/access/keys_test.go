package access

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/roots/trellis-cli/v2/internal/lock"
)

func TestAddKeys(t *testing.T) {
	for name, c := range map[string]struct {
		file, source   string
		keys           []string
		want           string
		added, removed []string
	}{
		"new":             {"", "", []string{"ssh-ed25519 AAA me@x"}, "ssh-ed25519 AAA me@x\n", []string{"ssh-ed25519 AAA me@x"}, nil},
		"from github":     {"", "github:a", []string{"ssh-ed25519 AAA", "ssh-rsa BBB x"}, "ssh-ed25519 AAA github:a\nssh-rsa BBB github:a\n", []string{"ssh-ed25519 AAA github:a", "ssh-rsa BBB github:a"}, nil},
		"same key":        {"ssh-ed25519 AAA me@x\n", "github:a", []string{"ssh-ed25519 AAA"}, "ssh-ed25519 AAA me@x\n", nil, nil},
		"fetched again":   {"# alice\nssh-ed25519 OLD github:a\nssh-rsa HER a@x\nage1abc\n", "github:a", []string{"ssh-ed25519 NEW"}, "# alice\nssh-rsa HER a@x\nage1abc\nssh-ed25519 NEW github:a\n", []string{"ssh-ed25519 NEW github:a"}, []string{"ssh-ed25519 OLD github:a"}},
		"age key":         {"ssh-ed25519 AAA me@x", "github:a", []string{"age1abc"}, "ssh-ed25519 AAA me@x\nage1abc\n", []string{"age1abc"}, nil},
		"another's stays": {"ssh-ed25519 AAA github:b\n", "github:a", []string{"ssh-ed25519 BBB"}, "ssh-ed25519 AAA github:b\nssh-ed25519 BBB github:a\n", []string{"ssh-ed25519 BBB github:a"}, nil},
		"twice":           {"", "", []string{"ssh-ed25519 AAA a", "ssh-ed25519 AAA b"}, "ssh-ed25519 AAA a\n", []string{"ssh-ed25519 AAA a"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			out, added, removed := AddKeys([]byte(c.file), c.source, c.keys)
			if diff := cmp.Diff(c.want, string(out)); diff != "" {
				t.Error(diff)
			}
			if diff := cmp.Diff(c.added, added); diff != "" {
				t.Errorf("added: %s", diff)
			}
			if diff := cmp.Diff(c.removed, removed); diff != "" {
				t.Errorf("removed: %s", diff)
			}
		})
	}
}

func TestRemoveKey(t *testing.T) {
	out, removed := RemoveKey([]byte("# alice\nssh-ed25519 AAA a@x\nage1abc\n"), "ssh-ed25519 AAA elsewhere")
	if string(out) != "# alice\nage1abc\n" || removed != "ssh-ed25519 AAA a@x" {
		t.Errorf("%q %q", out, removed)
	}
}

// Lines with options are compared whole: two keys limited to the same
// address aren't the same key.
func TestResolveKeys(t *testing.T) {
	fsys := fstest.MapFS{"keys/a.pub": {Data: []byte("# a\nssh-ed25519 AAA a@x\r\nfrom=\"10.0.0.1\" ssh-ed25519 BBB\nfrom=\"10.0.0.1\" ssh-ed25519 CCC\n\nage1abc\nssh-ed25519 AAA again\n")}}
	keys, errs := ResolveKeys([]string{"file:keys/a.pub", "ssh-ed25519 AAA literal", "nope"}, lock.New(), fsys)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), `"nope" must be`) {
		t.Errorf("errs = %v", errs)
	}
	want := []string{"ssh-ed25519 AAA a@x", `from="10.0.0.1" ssh-ed25519 BBB`, `from="10.0.0.1" ssh-ed25519 CCC`, "age1abc"}
	if diff := cmp.Diff(want, keys); diff != "" {
		t.Error(diff)
	}
	if diff := cmp.Diff(want[:3], SSH(keys)); diff != "" {
		t.Error(diff)
	}
}

func TestName(t *testing.T) {
	for ref, want := range map[string]string{
		"file:keys/alice.pub":            "alice",
		"github:bob":                     "bob",
		"ssh-ed25519 AAA carol@x":        "carol@x",
		"age1" + strings.Repeat("q", 40): "age1" + strings.Repeat("q", 20) + "…",
	} {
		if got := Name(ref); got != want {
			t.Errorf("Name(%q) = %q", ref, got)
		}
	}
}
