package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/lock"
	"github.com/roots/trellis-cli/v2/internal/templates"
)

func newEject(f *app.Factory) *cobra.Command {
	var list, show bool
	cmd := &cobra.Command{
		Use:     "eject <template>",
		Short:   "Copy a built-in config template into the project to customize it",
		GroupID: "project",
		Long: `Copies a built-in template (e.g. nginx/site.conf) to server/ejected/, where
it replaces the built-in one. trellis.lock records which version you
started from, and Trellis warns when the built-in template changes.

Prefer a drop-in directory when there is one: an ejected template no
longer gets Trellis's fixes.`,
		Example: examples("trellis eject --list", "trellis eject --show nginx/site.conf", "trellis eject nginx/site.conf"),
		ValidArgsFunction: func(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
			return templates.Names(), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if list {
				for _, n := range templates.Names() {
					result(f, "%s", n)
				}
				return nil
			}
			if len(args) != 1 {
				return &app.Error{Message: "eject needs a template", Hint: "see `trellis eject --list`"}
			}
			name := args[0]
			src, err := templates.Source(name)
			if err != nil {
				return err
			}
			if show {
				_, err := f.IO.Out.Write(src)
				return err
			}
			p, err := f.Project()
			if err != nil {
				return err
			}
			dest := filepath.Join(p.Root, "server", "ejected", name+".tmpl")
			if _, err := os.Stat(dest); err == nil {
				return app.Errorf("%s already exists", dest)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(dest, src, 0o644); err != nil {
				return err
			}
			sum, _ := templates.SHA256(name)
			if p.Lock.Ejected == nil {
				p.Lock.Ejected = map[string]lock.Ejected{}
			}
			p.Lock.Ejected[name] = lock.Ejected{Base: f.Version, SHA256: sum}
			if err := p.Lock.Save(p.LockPath()); err != nil {
				return err
			}
			result(f, "Ejected %s to %s. Trellis warns when the built-in version changes.", name, dest)
			return nil
		},
	}
	cmd.Flags().BoolVar(&list, "list", false, "List the built-in templates")
	cmd.Flags().BoolVar(&show, "show", false, "Print a built-in template instead of ejecting it")
	return cmd
}
