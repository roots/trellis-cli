package ui

import (
	"regexp"
	"strings"
)

// Theme styles text for a stream that has its Caps. Every style is a
// no-op without color, and every symbol has an ASCII stand-in.
type Theme struct{ Caps }

func (t Theme) sgr(code, s string) string {
	if !t.Color || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func (t Theme) Bold(s string) string    { return t.sgr("1", s) }
func (t Theme) Dim(s string) string     { return t.sgr("2", s) }
func (t Theme) Red(s string) string     { return t.sgr("31", s) }
func (t Theme) Green(s string) string   { return t.sgr("32", s) }
func (t Theme) Yellow(s string) string  { return t.sgr("33", s) }
func (t Theme) Blue(s string) string    { return t.sgr("34", s) }
func (t Theme) Magenta(s string) string { return t.sgr("35", s) }
func (t Theme) Cyan(s string) string    { return t.sgr("36", s) }

// Command is something to run or open: a command or a URL.
func (t Theme) Command(s string) string { return t.Cyan(s) }

// Link makes text a link to url where the terminal shows links.
func (t Theme) Link(url, text string) string {
	if !t.Links || url == "" {
		return text
	}
	return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\"
}

func (t Theme) sym(unicode, ascii string) string {
	if t.Unicode {
		return unicode
	}
	return ascii
}

// Symbols. Each is one column wide, except Arrow's and Ellipsis' ASCII.
func (t Theme) OK() string      { return t.Green(t.sym("✓", "v")) }
func (t Theme) Warn() string    { return t.Yellow("!") }
func (t Theme) Fail() string    { return t.Red(t.sym("✗", "x")) }
func (t Theme) Add() string     { return t.Green("+") }
func (t Theme) Change() string  { return t.Yellow("~") }
func (t Theme) Remove() string  { return t.Red("-") }
func (t Theme) Restart() string { return t.Cyan(t.sym("↻", "*")) }
func (t Theme) Pending() string { return t.Dim(t.sym("·", "-")) }
func (t Theme) Arrow() string   { return t.sym("→", "->") }
func (t Theme) Dot() string     { return t.sym("·", "-") }
func (t Theme) Ellipsis() string {
	return t.sym("…", "...")
}

// Spinner is the spinner's frame i.
func (t Theme) Spinner(i int) string {
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	if !t.Unicode {
		frames = []string{"|", "/", "-", "\\"}
	}
	return t.Yellow(frames[i%len(frames)])
}

var codeSpan = regexp.MustCompile("`([^`\n]+)`")

// Inline styles `code` spans in prose as commands. Without color, the
// backticks stay: they're how plain text marks a command.
func (t Theme) Inline(s string) string {
	if !t.Color || !strings.Contains(s, "`") {
		return s
	}
	return codeSpan.ReplaceAllStringFunc(s, func(m string) string { return t.Command(m[1 : len(m)-1]) })
}
