package ui

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// vt is a tiny terminal emulator: enough of one to check what the live area
// leaves on screen. It keeps every line ever written (scrollback included)
// and understands \r, \n, cursor up (CSI n A), clear to end of screen
// (CSI J) and of line (CSI K); colors and OSC sequences take no room.
type vt struct {
	mu    sync.Mutex
	lines []string
	row   int
	col   int
	cols  int
}

var vtSeq = regexp.MustCompile("^(\x1b\\[([0-9]*)([A-Za-z])|\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\))")

func newVT(cols int) *vt { return &vt{lines: []string{""}, cols: cols} }

func (t *vt) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := string(p)
	for s != "" {
		if m := vtSeq.FindStringSubmatch(s); m != nil {
			n, _ := strconv.Atoi(m[2])
			switch m[3] {
			case "A":
				t.row = max(0, t.row-max(n, 1))
			case "J":
				t.lines[t.row] = cut(t.lines[t.row], t.col)
				t.lines = t.lines[:t.row+1]
			case "K":
				t.lines[t.row] = cut(t.lines[t.row], t.col)
			}
			s = s[len(m[0]):]
			continue
		}
		r := []rune(s)[0]
		s = s[len(string(r)):]
		switch r {
		case '\r':
			t.col = 0
		case '\n':
			t.row++
			t.col = 0
			if t.row == len(t.lines) {
				t.lines = append(t.lines, "")
			}
		default:
			if t.col >= t.cols { // wrap
				t.row++
				t.col = 0
				if t.row == len(t.lines) {
					t.lines = append(t.lines, "")
				}
			}
			line := []rune(t.lines[t.row])
			for len(line) < t.col {
				line = append(line, ' ')
			}
			if t.col < len(line) {
				line[t.col] = r
			} else {
				line = append(line, r)
			}
			t.lines[t.row] = string(line)
			t.col++
		}
	}
	return len(p), nil
}

func cut(s string, col int) string {
	r := []rune(s)
	if col < len(r) {
		return string(r[:col])
	}
	return s
}

// screen is what's on it, without trailing empty lines.
func (t *vt) screen() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]string, len(t.lines))
	for i, l := range t.lines {
		out[i] = strings.TrimRight(l, " ")
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock                   { return &clock{time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)} }
func caps(unicode bool) Caps             { return Caps{Unicode: unicode} }
func lines(s ...string) string           { return strings.Join(s, "\n") }

func liveScreen(term *vt, c *clock) *Screen {
	return NewScreen(Options{Out: term, Err: term, OutTTY: true, Live: true, OutCaps: caps(true), ErrCaps: caps(true),
		Width: func() int { return term.cols }, Now: c.now, Tick: -1})
}

func TestLiveArea(t *testing.T) {
	term, c := newVT(100), newClock()
	s := liveScreen(term, c)
	fmt.Fprintln(s.Stdout(), "Creating the development VM")

	vm := s.Start("VM", "creating trellis-example.com")
	want := lines("Creating the development VM", "  ⠋ VM          creating trellis-example.com")
	if got := term.screen(); got != want {
		t.Fatalf("started:\n%s\nwant:\n%s", got, want)
	}

	// A second step, a redraw with its time, and a warning above them.
	c.advance(3 * time.Second)
	srv := s.Start("Server", "applying")
	vm.Update("booting")
	s.Tick()
	fmt.Fprintln(s.Stderr(), "! a warning")
	want = lines("Creating the development VM", "! a warning",
		"  ⠙ VM          booting                                                     3.0s",
		"  ⠙ Server      applying")
	if got := term.screen(); got != want {
		t.Fatalf("two steps:\n%s\nwant:\n%s", got, want)
	}

	// The first ends: its line moves above the one still running.
	c.advance(time.Second)
	vm.Done("trellis-example.com")
	srv.Fail("php8.4-fpm didn't restart", "ERROR: FPM initialization failed")
	fmt.Fprintln(s.Stdout(), "result")
	want = lines("Creating the development VM", "! a warning",
		"  ✓ VM          trellis-example.com                                         4.0s",
		"  ✗ Server      php8.4-fpm didn't restart                                   1.0s",
		"      ERROR: FPM initialization failed",
		"result")
	if got := term.screen(); got != want {
		t.Fatalf("ended:\n%s\nwant:\n%s", got, want)
	}
}

