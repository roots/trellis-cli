package ui

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Options configures a Screen.
type Options struct {
	Out, Err io.Writer
	// OutCaps and ErrCaps are what each stream can show.
	OutCaps, ErrCaps Caps
	// OutTTY reports that Out is a terminal, which the live area on Err
	// shares: writing to Out clears the live area first.
	OutTTY bool
	// Live redraws running steps in place at the bottom of Err, which must
	// be a terminal. Otherwise steps print as plain lines when they end.
	Live bool
	// GitHubActions wraps each step's details in a collapsible log group,
	// and reports failures as error annotations.
	GitHubActions bool
	// Width is the terminal's width in columns (nil, or 0: 80).
	Width func() int
	// Now is the clock (nil: time.Now).
	Now func() time.Time
	// Tick is how often running steps redraw (0: 100ms; negative: never,
	// for tests that redraw by hand).
	Tick time.Duration
	// Working is told what the command is doing whenever a step starts.
	Working func(string)
}

// Screen is where a command's output goes: results to Out, progress to Err.
// On a terminal, running steps stay at the bottom of Err and redraw in
// place (the live area); everything else prints above them. Its methods are
// safe to call from several goroutines.
type Screen struct {
	o Options
	// OutTheme and ErrTheme style text for each stream.
	OutTheme, ErrTheme Theme
	// Verbose shows steps' details as they happen.
	Verbose bool

	mu      sync.Mutex
	steps   []*Step // running, in the live area
	started int     // steps started, ever
	drawn   []int   // the live area's lines, by width when drawn
	frame   int
	partial bool // Err's cursor is mid-line, after a prompt: don't draw
	paused  int
	ticker  chan struct{}
	log     *Log
}

// NewScreen makes a Screen.
func NewScreen(o Options) *Screen {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.Err == nil {
		o.Err = io.Discard
	}
	return &Screen{o: o, OutTheme: Theme{o.OutCaps}, ErrTheme: Theme{o.ErrCaps}}
}

// Started reports whether any step has started: whether there's been
// work worth a log.
func (s *Screen) Started() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started > 0
}

// Live reports whether running steps redraw in place.
func (s *Screen) Live() bool { return s.o.Live }

// SetLog makes everything printed, and steps' details, go to l too.
func (s *Screen) SetLog(l *Log) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = l
}

// Log is the run's log, nil when there's none.
func (s *Screen) Log() *Log {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.log
}

// Stdout and Stderr write to Out and Err above the live area. A write that
// doesn't end a line (a prompt) leaves the live area hidden until one does.
func (s *Screen) Stdout() io.Writer { return lineWriter{s, false} }
func (s *Screen) Stderr() io.Writer { return lineWriter{s, true} }

type lineWriter struct {
	s   *Screen
	err bool
}

func (w lineWriter) Write(p []byte) (int, error) {
	s := w.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logText(string(p))
	return s.above(w.err, string(p), true)
}

// Raw writes a sequence that takes no room (a status report) to Err,
// without disturbing the live area.
func (s *Screen) Raw(seq string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = io.WriteString(s.o.Err, seq)
}

// Pause hides the live area while something else uses the terminal: a
// prompt, or a program that may ask for a password. Calling what it returns
// shows it again.
func (s *Screen) Pause() (resume func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused++
	s.o.Err.Write([]byte(s.clearSeq())) //nolint:errcheck
	s.drawn = nil
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.paused--
			s.partial = false
			s.redraw()
		})
	}
}

// Close stops redrawing. Steps still running end as stopped.
func (s *Screen) Close() {
	s.mu.Lock()
	if s.ticker != nil {
		close(s.ticker)
		s.ticker = nil
	}
	steps := s.steps
	s.mu.Unlock()
	for _, st := range steps {
		st.end(s.ErrTheme.Fail(), "stopped "+s.ErrTheme.Dim(s.ErrTheme.Dot()+" "+st.text), nil, false)
	}
}

// cols is the terminal's width.
func (s *Screen) cols() int {
	if s.o.Width != nil {
		if w := s.o.Width(); w > 0 {
			return w
		}
	}
	return 80
}

