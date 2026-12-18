package main

import (
	"strings"
	"testing"

	"github.com/hashicorp/cli"
)

type helpTestCommand struct{ synopsis string }

func (c *helpTestCommand) Help() string     { return "" }
func (c *helpTestCommand) Run([]string) int { return 0 }
func (c *helpTestCommand) Synopsis() string { return c.synopsis }

func TestDeprecatedCommandHelpFunc(t *testing.T) {
	factory := func(synopsis string) cli.CommandFactory {
		return func() (cli.Command, error) { return &helpTestCommand{synopsis}, nil }
	}

	commands := map[string]cli.CommandFactory{
		"current": factory("current command"),
		"old":     factory("old command"),
		"older":   factory("older command"),
	}

	helpFunc := deprecatedCommandHelpFunc([]string{"old", "older"}, cli.BasicHelpFunc("trellis"))
	out := helpFunc(commands)

	main, deprecated, found := strings.Cut(out, "Deprecated commands:")
	if !found {
		t.Fatalf("expected deprecated commands section in %q", out)
	}

	for _, name := range []string{"old command", "older command"} {
		if strings.Contains(main, name) {
			t.Errorf("expected %q to be listed only under deprecated commands\n%s", name, out)
		}

		if !strings.Contains(deprecated, name) {
			t.Errorf("expected %q under deprecated commands\n%s", name, out)
		}
	}

	if !strings.Contains(main, "current command") {
		t.Errorf("expected current command in main list\n%s", out)
	}
}
