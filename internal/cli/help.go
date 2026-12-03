package cli

import (
	"fmt"
	"strings"
	"text/template"

	"github.com/spf13/cobra"
)

// rootHelp lists commands by group. It's product copy: keep it short.
const rootHelp = `trellis: {{.Short}}

Usage: trellis <command> [environment] [site] [arguments] [options]
{{$w := width .}}{{range groups .}}
{{.Title}}
{{range .Entries}}  {{rpad .Use $w}} {{.Short}}
{{end}}{{end}}
Environments are the names under ` + "`environments:`" + ` in trellis.yml. Commands
that change a server always need one. In a project, ` + "`trellis`" + ` alone is
` + "`trellis status`" + `.

Options
{{.PersistentFlags.FlagUsages | trimTrailingWhitespaces}}

Run ` + "`trellis <command> --help`" + ` for a command's details.
`

// commandHelp is every other command's help.
const commandHelp = `Usage: {{useLine .}}
{{with .Long}}
{{.}}
{{end}}{{if .HasAvailableSubCommands}}
Commands
{{$w := subWidth .}}{{range .Commands}}{{if .IsAvailableCommand}}  {{rpad (use .) $w}} {{.Short}}
{{end}}{{end}}{{end}}{{if .HasAvailableLocalFlags}}
Options
{{.LocalFlags.FlagUsages | trimTrailingWhitespaces}}
{{end}}{{with .Example}}
Examples
{{.}}
{{end}}`

type group struct {
	Title   string
	Entries []entry
}

type entry struct{ Use, Short string }

// expand marks a command whose subcommands the root help lists one by
// one (server create, server update, …).
const expand = "expand"

// listIn lists a subcommand in another group of the root help than its
// parent (db export, under Content).
const listIn = "group"

// rootGroups lists the root's commands by group, in the order they were
// added.
func rootGroups(c *cobra.Command) []group {
	var out []group
	for _, g := range c.Groups() {
		gr := group{Title: g.Title}
		for _, sub := range c.Commands() {
			if sub.GroupID != g.ID || !sub.IsAvailableCommand() {
				continue
			}
			if sub.Annotations[expand] != "" {
				for _, s := range sub.Commands() {
					if s.IsAvailableCommand() {
						gr.Entries = append(gr.Entries, entry{useOf(s), s.Short})
					}
				}
				continue
			}
			gr.Entries = append(gr.Entries, entry{useOf(sub), sub.Short})
		}
		for _, sub := range c.Commands() {
			for _, s := range sub.Commands() {
				if s.Annotations[listIn] == g.ID && s.IsAvailableCommand() {
					gr.Entries = append(gr.Entries, entry{useOf(s), s.Short})
				}
			}
		}
		if len(gr.Entries) > 0 {
			out = append(out, gr)
		}
	}
	return out
}

// useOf is a command's name and arguments, with its parent's name for a
// subcommand (server update <env>).
func useOf(c *cobra.Command) string {
	name, args, _ := strings.Cut(c.Use, " ")
	if c.HasParent() && c.Parent().HasParent() {
		name = c.Parent().Name() + " " + name
	}
	return strings.TrimSpace(name + " " + args)
}

func setHelp(root *cobra.Command) {
	cobra.AddTemplateFuncs(template.FuncMap{
		"use": useOf,
		"width": func(c *cobra.Command) int {
			w := 23
			for _, g := range rootGroups(c) {
				for _, e := range g.Entries {
					w = max(w, len(e.Use))
				}
			}
			return w
		},
		"useLine": func(c *cobra.Command) string {
			_, args, _ := strings.Cut(c.Use, " ")
			line := c.CommandPath()
			switch {
			case c.HasAvailableSubCommands() && args != "" && !strings.HasPrefix(args, "<cmd>"): // db [env] [site], and db export
				line += " " + args + " | <command>"
			case c.HasAvailableSubCommands():
				line += " <command>"
			case args != "":
				line += " " + args
			}
			if c.HasAvailableFlags() {
				line += " [options]"
			}
			return line
		},
		"groups": rootGroups,
		"subWidth": func(c *cobra.Command) int {
			w := 23
			for _, sub := range c.Commands() {
				if sub.IsAvailableCommand() {
					w = max(w, len(useOf(sub)))
				}
			}
			return w
		},
	})
	root.InitDefaultHelpFlag()
	_ = root.Flags().MarkHidden("help")
	root.InitDefaultVersionFlag()
	_ = root.Flags().MarkHidden("version")
	root.SetHelpTemplate(rootHelp)
	root.SetUsageTemplate(rootHelp)
	for _, c := range root.Commands() {
		setCommandHelp(c)
	}
}

func setCommandHelp(c *cobra.Command) {
	// --help works everywhere; listing it in every command's options is noise.
	c.InitDefaultHelpFlag()
	_ = c.Flags().MarkHidden("help")
	c.SetHelpTemplate(commandHelp)
	c.SetUsageTemplate(commandHelp)
	for _, sub := range c.Commands() {
		setCommandHelp(sub)
	}
}

// examples formats example lines for help.
func examples(lines ...string) string {
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "  %s", l)
	}
	return b.String()
}
