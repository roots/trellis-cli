package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

var reportRe = regexp.MustCompile("\x1b\\]7501;([^\x1b\x07]*)\x1b\\\\")

// statuses are the reports in out, as "state kind: message".
func statuses(t *testing.T, out string) []string {
	t.Helper()
	var got []string
	for _, m := range reportRe.FindAllStringSubmatch(out, -1) {
		v := map[string]string{}
		for _, pair := range strings.Split(m[1], ":") {
			key, value, ok := strings.Cut(pair, "=")
			if !ok || !regexp.MustCompile(`^[a-z]+$`).MatchString(key) || !regexp.MustCompile(`^[A-Za-z0-9_.,+/=-]*$`).MatchString(value) {
				t.Errorf("not the protocol's: %q", m[1])
			}
			v[key] = value
		}
		msg, err := base64.StdEncoding.DecodeString(v["msg"])
		if err != nil || v["app"] != "trellis" {
			t.Errorf("%q: %v", m[1], err)
		}
		got = append(got, strings.TrimSpace(v["state"]+" "+v["kind"])+": "+string(msg))
	}
	return got
}

func TestStatus(t *testing.T) {
	s, in, _, errOut := Test()
	s.SetTTY(true)
	// Nothing until a command starts reporting.
	s.Status.Working("a")
	s.Status.Blocked(needsAuth, "b")()
	s.Status.Failed("c")
	in.WriteString("y\nproduction\n8.4\n")
	if err := s.Confirm("Quiet?", false); err != nil {
		t.Fatal(err)
	}
	if got := statuses(t, errOut.String()); len(got) != 0 {
		t.Errorf("reported %q", got)
	}

	s.Status.Start("trellis apply production")
	s.Status.Working("Connecting…")
	s.Status.Working("Connecting…") // no news
	if err := s.ConfirmName("This replaces it.", "production", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ask(Question{Prompt: "PHP version", Default: "8.3"}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Confirm("Sure?", true); err != nil { // --yes doesn't wait
		t.Fatal(err)
	}
	s.Status.Outcome = "Applied production: generation 2."
	s.Status.Done()
	s.Status.Working("too late")
	s.Status.Failed("too late")
	want := []string{
		"working: trellis apply production",
		"working: Connecting",
		"blocked permission: This replaces it.",
		"working: Connecting",
		"blocked question: PHP version",
		"working: Connecting",
		"done: Applied production: generation 2.",
	}
	if got := statuses(t, errOut.String()); !slices.Equal(got, want) {
		t.Errorf("reported\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestStatusEnds(t *testing.T) {
	for want, end := range map[string]func(*Status){
		"done: trellis up":    func(s *Status) { s.Done() },
		"error: it broke":     func(s *Status) { s.Failed("it broke\nin two lines") },
		"idle: ":              func(s *Status) { s.Stopped() },
		"error: no such luck": func(s *Status) { s.Blocked(needsAuth, "x"); s.Failed("no such luck") },
	} {
		var out bytes.Buffer
		s := Status{out: &out}
		s.Start("trellis up")
		end(&s)
		got := statuses(t, out.String())
		if got[len(got)-1] != want {
			t.Errorf("ended with %q, want %q", got, want)
		}
	}
}

// Without a terminal, nothing is written.
func TestStatusWithoutTerminal(t *testing.T) {
	s, _, _, errOut := Test()
	s.Status.Start("trellis deploy production")
	s.Status.Working("x")
	s.Status.Blocked(needsAuth, "x")()
	s.Status.Done()
	if errOut.Len() != 0 {
		t.Errorf("wrote %q", errOut)
	}
}

// The protocol discards reports with control characters or too much text.
func TestStatusMessages(t *testing.T) {
	for in, want := range map[string]string{
		"two\nlines":                   "two",
		"a\ttab\x1b[31m red\x07\u009b": "a tab [31m red",
		"bad \xff utf8":                "bad utf8",
		"  spaces   between  ":         "spaces between",
		"Starting the VM…":             "Starting the VM",
		"up at 192.0.2.1:":             "up at 192.0.2.1",
		"Apply? ":                      "Apply?",
		"日本語":                          "日本語",
		"":                             "",
	} {
		if got := oneLine(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	long := oneLine(strings.Repeat("日", 5000))
	if utf8.RuneCountInString(long) != maxStatus || len(long) > 2048 || !strings.HasSuffix(long, "…") {
		t.Errorf("%d characters, %d bytes", utf8.RuneCountInString(long), len(long))
	}
}

// Reports come from what runs at the same time (a copy and its steps).
func TestStatusConcurrently(t *testing.T) {
	var out bytes.Buffer
	s := Status{out: &out}
	s.Start("trellis pull")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 50 {
				s.Working(strings.Repeat("x", i+1))
				s.Blocked(needsAuth, "y")()
			}
		})
	}
	wg.Wait()
	s.Done()
	got := statuses(t, out.String())
	if reportRe.ReplaceAllString(out.String(), "") != "" || got[len(got)-1] != "done: trellis pull" {
		t.Error("reports are mixed up")
	}
}

// sudo may wait for a password while nobody looks.
func TestStatusSudo(t *testing.T) {
	s, _, _, errOut := Test()
	s.SetTTY(true)
	s.Status.Start("trellis up")
	failed := errors.New("exit status 1")
	e := sudoExec{execFunc(func() error { return failed }), s}
	if err := e.Run(context.Background(), []string{"sudo", "cp"}, nil, nil, nil); err != failed {
		t.Error(err)
	}
	want := []string{"working: trellis up", "blocked auth: sudo may ask for your password", "working: trellis up"}
	if got := statuses(t, errOut.String()); !slices.Equal(got, want) {
		t.Errorf("reported %q", got)
	}
}

type execFunc func() error

func (f execFunc) Run(context.Context, []string, io.Reader, io.Writer, io.Writer) error { return f() }
