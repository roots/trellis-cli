package scaffold

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/roots/trellis-cli/v2/internal/config"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestDomainsFor(t *testing.T) {
	for in, want := range map[string]Domains{
		"example.com":         {Site: "example.com", Production: "example.com", Staging: "staging.example.com", Dev: "example.test"},
		"www.example.com":     {Site: "example.com", Production: "www.example.com", Staging: "staging.example.com", Dev: "example.test"},
		"Example.co.uk.":      {Site: "example.co.uk", Production: "example.co.uk", Staging: "staging.example.co.uk", Dev: "example.test"},
		"blog.example.com":    {Site: "blog.example.com", Production: "blog.example.com", Staging: "staging.blog.example.com", Dev: "blog.example.test"},
		"shop.example.com.au": {Site: "shop.example.com.au", Production: "shop.example.com.au", Staging: "staging.shop.example.com.au", Dev: "shop.example.test"},
	} {
		got, err := DomainsFor(in)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("%s: %s", in, diff)
		}
	}
	for _, bad := range []string{"example", "co.uk", "*.example.com", "exa mple.com", ""} {
		if d, err := DomainsFor(bad); err == nil {
			t.Errorf("%q: got %+v", bad, d)
		}
	}
}

// The trellis.yml new writes is valid, and every environment resolves.
func TestTrellisYML(t *testing.T) {
	d, _ := DomainsFor("example.com")
	for name, s := range map[string]Spec{
		"file-key": {Domains: d, Branch: "main", PHP: "8.4", Admin: "file:keys/scott.pub"},
		"age-key": {Domains: d, Branch: "feature/a: b", Repo: "git@github.com:example/example.com.git", PHP: "8.3",
			Admin: "github:scott", Recipient: "age1qyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqs3290gq", RecipientNote: "scott's Trellis age key"},
	} {
		t.Run(name, func(t *testing.T) {
			b := TrellisYML(s)
			golden := filepath.Join("testdata", name+".yml")
			if *update {
				if err := os.WriteFile(golden, b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(string(want), string(b)); diff != "" {
				t.Errorf("trellis.yml (-golden +got; go test -update):\n%s", diff)
			}
			c, err := config.Parse(b)
			if err != nil {
				t.Fatal(err)
			}
			for _, env := range Environments {
				e, err := c.Resolve(env)
				if err != nil {
					t.Fatalf("%s: %v", env, err)
				}
				site := e.Sites[0]
				if site.Name != "example.com" || site.Domain != d.ForEnv(env) || site.Branch != s.Branch || e.Server.PHP.Version != s.PHP {
					t.Errorf("%s: %+v", env, site)
				}
				if e.Access.Admins[0] != s.Admin || (s.Recipient != "") != (len(e.Access.Recipients) == 1) {
					t.Errorf("%s: access = %+v", env, e.Access)
				}
			}
		})
	}
}
