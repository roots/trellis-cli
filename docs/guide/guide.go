// Package guide is Trellis's docs, embedded so that `trellis docs` prints
// the ones for the installed version. agents.md is also the AGENTS.md
// that new and init write.
package guide

import (
	"embed"
	"strings"
)

//go:embed *.md
var files embed.FS

// Topic is one page of the docs.
type Topic struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

// topics are the pages, in the order they're listed, with what each is
// for. Every page has one (a test checks).
var topics = []struct{ name, summary string }{
	{"concepts", "How Trellis works: compiling, converging, systemd, releases, secrets"},
	{"customizing", "Your own files, packages, services and commands on servers"},
	{"servers", "What a server needs, its first apply, reboots, replacing one"},
	{"agents", "For coding agents: the AGENTS.md that new and init write"},
}

// Topics lists the pages.
func Topics() []Topic {
	out := make([]Topic, 0, len(topics))
	for _, t := range topics {
		page, _ := Page(t.name)
		out = append(out, Topic{Name: t.name, Title: title(page), Summary: t.summary})
	}
	return out
}

// Page returns a page's Markdown.
func Page(name string) (string, bool) {
	b, err := files.ReadFile(name + ".md")
	if err != nil {
		return "", false
	}
	return string(b), true
}

// AgentsMD is what new and init write as a project's AGENTS.md.
func AgentsMD() []byte {
	page, _ := Page("agents")
	return []byte(page)
}

// title is a page's first heading.
func title(page string) string {
	first, _, _ := strings.Cut(page, "\n")
	return strings.TrimPrefix(first, "# ")
}
