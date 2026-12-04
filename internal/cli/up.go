package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newUp(f *app.Factory) *cobra.Command {
	var opts ops.UpOptions
	cmd := &cobra.Command{
		Use:         "up",
		Annotations: map[string]string{reports: "true"},
		Short:       "Start the development VM and make it match trellis.yml",
		GroupID:     "develop",
		Long: `Starts the development VM, creating it the first time, with each site's
files mounted where the server serves them from: edits show up at once.

It points the sites' development domains at the VM in /etc/hosts. The
first time, it has your Mac trust this machine's development CA, which
signs every project's development certificates, so browsers trust
https:// in development (sudo may ask for your password for both).

It applies trellis.yml to the VM when anything changed, then sets up sites
that need it, in the VM with the server's PHP: Bedrock gets composer
install when it has no vendor/ yet. After that, run Composer yourself,
here or with trellis exec development.`,
		Example: examples("trellis up", "trellis down"),
		Args:    needEnv(0, 0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := ops.Up(cmd.Context(), f, opts, ops.UpProgress{
				Step:  func(format string, args ...any) { progress(f, format, args...) },
				Event: event(f),
			})
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, res)
			}
			if res.Applied != nil {
				result(f, "Applied trellis.yml to %s (generation %d).", res.VM, res.Applied.Generation)
			}
			outcome(f, "The development VM %s is up at %s:", res.VM, res.IP)
			for _, s := range res.Sites {
				result(f, "  %s", s.URL)
			}
			if res.Mail != "" {
				result(f, "  %s (mail it sends)", res.Mail)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&opts.NoHosts, "no-hosts", false, "Leave /etc/hosts alone")
	cmd.Flags().BoolVar(&opts.NoTrust, "no-trust", false, "Leave the system's trusted certificates alone")
	_ = cmd.Flags().MarkHidden("no-hosts")
	_ = cmd.Flags().MarkHidden("no-trust")
	return cmd
}

func newDown(f *app.Factory) *cobra.Command {
	var del bool
	cmd := &cobra.Command{
		Use:         "down",
		Annotations: map[string]string{reports: "true"},
		Short:       "Stop the development VM (--delete removes it)",
		GroupID:     "develop",
		Long: `Stops the development VM. Its database and everything else on it stay for
the next trellis up. With --delete, the VM is deleted, with its database,
and its /etc/hosts entries are removed.`,
		Example: examples("trellis down", "trellis down --delete"),
		Args:    needEnv(0, 0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			name, inst, err := ops.DevVM(cmd.Context(), f)
			if err != nil {
				return err
			}
			if inst != nil && del {
				if err := f.IO.Confirm(fmt.Sprintf("Delete the development VM %s, with its database?", name), f.Yes); err != nil {
					return err
				}
			}
			res, err := ops.Down(cmd.Context(), f, name, inst, del)
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, res)
			}
			switch {
			case !res.Existed:
				outcome(f, "There's no development VM (%s).", res.VM)
			case res.Deleted:
				outcome(f, "Deleted %s.", res.VM)
			case res.Stopped:
				outcome(f, "Stopped %s. `trellis up` starts it again.", res.VM)
			default:
				outcome(f, "%s isn't running.", res.VM)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&del, "delete", false, "Delete the VM and its database")
	return cmd
}
