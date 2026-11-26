package remote

import (
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/roots/trellis-cli/pkg/converge/engine"
	"github.com/roots/trellis-cli/pkg/converge/manifest"
)

// stages are how a plan and an apply are grouped for display, in display
// order. Keys are the engine's stage names (see engine.OpStage). Services
// come before databases because a fresh server starts its daemons first.
var stages = []struct{ key, label string }{
	{"repos", "Repositories"},
	{"packages", "Packages"},
	{"identity", "Users"},
	{"files", "Files"},
	{"certs", "Certificates"},
	{"services", "Services"},
	{"data", "Databases"},
	{"exec", "Commands"},
	{"prune", "Cleanup"},
}

const labelWidth = 14

func stageOf(a engine.Action) string {
	if a.Op == engine.OpPrune {
		return "prune"
	}
	return a.Resource.Phase.String()
}

func stageLabel(key string) string {
	for _, s := range stages {
		if s.key == key {
			return s.label
		}
	}
	return key
}

// stageView is one stage of a run: what the plan says it will do, and how
// far applying it has got.
type stageView struct {
	key, label string
	actions    []engine.Action
	extra      []string // units started or reloaded, certs issued: work the plan doesn't list
	download   string   // e.g. "65.1 MB", from the package prefetch
	// What applying did, counted from events: services started,
	// restarted, reloaded or otherwise updated, and files a package
	// install created that had to go (the plan couldn't list them).
	started, restarted, reloaded, updated, removed int
	state                                          stageState
	elapsed                                        time.Duration
	since                                          time.Time
	activity                                       string // what it's doing right now
	printed                                        bool   // without a terminal: its line was printed
}

type stageState int

const (
	pending stageState = iota
	running
	done
	failed
)

// planStages groups p's actions into stages, in display order.
func planStages(p *engine.Plan) []*stageView {
	byKey := map[string]*stageView{}
	for _, a := range p.Actions {
		k := stageOf(a)
		if byKey[k] == nil {
			byKey[k] = &stageView{key: k, label: stageLabel(k)}
		}
		byKey[k].actions = append(byKey[k].actions, a)
	}
	var out []*stageView
	for _, s := range stages {
		if v := byKey[s.key]; v != nil {
			out = append(out, v)
		}
	}
	return out
}

// summary describes the stage's work, in the future tense for a plan and
// the past tense once applied.
func (v *stageView) summary(past bool) string {
	names := v.names()
	switch v.key {
	case "identity":
		if users := v.users(); len(users) > 0 {
			return list(users)
		}
	case "services":
		if past && v.started+v.restarted+v.reloaded+v.updated > 0 {
			return join(v.serviceCounts(), list(names))
		}
	case "repos":
		if sources := v.sources(); len(sources) > 0 && v.onlyCreates() {
			return join(count(len(sources), "to add", "added", past), list(sources), list(v.commands()))
		}
	case "packages":
		if past && v.download != "" {
			return join(v.counts(past), v.download+" downloaded")
		}
	}
	return join(v.counts(past), list(names))
}

// serviceCounts says what applying did to services, e.g. "4 started, 2 reloaded".
func (v *stageView) serviceCounts() string {
	var parts []string
	for _, c := range []struct {
		n    int
		word string
	}{{v.started, "started"}, {v.restarted, "restarted"}, {v.reloaded, "reloaded"}, {v.updated, "updated"}} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, c.word))
		}
	}
	return strings.Join(parts, ", ")
}

// onlyCreates reports whether the stage only creates things (commands
// aside): a fresh server.
func (v *stageView) onlyCreates() bool {
	for _, a := range v.actions {
		if a.Op != engine.OpCreate && a.Resource.Kind != manifest.KindExec {
			return false
		}
	}
	return true
}

func (v *stageView) commands() []string {
	var out []string
	for _, a := range v.actions {
		if a.Resource.Kind == manifest.KindExec {
			out = append(out, a.Resource.Name)
		}
	}
	return out
}

// sources are the apt repositories the stage configures.
func (v *stageView) sources() []string {
	var out []string
	for _, a := range v.actions {
		if f := a.Resource.File; f != nil && path.Dir(f.Path) == "/etc/apt/sources.list.d" {
			out = append(out, strings.TrimSuffix(strings.TrimPrefix(path.Base(f.Path), "trellis-"), ".sources"))
		}
	}
	return out
}

