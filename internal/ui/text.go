package ui

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/rivo/uniseg"
)

// escapes are the terminal sequences text may carry: CSI (colors) and OSC
// (links, status), which take no columns.
var escapes = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")

// Strip removes terminal sequences from s.
func Strip(s string) string { return escapes.ReplaceAllString(s, "") }

// Width is how many columns s takes, by grapheme cluster: wide CJK
// characters and emoji take two.
func Width(s string) int { return uniseg.StringWidth(Strip(s)) }

// Truncate cuts s to at most width columns, ending it with … when it cuts.
// Terminal sequences are kept, and closed if it cuts inside one's span.
func Truncate(s string, width int) string {
	if Width(s) <= width {
		return s
	}
	if width <= 0 {
		return ""
	}
	var b strings.Builder
	cols, styled, linked := 0, false, false
	rest := s
	for rest != "" {
		if loc := escapes.FindStringIndex(rest); loc != nil && loc[0] == 0 {
			seq := rest[:loc[1]]
			b.WriteString(seq)
			if strings.HasPrefix(seq, "\x1b]8;;") {
				linked = seq != "\x1b]8;;\x1b\\"
			} else if strings.HasPrefix(seq, "\x1b[") {
				styled = seq != "\x1b[0m"
			}
			rest = rest[loc[1]:]
			continue
		}
		cluster, next, w, _ := uniseg.FirstGraphemeClusterInString(rest, -1)
		if cols+w > width-1 {
			break
		}
		b.WriteString(cluster)
		cols += w
		rest = next
	}
	b.WriteString("…")
	if linked {
		b.WriteString("\x1b]8;;\x1b\\")
	}
	if styled {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

// Pad fills s with spaces to width columns.
func Pad(s string, width int) string {
	if n := width - Width(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}

// Wrap breaks prose into lines of at most width columns, between words.
// A word wider than width gets a line of its own.
func Wrap(s string, width int) []string {
	var lines []string
	for _, para := range strings.Split(s, "\n") {
		cur, cols := "", 0
		for _, word := range strings.Fields(para) {
			w := Width(word)
			if cur != "" && cols+1+w > width {
				lines = append(lines, cur)
				cur, cols = "", 0
			}
			if cur != "" {
				cur += " "
				cols++
			}
			cur += word
			cols += w
		}
		lines = append(lines, cur)
	}
	return lines
}

// Duration is how long something took, as people say it: 0.4s, 8.2s,
// 41s, 1m 31s.
func Duration(d time.Duration) string {
	switch {
	case d < 10*time.Second:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
	case d < time.Hour:
		d = d.Round(time.Second)
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	d = d.Round(time.Minute)
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}

// Size is a number of bytes for people: 412 KB, 9.8 MB, 1.2 GB.
func Size(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%d KB", (n+999)/1000)
}
