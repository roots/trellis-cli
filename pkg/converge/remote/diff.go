package remote

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/pkg/converge/engine"
)

// maxDiffCells bounds the LCS table (lines of old × lines of new, after
// trimming the common prefix and suffix). Config files are far below it.
const maxDiffCells = 4_000_000

type diffLine struct {
	op   byte // ' ', '-' or '+'
	text string
}

// lineDiff returns a unified diff of a → b with ctx lines of context
// around each change, as hunks of lines starting with "@@", " ", "-" or
// "+". It returns nil if a and b are equal, and ok=false if they're too
// large to diff.
func lineDiff(a, b string, ctx int) (out []string, ok bool) {
	if a == b {
		return nil, true
	}
	x, y := splitLines(a), splitLines(b)

	// Common prefix and suffix need no table.
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}
	xm, ym := x[pre:len(x)-suf], y[pre:len(y)-suf]
	if len(xm)*len(ym) > maxDiffCells {
		return nil, false
	}

	var lines []diffLine
	for _, l := range x[:pre] {
		lines = append(lines, diffLine{' ', l})
	}
	lines = append(lines, lcsDiff(xm, ym)...)
	for _, l := range x[len(x)-suf:] {
		lines = append(lines, diffLine{' ', l})
	}
	return hunks(lines, ctx), true
}

// noEOL marks a last line without a newline, so it differs from the same
// line with one; hunks prints it like diff -u does.
const noEOL = "\x00"

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	if !strings.HasSuffix(s, "\n") {
		lines[len(lines)-1] += noEOL
	}
	return lines
}

// lcsDiff diffs x and y through their longest common subsequence.
func lcsDiff(x, y []string) []diffLine {
	n, m := len(x), len(y)
	// t[i][j] is the LCS length of x[i:] and y[j:].
	t := make([][]int32, n+1)
	for i := range t {
		t[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				t[i][j] = t[i+1][j+1] + 1
			} else {
				t[i][j] = max(t[i+1][j], t[i][j+1])
			}
		}
	}
	var out []diffLine
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case x[i] == y[j]:
			out = append(out, diffLine{' ', x[i]})
			i++
			j++
		case t[i+1][j] >= t[i][j+1]:
			out = append(out, diffLine{'-', x[i]})
			i++
		default:
			out = append(out, diffLine{'+', y[j]})
			j++
		}
	}
	for ; i < n; i++ {
		out = append(out, diffLine{'-', x[i]})
	}
	for ; j < m; j++ {
		out = append(out, diffLine{'+', y[j]})
	}
	return out
}

// hunks keeps changed lines and ctx lines of context around them, with a
// "@@ -a,b +c,d @@" header per hunk.
func hunks(lines []diffLine, ctx int) []string {
	keep := make([]bool, len(lines))
	for i, l := range lines {
		if l.op == ' ' {
			continue
		}
		for k := max(0, i-ctx); k <= min(len(lines)-1, i+ctx); k++ {
			keep[k] = true
		}
	}
	var out []string
	oldLine, newLine := 1, 1 // line numbers at lines[i]
	for i := 0; i < len(lines); {
		if !keep[i] {
			oldLine, newLine = advance(lines[i], oldLine, newLine)
			i++
			continue
		}
		start := i
		oldStart, newStart := oldLine, newLine
		var body []string
		for i < len(lines) && keep[i] {
			if text, ok := strings.CutSuffix(lines[i].text, noEOL); ok {
				body = append(body, string(lines[i].op)+text, `\ No newline at end of file`)
			} else {
				body = append(body, string(lines[i].op)+lines[i].text)
			}
			oldLine, newLine = advance(lines[i], oldLine, newLine)
			i++
		}
		oldCount, newCount := 0, 0
		for _, l := range lines[start:i] {
			if l.op != '+' {
				oldCount++
			}
			if l.op != '-' {
				newCount++
			}
		}
		out = append(out, fmt.Sprintf("@@ -%s +%s @@", span(oldStart, oldCount), span(newStart, newCount)))
		out = append(out, body...)
	}
	return out
}

func advance(l diffLine, oldLine, newLine int) (int, int) {
	if l.op != '+' {
		oldLine++
	}
	if l.op != '-' {
		newLine++
	}
	return oldLine, newLine
}