func TestLiveAreaPausesForPrompts(t *testing.T) {
	term, c := newVT(80), newClock()
	s := liveScreen(term, c)
	st := s.Start("Hosts", "pointing example.test at the VM")
	resume := s.Pause()
	fmt.Fprint(s.Stderr(), "Password:")
	s.Tick() // mid-prompt: nothing redraws
	if got := term.screen(); got != "Password:" {
		t.Fatalf("paused:\n%q", got)
	}
	fmt.Fprintln(s.Stderr())
	resume()
	st.Done("example.test → 192.168.64.6")
	if got, want := term.screen(), lines("Password:", "  ✓ Hosts       example.test → 192.168.64.6"); got != want {
		t.Fatalf("resumed:\n%s\nwant:\n%s", got, want)
	}

	// A prompt written without pausing hides the area until its line ends.
	st = s.Start("Hosts", "again")
	fmt.Fprint(s.Stderr(), "Continue? [y/N] ")
	s.Tick()
	if got := term.screen(); !strings.HasSuffix(got, "Continue? [y/N]") {
		t.Fatalf("mid-line:\n%s", got)
	}
	fmt.Fprintln(s.Stderr(), "y")
	s.Tick()
	if got := term.screen(); !strings.HasSuffix(got, "Continue? [y/N] y\n  ⠙ Hosts       again") {
		t.Fatalf("after the answer:\n%s", got)
	}
	st.Done("again")
}

func TestLiveLinesFitTheTerminal(t *testing.T) {
	term, c := newVT(40), newClock()
	s := liveScreen(term, c)
	st := s.Start("Composer", "installing roots/wordpress-no-content and 72 other packages")
	if got := term.screen(); got != "  ⠋ Composer    installing roots/wordp…" {
		t.Fatalf("narrow:\n%q", got)
	}
	// The terminal narrows: the drawn line wraps, and the redraw still
	// clears all of it.
	term.cols = 20
	term.lines = []string{"  ⠋ Composer    insta", "lling roots/wordp…", ""}
	term.row = 2
	s.Tick()
	if got := term.screen(); got != "  ⠙ Composer    in…" {
		t.Fatalf("narrowed:\n%q", got)
	}
	st.Done("73 packages")
}

func TestPlainSteps(t *testing.T) {
	var out, errb bytes.Buffer
	c := newClock()
	s := NewScreen(Options{Out: &out, Err: &errb, OutCaps: caps(false), ErrCaps: caps(false), Now: c.now})
	st := s.Start("Built", "composer install")
	st.Detail("Installing dependencies from lock file")
	c.advance(6100 * time.Millisecond)
	st.Done("412 files · 9.8 MB")
	s.Start("Uploaded", "").Fail("connection lost")
	if got, want := errb.String(), "  v Built       412 files · 9.8 MB                                         6.1s\n  x Uploaded    connection lost\n"; got != want {
		t.Errorf("plain:\n%q\nwant:\n%q", got, want)
	}
	// A line too long for the width isn't cut, and keeps its time apart.
	errb.Reset()
	st = s.Start("production", "applying")
	c.advance(41 * time.Second)
	st.Done(strings.Repeat("15 packages · ", 6) + "reloaded ssh")
	if got := errb.String(); !strings.HasSuffix(got, "reloaded ssh  41s\n") {
		t.Errorf("long plain line:\n%q", got)
	}

	// GitHub Actions: details in groups, failures annotated.
	errb.Reset()
	s = NewScreen(Options{Out: &out, Err: &errb, GitHubActions: true, ErrCaps: caps(true), Now: c.now})
	st = s.Start("Built", "example.com at main")
	st.Detail("Installing dependencies")
	st.Fail("composer install failed", "Your requirements could not be resolved")
	want := "::group::Built example.com at main\n      Installing dependencies\n::endgroup::\n  ✗ Built       composer install failed\n      Your requirements could not be resolved\n::error title=Built::composer install failed\n"
	if got := errb.String(); got != want {
		t.Errorf("actions:\n%s\nwant:\n%s", got, want)
	}
}

func TestCloseEndsRunningSteps(t *testing.T) {
	term, c := newVT(80), newClock()
	s := liveScreen(term, c)
	s.Start("Server", "installing packages")
	s.Close()
	if got := term.screen(); got != "  ✗ Server      stopped · installing packages" {
		t.Fatalf("closed:\n%q", got)
	}
}

func TestLog(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	for i := range 3 {
		l, err := OpenLog(dir, "apply-production", 2, c.now)
		if err != nil {
			t.Fatal(err)
		}
		l.Printf("run %d", i)
		_ = l.Close()
		later := c.t.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(l.Path(), later, later)
		c.advance(time.Minute)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("kept %d logs, want 2", len(entries))
	}
	b, _ := os.ReadFile(filepath.Join(dir, entries[1].Name()))
	if !strings.HasSuffix(string(b), " run 2\n") {
		t.Errorf("newest log: %q", b)
	}

	// A screen logs what it prints and its steps' details, without colors.
	var errb bytes.Buffer
	l, _ := OpenLog(dir, "deploy", 5, c.now)
	s := NewScreen(Options{Err: &errb, ErrCaps: Caps{Color: true, Unicode: true}, Now: c.now})
	s.SetLog(l)
	st := s.Start("Built", "composer install")
	st.Detail("\x1b[32mInstalling\x1b[0m")
	st.Done("412 files")
	fmt.Fprintln(s.Stderr(), "\x1b[1mDeployed\x1b[0m")
	b, _ = os.ReadFile(l.Path())
	for _, want := range []string{"Built: composer install", "  Installing", "Built: ✓ 412 files", "Deployed"} {
		if !strings.Contains(string(b), want) || strings.Contains(string(b), "\x1b") {
			t.Errorf("log lacks %q, or has escapes:\n%s", want, b)
		}
	}
}

