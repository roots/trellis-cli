// Package ui draws trellis's output: styles and symbols that suit the
// terminal, text measured in columns, and a Screen whose running steps
// redraw in place on a terminal and print as plain lines anywhere else.
//
// It knows nothing about Trellis: commands decide what to say, ui decides
// how it looks.
package ui

import (
	"strconv"
	"strings"
)

// Caps is what a stream can show.
type Caps struct {
	Color   bool // ANSI colors, bold and dim
	Unicode bool // ✓ ✗ → … and the braille spinner; ASCII otherwise
	Links   bool // OSC 8 hyperlinks
}

// DetectCaps decides what a stream can show from whether it's a terminal
// and the environment: NO_COLOR, FORCE_COLOR, TERM, the locale, and the
// terminal's own variables for links.
func DetectCaps(tty bool, getenv func(string) string) Caps {
	term := getenv("TERM")
	dumb := term == "dumb"
	// GitHub Actions' log viewer shows colors, though it isn't a terminal.
	colorful := tty && !dumb || getenv("GITHUB_ACTIONS") == "true" || getenv("FORCE_COLOR") != ""
	c := Caps{
		Color:   colorful && getenv("NO_COLOR") == "",
		Unicode: !dumb && term != "linux" && utf8Locale(getenv),
	}
	c.Links = tty && c.Color && hyperlinks(getenv)
	return c
}

// utf8Locale reports whether the locale's character set is UTF-8. Without
// a locale (macOS's terminals often set none), it is assumed.
func utf8Locale(getenv func(string) string) bool {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := strings.ToLower(getenv(k)); v != "" {
			return strings.Contains(v, "utf-8") || strings.Contains(v, "utf8")
		}
	}
	return true
}

// hyperlinks reports a terminal known to show OSC 8 links. Others are
// assumed not to: a few print the sequence instead of ignoring it.
func hyperlinks(getenv func(string) string) bool {
	if getenv("TMUX") != "" || getenv("STY") != "" {
		return false // multiplexers pass them on only when configured to
	}
	switch getenv("TERM_PROGRAM") {
	case "iTerm.app", "WezTerm", "vscode", "ghostty", "Hyper", "Tabby", "rio":
		return true
	}
	if getenv("KITTY_WINDOW_ID") != "" || getenv("WT_SESSION") != "" || getenv("KONSOLE_VERSION") != "" ||
		getenv("REX_BLOCK") != "" {
		return true
	}
	if v, err := strconv.Atoi(getenv("VTE_VERSION")); err == nil && v >= 5000 {
		return true
	}
	term := getenv("TERM")
	for _, t := range []string{"kitty", "ghostty", "wezterm", "foot", "alacritty"} {
		if strings.Contains(term, t) {
			return true
		}
	}
	return false
}