// layout is the width step lines are laid out in: the terminal's, short of
// its last column (some terminals wrap there), and no wider than 80.
func (s *Screen) layout() int { return min(s.cols()-1, 80) }

// clearSeq moves to the top of the live area and clears it and below. Lines
// a narrower terminal has wrapped take more rows.
func (s *Screen) clearSeq() string {
	if len(s.drawn) == 0 {
		return ""
	}
	cols, rows := s.cols(), 0
	for _, w := range s.drawn {
		rows += max(1, (w+cols-1)/cols)
	}
	return fmt.Sprintf("\x1b[%dA\r\x1b[J", rows)
}

func (s *Screen) liveSeq() (string, []int) {
	if !s.o.Live || s.paused > 0 || s.partial || len(s.steps) == 0 {
		return "", nil
	}
	var b strings.Builder
	var widths []int
	now := s.o.Now()
	for _, st := range s.steps {
		elapsed := ""
		if d := now.Sub(st.start); d >= 2*time.Second {
			elapsed = Duration(d.Truncate(time.Second))
		}
		line := s.stepLine(s.ErrTheme.Spinner(s.frame), st.label, st.text, elapsed)
		b.WriteString(line + "\n")
		widths = append(widths, Width(line))
	}
	return b.String(), widths
}

// redraw replaces the live area, in one write so it doesn't flicker.
func (s *Screen) redraw() {
	if !s.o.Live {
		return
	}
	live, widths := s.liveSeq()
	seq := s.clearSeq() + live
	s.drawn = widths
	if seq != "" {
		_, _ = io.WriteString(s.o.Err, seq)
	}
}

// above writes text to Err or Out, above the live area.
func (s *Screen) above(err bool, text string, partialOK bool) (int, error) {
	clear := len(s.drawn) > 0 && (err || s.o.OutTTY)
	var n int
	var werr error
	if err {
		seq := ""
		if clear {
			seq = s.clearSeq()
			s.drawn = nil
		}
		s.partial = partialOK && !strings.HasSuffix(text, "\n") && text != ""
		live, widths := s.liveSeq()
		_, werr = io.WriteString(s.o.Err, seq+text+live)
		s.drawn = widths
		n = len(text)
	} else {
		if clear {
			_, _ = io.WriteString(s.o.Err, s.clearSeq())
			s.drawn = nil
		}
		n, werr = io.WriteString(s.o.Out, text)
		s.redraw()
	}
	return n, werr
}

// stepLine lays out a step: its symbol, label, text, and right-aligned
// time, cut to fit.
func (s *Screen) stepLine(sym, label, text, right string) string {
	t := s.ErrTheme
	width := s.layout()
	left := "  " + sym + " " + t.Bold(Pad(label, 11)) + " "
	avail := width - Width(left)
	if right != "" {
		avail -= Width(right) + 2
	}
	if s.o.Live {
		text = truncate(text, max(avail, 1), t.Ellipsis()) // logs aren't as wide as a terminal
	}
	line := left + text
	if right != "" {
		// Plain lines aren't cut, so a long one keeps two spaces before it.
		line = Pad(line, max(width-Width(right), Width(line)+2)) + t.Dim(right)
	}
	return strings.TrimRight(line, " ")
}

func (s *Screen) startTicker() {
	if !s.o.Live || s.ticker != nil || s.o.Tick < 0 {
		return
	}
	every := s.o.Tick
	if every == 0 {
		every = 100 * time.Millisecond
	}
	stop := make(chan struct{})
	s.ticker = stop
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				s.Tick()
			}
		}
	}()
}

// Tick advances the spinner and redraws.
func (s *Screen) Tick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.steps) > 0 && s.paused == 0 && !s.partial {
		s.frame++
		s.redraw()
	}
}

// Step is something a command does that takes a while.
type Step struct {
	s           *Screen
	label, text string
	start       time.Time
	ended       bool
}