// users are the accounts the stage's sysusers.d files declare.
func (v *stageView) users() []string {
	var out []string
	for _, a := range v.actions {
		f := a.Resource.File
		if f == nil || f.Sensitive || path.Dir(f.Path) != "/etc/sysusers.d" {
			continue
		}
		for _, line := range strings.Split(f.Content, "\n") {
			if fields := strings.Fields(line); len(fields) > 1 && strings.HasPrefix(fields[0], "u") {
				out = append(out, fields[1])
			}
		}
	}
	return out
}

// counts summarizes the planned actions by operation, e.g. "26 to create, 2 to update".
func (v *stageView) counts(past bool) string {
	const opStart engine.Op = "start" // a service update that starts the unit
	n := map[engine.Op]int{}
	for _, a := range v.actions {
		if a.Op == engine.OpUpdate && a.Resource.Kind == manifest.KindService && slices.Contains(a.Reasons, "start") {
			n[opStart]++
			continue
		}
		n[a.Op]++
	}
	n[engine.OpRemove] += v.removed
	create := [2]string{"to create", "created"}
	if v.key == "packages" {
		create = [2]string{"to install", "installed"}
	}
	var parts []string
	for _, op := range []struct {
		op    engine.Op
		words [2]string
	}{
		{engine.OpCreate, create},
		{opStart, [2]string{"to start", "started"}},
		{engine.OpUpdate, [2]string{"to update", "updated"}},
		{engine.OpRemove, [2]string{"to remove", "removed"}},
		{engine.OpRun, [2]string{"to run", "ran"}},
		{engine.OpPrune, [2]string{"to remove", "removed"}},
	} {
		if n[op.op] > 0 {
			parts = append(parts, count(n[op.op], op.words[0], op.words[1], past))
		}
	}
	return strings.Join(parts, ", ")
}

// names lists what the stage touches, where a name says more than a count:
// repositories, packages, certificates, services, databases and commands.
// Files and users are left out: a count says enough.
func (v *stageView) names() []string {
	var out []string
	add := func(s string) {
		for _, have := range out {
			if have == s {
				return
			}
		}
		out = append(out, s)
	}
	for _, s := range v.sources() {
		add(s)
	}
	for _, a := range v.actions {
		r := &a.Resource
		switch {
		case r.Kind == manifest.KindExec, // commands run in several stages
			v.key == "packages" && r.Kind == manifest.KindPackage,
			v.key == "certs" && r.Kind == manifest.KindCert:
			add(r.Name)
		case v.key == "data" && r.Kind == manifest.KindDatabase:
			add(path.Base(r.Name)) // external databases are named server/name
		case v.key == "services" && r.Kind == manifest.KindService:
			add(unitName(r.Service.Unit))
		}
	}
	for _, s := range v.extra {
		add(s)
	}
	return out
}

func count(n int, future, past string, isPast bool) string {
	if isPast {
		return fmt.Sprintf("%d %s", n, past)
	}
	return fmt.Sprintf("%d %s", n, future)
}

// list shows up to three names, then how many more there are.
func list(names []string) string {
	const show = 3
	if len(names) <= show+1 {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:show], ", ") + fmt.Sprintf(" +%d", len(names)-show)
}

func join(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, " · ")
}

func unitName(unit string) string { return strings.TrimSuffix(unit, ".service") }

var downloadSize = regexp.MustCompile(`\(([\d.]+ [KMG]B)\)`)

// activity describes an apply event as something in progress.
func activity(e engine.Event) string {
	target := e.Target
	if i := strings.IndexByte(target, '\n'); i >= 0 {
		target = target[:i]
	}
	switch e.Op {
	case "fetch":
		return "downloading " + target
	case "install":
		return fmt.Sprintf("installing %d packages", len(strings.Fields(target)))
	case "start":
		return "starting " + unitName(target)
	case "notify":
		if e.Message == string(manifest.Restart) {
			return "restarting " + unitName(target)
		}
		return "reloading " + unitName(target)
	case "issue":
		return "requesting a certificate for " + target
	case "run":
		if name, _, ok := strings.Cut(target, ": "); ok {
			return "running " + name
		}
		return "running " + target
	case "rollback":
		return "restoring " + target
	}
	verb := map[string]string{"create": "creating", "update": "updating", "remove": "removing", "prune": "removing"}[e.Op]
	if verb == "" {
		verb = e.Op
	}
	if fields := strings.Fields(target); len(fields) > 0 {
		return verb + " " + fields[0]
	}
	return verb
}

// progress shows an apply as it happens: one line per stage, redrawn in
// place on a terminal (live). Otherwise the stages are printed once the run
// ends, since the engine can come back to a stage (services start before
// databases are created and reload at the end). Verbose also prints every
// event as it happens.
type progress struct {
	mu      sync.Mutex
	w       io.Writer
	live    bool
	verbose bool
	style   style
	now     func() time.Time
	width   func() int // terminal columns; 0 if unknown

	lines []*stageView
	cur   *stageView
	drawn int // lines of the live block on screen
	frame int
	stop  chan struct{}
	ended chan struct{}
}

