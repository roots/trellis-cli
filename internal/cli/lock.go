package cli

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/lock"
)

func newLock(f *app.Factory) *cobra.Command {
	var refresh bool
	cmd := &cobra.Command{
		Use:     "lock",
		Short:   "Update the versions pinned in trellis.lock",
		GroupID: "project",
		Long: `Pins the versions and sha256s of the tools servers get (wp-cli, Composer and
Mailpit) in trellis.lock, so compiling is offline and always gives the same
result.

Existing pins are kept; --refresh resolves them again (e.g. to upgrade).`,
		Args: needEnv(0, 0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := f.Project()
			if err != nil {
				return err
			}
			l, err := lock.Update(cmd.Context(), p.Lock, lock.UpdateOptions{Refresh: refresh, Tools: f.Tools})
			if err != nil {
				return err
			}
			if err := l.Save(p.LockPath()); err != nil {
				return err
			}
			var tools []string
			for _, name := range lock.ToolNames {
				tools = append(tools, name+" "+l.Tools[name].Version)
			}
			result(f, "Updated %s: %s.", p.LockPath(), strings.Join(tools, ", "))
			return nil
		},
	}
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Resolve pins again (e.g. to upgrade wp-cli and Composer)")
	return cmd
}