// Start begins a step: label names it (one word, as "Server"), text says
// what it's doing.
func (s *Screen) Start(label, text string) *Step {
	s.mu.Lock()
	st := &Step{s: s, label: label, text: text, start: s.o.Now()}
	s.steps = append(s.steps, st)
	s.started++
	s.logf("%s: %s", label, Strip(text))
	if s.o.GitHubActions && !s.o.Live {
		_, _ = io.WriteString(s.o.Err, "::group::"+label+" "+oneLine(Strip(text))+"\n")
	}
	s.startTicker()
	s.redraw()
	s.mu.Unlock()
	if s.o.Working != nil {
		s.o.Working(Strip(label + ": " + text))
	}
	return st
}

// Update changes what the step says it's doing. It shows at the next
// redraw.
func (st *Step) Update(text string) {
	st.s.mu.Lock()
	defer st.s.mu.Unlock()
	if !st.ended {
		st.text = text
	}
}

// Say changes what the step says it's doing, and tells the terminal's
// status too: for news (the server's next step), not for counters.
func (st *Step) Say(text string) {
	st.Update(text)
	if w := st.s.o.Working; w != nil {
		w(Strip(st.label + ": " + text))
	}
}

// Detail records a line of the step's own output: always in the log; on
// screen with Verbose, and in GitHub Actions' log group.
func (st *Step) Detail(line string) {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logf("  %s", Strip(line))
	if s.Verbose || s.o.GitHubActions && !s.o.Live {
		s.above(true, "      "+s.ErrTheme.Dim(Strip(line))+"\n", false)
	}
}

// Done ends the step: text says what it did.
func (st *Step) Done(text string) { st.end(st.s.ErrTheme.OK(), text, nil, false) }

// Warn ends the step, done but with something to look at.
func (st *Step) Warn(text string) { st.end(st.s.ErrTheme.Warn(), text, nil, false) }

// Fail ends the step as failed: text says what failed, and details are the
// lines that show why (a program's last lines).
func (st *Step) Fail(text string, details ...string) {
	st.end(st.s.ErrTheme.Fail(), st.s.ErrTheme.Red(text), details, true)
}

func (st *Step) end(sym, text string, details []string, failed bool) {
	s := st.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.ended {
		return
	}
	st.ended = true
	for i, x := range s.steps {
		if x == st {
			s.steps = append(s.steps[:i:i], s.steps[i+1:]...)
			break
		}
	}
	took := ""
	if d := s.o.Now().Sub(st.start); d >= 500*time.Millisecond {
		took = Duration(d)
	}
	var b strings.Builder
	if s.o.GitHubActions && !s.o.Live {
		b.WriteString("::endgroup::\n")
	}
	b.WriteString(s.stepLine(sym, st.label, text, took) + "\n")
	for _, d := range details {
		d = Strip(d)
		if s.o.Live {
			d = truncate(d, max(s.layout()-6, 20), s.ErrTheme.Ellipsis())
		}
		b.WriteString("      " + s.ErrTheme.Dim(d) + "\n")
	}
	if failed && s.o.GitHubActions {
		b.WriteString("::error title=" + oneLine(st.label) + "::" + oneLine(Strip(text)) + "\n")
	}
	s.logf("%s: %s %s", st.label, Strip(sym), Strip(text))
	for _, d := range details {
		s.logf("  %s", Strip(d))
	}
	s.above(true, b.String(), false)
}

// oneLine makes s safe for a GitHub Actions command: one line.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.ReplaceAll(s, "%", "%25")
}

func (s *Screen) logf(format string, args ...any) {
	if s.log != nil {
		s.log.Printf(format, args...)
	}
}

// logText logs what's written to Out or Err, line by line.
func (s *Screen) logText(text string) {
	if s.log == nil {
		return
	}
	for _, l := range strings.Split(strings.TrimRight(Strip(text), "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			s.log.Printf("%s", l)
		}
	}
}

// truncate is Truncate with the theme's ellipsis, which may be wider
// than "…".
func truncate(s string, width int, ellipsis string) string {
	if ellipsis == "…" || Width(s) <= width {
		return Truncate(s, width)
	}
	t := Truncate(s, max(width-(Width(ellipsis)-1), 1))
	return strings.Replace(t, "…", ellipsis, 1)
}