func TestText(t *testing.T) {
	th := Theme{Caps{Color: true, Unicode: true}}
	for _, c := range []struct {
		in    string
		width int
		want  string
	}{
		{"hello", 10, "hello"},
		{"hello world", 8, "hello w…"},
		{th.Green("hello world"), 8, "\x1b[32mhello w…\x1b[0m"},
		{"日本語のテキスト", 7, "日本語…"},
		{"deploy 🚀 rocket", 9, "deploy …"},
		{"deploy 🚀 rocket", 10, "deploy 🚀…"},
		{"\x1b]8;;https://x\x1b\\link text\x1b]8;;\x1b\\", 5, "\x1b]8;;https://x\x1b\\link…\x1b]8;;\x1b\\"},
	} {
		if got := Truncate(c.in, c.width); got != c.want {
			t.Errorf("Truncate(%q, %d) = %q, want %q", c.in, c.width, got, c.want)
		}
		if got := Width(Truncate(c.in, c.width)); got > c.width {
			t.Errorf("Truncate(%q, %d) is %d wide", c.in, c.width, got)
		}
	}
	if got := truncate("hello world", 8, "..."); got != "hello..." {
		t.Errorf("ASCII truncate = %q", got)
	}
	if got := Width("日本 🚀 \x1b[1mx\x1b[0m"); got != 9 {
		t.Errorf("Width = %d", got)
	}
	if got := Wrap("one two three four", 9); strings.Join(got, "|") != "one two|three|four" {
		t.Errorf("Wrap = %q", got)
	}
	if got := th.Inline("run `trellis up` now"); got != "run \x1b[36mtrellis up\x1b[0m now" {
		t.Errorf("Inline = %q", got)
	}
	if got := (Theme{}).Inline("run `trellis up`"); got != "run `trellis up`" {
		t.Errorf("Inline without color = %q", got)
	}
	for d, want := range map[time.Duration]string{400 * time.Millisecond: "0.4s", 8200 * time.Millisecond: "8.2s", 41 * time.Second: "41s", 91 * time.Second: "1m 31s", 2*time.Hour + 5*time.Minute: "2h 5m"} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%s) = %s, want %s", d, got, want)
		}
	}
}

func TestDetectCaps(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	for _, c := range []struct {
		name string
		tty  bool
		env  func(string) string
		want Caps
	}{
		{"terminal", true, env("TERM", "xterm-256color", "LANG", "en_CA.UTF-8"), Caps{Color: true, Unicode: true}},
		{"no locale", true, env("TERM", "xterm-256color"), Caps{Color: true, Unicode: true}},
		{"pipe", false, env("TERM", "xterm-256color"), Caps{Unicode: true}},
		{"NO_COLOR", true, env("TERM", "xterm", "NO_COLOR", "1"), Caps{Unicode: true}},
		{"dumb", true, env("TERM", "dumb"), Caps{}},
		{"C locale", true, env("TERM", "xterm", "LC_ALL", "C"), Caps{Color: true}},
		{"Actions", false, env("GITHUB_ACTIONS", "true", "LANG", "C.UTF-8"), Caps{Color: true, Unicode: true}},
		{"Ghostty", true, env("TERM", "xterm-ghostty"), Caps{Color: true, Unicode: true, Links: true}},
		{"iTerm in tmux", true, env("TERM", "tmux-256color", "TERM_PROGRAM", "iTerm.app", "TMUX", "/tmp/t"), Caps{Color: true, Unicode: true}},
	} {
		if got := DetectCaps(c.tty, c.env); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// TestConcurrent runs the ticker while other goroutines update steps and
// print: run it with -race.
func TestConcurrent(t *testing.T) {
	term := newVT(80)
	s := NewScreen(Options{Out: term, Err: term, OutTTY: true, Live: true, ErrCaps: caps(true), Tick: time.Millisecond})
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			st := s.Start("Step", "running")
			for j := range 50 {
				st.Update(fmt.Sprintf("%d of 50", j))
				if j%10 == 0 {
					fmt.Fprintf(s.Stderr(), "note %d %d\n", i, j)
				}
				time.Sleep(100 * time.Microsecond)
			}
			st.Done("done")
		})
	}
	wg.Wait()
	s.Close()
	if got := strings.Count(term.screen(), "✓ Step"); got != 4 {
		t.Errorf("%d steps done on screen, want 4:\n%s", got, term.screen())
	}
	if strings.Contains(term.screen(), "⠋") || strings.Contains(term.screen(), "running") {
		t.Errorf("a spinner is left on screen:\n%s", term.screen())
	}
}