func newProgress(w io.Writer, p *engine.Plan, live, verbose bool, st style, now func() time.Time, width func() int) *progress {
	if width == nil {
		width = func() int { return 0 }
	}
	pr := &progress{w: w, live: live && !verbose, verbose: verbose, style: st, now: now, width: width, lines: planStages(p)}
	if pr.live {
		_, _ = io.WriteString(w, "\x1b[?25l") // hide the cursor while redrawing
		pr.redraw()
	}
	return pr
}

// animate redraws the live block on a timer, so the spinner and the
// running stage's time keep moving while a long step (apt) is quiet.
func (pr *progress) animate(every time.Duration) {
	if !pr.live {
		return
	}
	pr.stop, pr.ended = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(pr.ended)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-pr.stop:
				return
			case <-t.C:
				pr.mu.Lock()
				pr.frame++
				pr.redraw()
				pr.mu.Unlock()
			}
		}
	}()
}

func (pr *progress) stage(key string) *stageView {
	for _, v := range pr.lines {
		if v.key == key {
			return v
		}
	}
	// Work the plan doesn't list (e.g. starting daemons a package
	// install deferred) gets its line in display order.
	v := &stageView{key: key, label: stageLabel(key)}
	order := func(k string) int {
		for i, s := range stages {
			if s.key == k {
				return i
			}
		}
		return len(stages)
	}
	i := 0
	for i < len(pr.lines) && order(pr.lines[i].key) <= order(key) {
		i++
	}
	pr.lines = append(pr.lines[:i], append([]*stageView{v}, pr.lines[i:]...)...)
	return v
}

// close ends the running stage.
func (pr *progress) close(state stageState) {
	v := pr.cur
	if v == nil {
		return
	}
	v.elapsed += pr.now().Sub(v.since)
	v.state = state
	if state != failed {
		v.activity = "" // a failure keeps showing what it was doing
	}
	pr.cur = nil
	if !pr.live && !reopens[v.key] {
		pr.println(pr.line(v, 0))
		v.printed = true
	}
}

// reopens are the stages the engine can come back to later in a run:
// services (daemons start before databases are created, and reload at the
// end) and certificates (Let's Encrypt issues once nginx serves the new
// config). Without a terminal they're printed when the run ends, the
// others as soon as they're done, so long runs aren't silent.
var reopens = map[string]bool{"services": true, "certs": true}

func (pr *progress) event(e engine.Event) {
	// Events arrive on the agent stream's goroutine, where a panic ends the
	// program: don't leave the terminal without a cursor.
	defer func() {
		if r := recover(); r != nil {
			if pr.live {
				_, _ = io.WriteString(pr.w, "\x1b[?25h")
			}
			panic(r)
		}
	}()
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if e.Op == engine.OpStage {
		pr.close(done)
		v := pr.stage(e.Target)
		v.state, v.since = running, pr.now()
		pr.cur = v
		if pr.live {
			pr.redraw()
		}
		return
	}
	if pr.verbose {
		pr.println(pr.style.dim(e.String()))
	}
	if v := pr.cur; v != nil {
		switch e.Op {
		case "fetch":
			if m := downloadSize.FindStringSubmatch(e.Target); m != nil {
				v.download = m[1]
			}
		case "start":
			v.started++
			v.extra = append(v.extra, unitName(e.Target))
		case "notify":
			if e.Message == string(manifest.Restart) {
				v.restarted++
			} else {
				v.reloaded++
			}
			v.extra = append(v.extra, unitName(e.Target))
		case "create", "update":
			if v.key == "services" { // the services phase only holds units
				if strings.Contains(e.Message, "start") {
					v.started++
				} else {
					v.updated++
				}
			}
		case "remove":
			if e.Message == "created by package install" { // not in the plan
				v.removed++
			}
		case "issue":
			v.extra = append(v.extra, e.Target)
		}
		v.activity = activity(e)
	}
	switch e.Op {
	case "rollback", "warn":
		msg := "  " + pr.style.yellow("!") + " " + e.Op + " " + e.Target
		if e.Message != "" {
			msg += " (" + e.Message + ")"
		}
		if !pr.verbose {
			pr.println(msg)
		}
	}
	if pr.live {
		pr.redraw()
	}
}

