package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/docs/guide"
	"github.com/roots/trellis-cli/v2/internal/app"
)

func newDocs(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:     "docs [topic]",
		Short:   "Read the docs for this version of Trellis",
		GroupID: "project",
		Long: `Prints a page of Trellis's docs, as Markdown: the ones for the version you
have, so they always match its commands. Without a topic, lists them.`,
		Example: examples("trellis docs concepts", "trellis docs customizing | less"),
		Args:    cobra.MaximumNArgs(1),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			var names []cobra.Completion
			for _, t := range guide.Topics() {
				names = append(names, cobra.CompletionWithDesc(t.Name, t.Summary))
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			topics := guide.Topics()
			if len(args) == 0 {
				if f.JSON {
					return printJSON(f, map[string]any{"topics": topics})
				}
				th := f.IO.UI.OutTheme
				width := 0
				for _, t := range topics {
					width = max(width, len(t.Name))
				}
				for _, t := range topics {
					result(f, "  %s  %s", th.Bold(t.Name+strings.Repeat(" ", width-len(t.Name))), t.Summary)
				}
				result(f, "")
				result(f, "Run `trellis docs <topic>` to read one.")
				return nil
			}
			page, ok := guide.Page(args[0])
			if !ok {
				names := make([]string, len(topics))
				for i, t := range topics {
					names[i] = t.Name
				}
				return app.Errorf("there's no %q in the docs", args[0]).WithHint("topics: %s", strings.Join(names, ", "))
			}
			if f.JSON {
				for _, t := range topics {
					if t.Name == args[0] {
						return printJSON(f, map[string]any{"name": t.Name, "title": t.Title, "markdown": page})
					}
				}
			}
			_, err := fmt.Fprint(f.IO.UI.Stdout(), page)
			return err
		},
	}
}
