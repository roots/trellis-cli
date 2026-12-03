package cli

import (
	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
)

func newShow(f *app.Factory) *cobra.Command {
	var content bool
	cmd := &cobra.Command{
		Use:     "show <env>",
		Short:   "Show everything Trellis will put on an environment's server",
		GroupID: "project",
		Long: `Compiles trellis.yml into exactly what Trellis will put on the environment's
server: every package, file, service, database and command. It never
connects to the server, and the same inputs always give the same result.
Secrets are never shown.`,
		Example:           examples("trellis show production", "trellis show production --content"),
		Args:              needEnv(1, 1),
		ValidArgsFunction: completeEnvs(f),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := f.Compile(args[0])
			if err != nil {
				return err
			}
			if sites := c.GeneratedFor(); len(sites) > 0 {
				f.Warn("there are no secrets for %s yet, so this has made-up ones: the next apply generates them", and(sites))
			}
			if f.JSON {
				b, err := c.Manifest.Redacted().Marshal()
				if err != nil {
					return err
				}
				return printJSON(f, rawJSON(b))
			}
			c.Manifest.Render(f.IO.Out, content)
			return nil
		},
	}
	cmd.Flags().BoolVar(&content, "content", false, "Include file contents (sensitive files are hidden)")
	return cmd
}

// rawJSON is already-encoded JSON.
type rawJSON []byte

func (r rawJSON) MarshalJSON() ([]byte, error) { return r, nil }