// span formats a hunk range like diff -u: "3,4", "3" for one line, and
// "2,0" (the line before) for none.
func span(start, count int) string {
	switch count {
	case 0:
		return fmt.Sprintf("%d,0", start-1)
	case 1:
		return fmt.Sprint(start)
	}
	return fmt.Sprintf("%d,%d", start, count)
}

// maxDiffs is how many distinct file diffs a plan shows (all with -v).
const maxDiffs = 5

// writeFileDiffs explains each file update: a diff from what the server
// has now for content changes, or the mode and owner changes. Files whose
// current content the agent didn't send (secrets, private files) are
// listed without one. Identical diffs (a template change across sites) are
// shown once. Each entry is followed by a blank line.
func writeFileDiffs(w io.Writer, p *engine.Plan, st style, all bool) {
	type entry struct {
		paths []string
		note  string   // instead of a diff
		diff  []string // hunk lines
	}
	var entries []*entry
	byDiff := map[string]*entry{}
	for _, a := range p.Actions {
		f := a.Resource.File
		if a.Op != engine.OpUpdate || f == nil || f.Absent {
			continue
		}
		var other []string // mode and owner changes
		for _, r := range a.Reasons {
			if r != "content" {
				other = append(other, r)
			}
		}
		e := &entry{paths: []string{f.Path}, note: strings.Join(other, ", ")}
		if slices.Contains(a.Reasons, "content") {
			switch {
			case a.Current != nil:
				if lines, ok := lineDiff(*a.Current, f.Content, 2); ok {
					e.diff = lines
				} else {
					e.note = join(e.note, "content changed (too large to diff)")
				}
			case f.Sensitive:
				e.note = join(e.note, "content changed (contains secrets, not shown)")
			case f.Mode&0o004 == 0:
				e.note = join(e.note, "content changed (not world-readable, not shown)")
			default:
				e.note = join(e.note, "content changed (not shown)")
			}
		}
		if e.diff != nil {
			// The same lines removed and added, wherever they are in the
			// file: the first file's diff is the one shown.
			key := e.note
			for _, l := range e.diff {
				if l[0] == '-' || l[0] == '+' || l[0] == '\\' {
					key += "\n" + l
				}
			}
			if same := byDiff[key]; same != nil {
				same.paths = append(same.paths, f.Path)
				continue
			}
			byDiff[key] = e
		}
		entries = append(entries, e)
	}

	shown := 0
	for i, e := range entries {
		if !all && shown == maxDiffs {
			rest := 0
			for _, e := range entries[i:] {
				rest += len(e.paths)
			}
			fmt.Fprintf(w, "  %s\n\n", st.dim(fmt.Sprintf("…and %s (-v shows all)", plural(rest, "more file"))))
			return
		}
		shown++
		head := st.bold(e.paths[0])
		if len(e.paths) > 1 {
			head += st.dim(fmt.Sprintf(" and %s with the same change", plural(len(e.paths)-1, "other file")))
		}
		if e.note != "" {
			head += "  " + st.dim(e.note)
		}
		fmt.Fprintf(w, "  %s\n", head)
		for _, l := range e.diff {
			l = visible(l)
			switch l[0] {
			case '@', '\\':
				l = st.cyan(l)
			case '-':
				l = st.red(l)
			case '+':
				l = st.green(l)
			}
			fmt.Fprintf(w, "    %s\n", l)
		}
		_, _ = fmt.Fprintln(w)
	}
}

// visible shows control characters from server files (other than tabs)
// instead of sending them to the terminal: "\r" is ^M, ESC is ^[. Bidi
// overrides and line separators, which could make a line read differently
// than it is, show as \u escapes.
func visible(s string) string {
	if !strings.ContainsFunc(s, isControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t' || !isControl(r):
			b.WriteRune(r)
		case r < 0x20:
			b.WriteString("^" + string(rune(r+'@')))
		case r == 0x7f:
			b.WriteString("^?")
		default:
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String()
}

func isControl(r rune) bool {
	return r < 0x20 || (r >= 0x7f && r < 0xa0) ||
		(r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x2028 || r == 0x2029
}
