package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/ops"
	"github.com/roots/trellis-cli/v2/internal/ui"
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
			start := f.Now()
			res, err := ops.Up(cmd.Context(), f, opts, ops.UpProgress{
				Applying: func(t *ops.Target) (func(engine.Event), func(error)) {
					st := startApply(f, "Server", t)
					return st.event, func(err error) {
						if err != nil {
							st.fail()
						} else {
							st.done()
						}
					}
				},
			})
			if err != nil {
				return err
			}
			if f.JSON {
				return printJSON(f, res)
			}
			th := f.IO.UI.OutTheme
			took := ""
			if d := f.Now().Sub(start); d >= time.Second {
				took = " " + th.Dim("("+ui.Duration(d)+")")
			}
			if res.Applied != nil || res.Started {
				result(f, "")
			}
			f.IO.Status.Outcome = fmt.Sprintf("%s is up at %s", res.VM, res.IP)
			result(f, "%s %s%s", th.OK(), th.Bold(f.IO.Status.Outcome), took)
			width := 0
			for _, s := range res.Sites {
				width = max(width, len(s.URL))
			}
			for _, s := range res.Sites {
				result(f, "  %s", th.Command(s.URL))
			}
			if res.Mail != "" {
				result(f, "  %s   %s", th.Command(ui.Pad(res.Mail, width)), th.Dim("mail the sites send"))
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