// finish ends the display: the running stage is done, or failed if err is
// set. Stages the plan listed that never started were already converged
// (e.g. services a package install enabled), unless the run failed.
func (pr *progress) finish(err error) {
	if pr.stop != nil {
		close(pr.stop)
		<-pr.ended
	}
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if err != nil {
		pr.close(failed)
	} else {
		pr.close(done)
		for _, v := range pr.lines {
			if v.state == pending {
				v.state = done
			}
		}
	}
	if pr.live {
		pr.redraw()
		_, _ = io.WriteString(pr.w, "\x1b[?25h")
		return
	}
	for _, v := range pr.lines {
		if v.state != pending && !v.printed {
			pr.println(pr.line(v, 0))
		}
	}
}

// extraChanges counts changes the plan couldn't list (files a package
// install created that had to go).
func (pr *progress) extraChanges() int {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	n := 0
	for _, v := range pr.lines {
		n += v.removed
	}
	return n
}

// println prints a line, above the live block if there is one.
func (pr *progress) println(s string) {
	if pr.live && pr.drawn > 0 {
		fmt.Fprintf(pr.w, "\x1b[%dA\r\x1b[2K%s\n", pr.drawn, s)
		// The block is now one line lower: redraw it from scratch.
		pr.drawn = 0
		pr.redraw()
		return
	}
	_, _ = fmt.Fprintln(pr.w, s)
}

func (pr *progress) redraw() {
	var b strings.Builder
	if pr.drawn > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", pr.drawn)
	}
	width := pr.width()
	for _, v := range pr.lines {
		b.WriteString("\r\x1b[2K")
		b.WriteString(pr.line(v, width))
		b.WriteString("\n")
	}
	pr.drawn = len(pr.lines)
	_, _ = io.WriteString(pr.w, b.String())
}

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const detailWidth = 46

// line renders a stage. Live, given the terminal's width w, it never
// wraps: a wrapped line would throw off the cursor movement that redraws
// the block. Otherwise nothing is cut off.
func (pr *progress) line(v *stageView, w int) string {
	st := pr.style
	const prefix = 4 + labelWidth // "  ✓ " and the label
	const durWidth = 8            // " 12m 05s"; formatDuration is at most 7
	detailMax, showDur := detailWidth, true
	if w > 0 && w-1 <= prefix {
		// Too narrow for the label column: show what fits, unstyled.
		icon := map[stageState]string{pending: "○", running: spinner[pr.frame%len(spinner)], done: "✓", failed: "✗"}[v.state]
		return truncate("  "+icon+" "+v.label, w-1)
	} else if w > 0 {
		room := w - 1 - prefix // leave the last column free
		switch {
		case room >= durWidth+10:
			detailMax = min(detailMax, room-durWidth)
		default:
			detailMax, showDur = max(room, 0), false
		}
	}
	var icon, detail, dur string
	switch v.state {
	case pending:
		return "  " + st.dim("○ "+pad(v.label, labelWidth)+truncate(v.summary(false), detailMax))
	case running:
		icon = st.cyan(spinner[pr.frame%len(spinner)])
		detail = v.activity
		if detail == "" {
			detail = v.summary(false)
		}
		dur = formatDuration(v.elapsed + pr.now().Sub(v.since))
	case done:
		icon = st.green("✓")
		detail = v.summary(true)
		if v.elapsed > 0 {
			dur = formatDuration(v.elapsed)
		}
	case failed:
		icon = st.red("✗")
		detail = v.activity
		dur = formatDuration(v.elapsed)
	}
	if !pr.live {
		return strings.TrimRight(fmt.Sprintf("  %s %s%s  %s", icon, pad(v.label, labelWidth), detail, st.dim(dur)), " ")
	}
	detail = truncate(detail, detailMax)
	if !showDur {
		return fmt.Sprintf("  %s %s%s", icon, pad(v.label, labelWidth), detail)
	}
	return fmt.Sprintf("  %s %s%s %s", icon, pad(v.label, labelWidth), pad(detail, detailMax), st.dim(fmt.Sprintf("%7s", dur)))
}

func pad(s string, n int) string {
	if c := utf8.RuneCountInString(s); c < n {
		return s + strings.Repeat(" ", n-c)
	}
	return s
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

func formatDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Round(time.Millisecond).Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
	}
}

// style colors output when writing to a terminal.
type style bool

func (s style) wrap(code, text string) string {
	if !s || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (s style) bold(t string) string   { return s.wrap("1", t) }
func (s style) dim(t string) string    { return s.wrap("2", t) }
func (s style) red(t string) string    { return s.wrap("31", t) }
func (s style) green(t string) string  { return s.wrap("32", t) }
func (s style) yellow(t string) string { return s.wrap("33", t) }
func (s style) cyan(t string) string   { return s.wrap("36", t) }
