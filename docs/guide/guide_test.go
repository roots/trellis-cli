package guide

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
)

// Every page is listed, and every listed page exists with a title.
func TestTopics(t *testing.T) {
	pages, _ := fs.Glob(files, "*.md")
	var names []string
	for _, tp := range Topics() {
		names = append(names, tp.Name+".md")
		if tp.Title == "" || strings.HasPrefix(tp.Title, "#") {
			t.Errorf("%s: title %q", tp.Name, tp.Title)
		}
	}
	slices.Sort(pages)
	slices.Sort(names)
	if !slices.Equal(pages, names) {
		t.Errorf("pages %v, listed %v", pages, names)
	}
	if !strings.HasPrefix(string(AgentsMD()), "# Trellis\n") {
		t.Error("AGENTS.md")
	}
}
