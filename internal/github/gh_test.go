package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
)

// fakeGH answers gh commands by their arguments.
type fakeGH struct {
	calls  []string
	stdins []string
	out    map[string]string // by joined arguments
	fail   map[string]string // stderr, by joined arguments
	err    error
}

func (f *fakeGH) Run(_ context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if f.err != nil {
		return f.err
	}
	line := strings.Join(argv[1:], " ")
	f.calls = append(f.calls, line)
	in := ""
	if stdin != nil {
		b, _ := io.ReadAll(stdin)
		in = string(b)
	}
	f.stdins = append(f.stdins, in)
	if msg, ok := f.fail[line]; ok {
		_, _ = io.WriteString(stderr, msg)
		return errors.New("exit status 1")
	}
	_, _ = io.WriteString(stdout, f.out[line])
	return nil
}

func TestRepo(t *testing.T) {
	f := &fakeGH{out: map[string]string{"repo view acme/site --json nameWithOwner,visibility": `{"nameWithOwner":"acme/site","visibility":"PRIVATE"}`}}
	r, err := GH{f}.Repo(context.Background(), "acme/site")
	if err != nil || r != (Repo{Name: "acme/site", Private: true}) {
		t.Errorf("%+v %v", r, err)
	}

	f.fail = map[string]string{"repo view acme/site --json nameWithOwner,visibility": "To get started with GitHub CLI, please run:  gh auth login"}
	_, err = GH{f}.Repo(context.Background(), "acme/site")
	var e *Error
	if !errors.As(err, &e) || e.Hint != "log in with `gh auth login`" {
		t.Errorf("not logged in: %v", err)
	}

	_, err = GH{&fakeGH{err: &exec.Error{Name: "gh", Err: exec.ErrNotFound}}}.Repo(context.Background(), "acme/site")
	if !errors.As(err, &e) || !strings.Contains(e.Message, "isn't installed") {
		t.Errorf("no gh: %v", err)
	}
}

func TestEnvironment(t *testing.T) {
	path := "repos/acme/site/environments/production"
	list := "api " + path + "/deployment-branch-policies?per_page=100"
	f := &fakeGH{out: map[string]string{list: `{"branch_policies":[{"name":"release/*","type":"branch"}]}`}}
	if err := (GH{f}).Environment(context.Background(), "acme/site", "production", "main"); err != nil {
		t.Fatal(err)
	}
	want := []string{"api --method PUT " + path + " --input -", list, "api --method POST " + path + "/deployment-branch-policies -f name=main -f type=branch"}
	if fmt.Sprint(f.calls) != fmt.Sprint(want) {
		t.Errorf("calls %q, want %q", f.calls, want)
	}
	if !strings.Contains(f.stdins[0], `"custom_branch_policies":true`) {
		t.Errorf("body %s", f.stdins[0])
	}

	// The branch is allowed already: nothing more.
	f = &fakeGH{out: map[string]string{list: `{"branch_policies":[{"name":"main","type":"branch"}]}`}}
	if err := (GH{f}).Environment(context.Background(), "acme/site", "production", "main"); err != nil || len(f.calls) != 2 {
		t.Errorf("%v %q", err, f.calls)
	}

	// Any branch.
	f = &fakeGH{}
	if err := (GH{f}).Environment(context.Background(), "acme/site", "staging", ""); err != nil || len(f.calls) != 1 || f.stdins[0] != `{"deployment_branch_policy":null}` {
		t.Errorf("%v %q %q", err, f.calls, f.stdins)
	}
}

func TestSetSecret(t *testing.T) {
	f := &fakeGH{}
	g := GH{f}
	if err := g.SetSecret(context.Background(), "acme/site", "production", "TRELLIS_SSH_KEY", []byte("key")); err != nil {
		t.Fatal(err)
	}
	if err := g.SetSecret(context.Background(), "acme/site", "", "TRELLIS_SSH_KEY_PRODUCTION", []byte("key")); err != nil {
		t.Fatal(err)
	}
	want := []string{"secret set TRELLIS_SSH_KEY --repo acme/site --env production", "secret set TRELLIS_SSH_KEY_PRODUCTION --repo acme/site"}
	if fmt.Sprint(f.calls) != fmt.Sprint(want) || f.stdins[0] != "key" {
		t.Errorf("calls %q stdin %q", f.calls, f.stdins)
	}
}

func TestRepoName(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:acme/site.git":          "acme/site",
		"git@github.com:acme/site":              "acme/site",
		"https://github.com/acme/site.git":      "acme/site",
		"https://github.com/acme/site":          "acme/site",
		"ssh://git@github.com/acme/my.site.git": "acme/my.site",
		"git@gitlab.com:acme/site.git":          "",
		"https://github.com/acme":               "",
		"/srv/git/site.git":                     "",
	} {
		if got := RepoName(in); got != want {
			t.Errorf("RepoName(%s) = %q, want %q", in, got, want)
		}
	}
}
