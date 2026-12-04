// Package cli is trellis's command line: it parses arguments, resolves
// environments and sites, asks for confirmation, runs a use case from
// package ops and prints its result for people or as JSON.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
)

// Command groups, in help order.
var groups = []*cobra.Group{
	{ID: "develop", Title: "Develop"},
	{ID: "content", Title: "Content"},
	{ID: "ship", Title: "Ship"},
	{ID: "servers", Title: "Servers"},
	{ID: "project", Title: "Project"},
}

// Execute runs trellis with args and returns the exit code.
func Execute(f *app.Factory, args []string) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	f.IO.Interrupted = ctx.Done()
	defer f.Close()
	root := NewRoot(f)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	if err != nil && !app.Silent(err) {
		printError(f, err)
	}
	endStatus(ctx, f, err)
	return app.ExitCode(err)
}

// NewRoot is the trellis command and everything under it.
func NewRoot(f *app.Factory) *cobra.Command {
	var noColor bool
	root := &cobra.Command{
		Use:           "trellis",
		Short:         "WordPress servers and deploys from one trellis.yml",
		Version:       f.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          rootStatus(f),
		PersistentPreRun: func(cmd *cobra.Command, args []string) {
			if noColor {
				f.IO.DisableColor()
			}
			startStatus(f, cmd, args)
		},
	}
	root.SetIn(f.IO.In)
	root.SetOut(f.IO.Out)
	root.SetErr(f.IO.ErrOut)
	root.SetVersionTemplate("trellis {{.Version}}\n")
	root.CompletionOptions.HiddenDefaultCmd = true
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return &app.Error{Message: err.Error(), Hint: "see `" + cmd.CommandPath() + " --help`"}
	})

	pf := root.PersistentFlags()
	pf.BoolVarP(&f.Yes, "yes", "y", false, "Don't ask for confirmation (required without a terminal)")
	pf.BoolVar(&f.JSON, "json", false, "Machine-readable output, for CI and agents")
	pf.StringVarP(&f.Dir, "dir", "C", "", "Run as if trellis was started in `dir`")
	pf.BoolVar(&noColor, "no-color", false, "Plain output")
	// Reaching servers some other way, e.g. a local VM.
	pf.StringVar(&f.Conn.Host, "host", "", "Connect to `address` instead of the environment's host")
	pf.StringVar(&f.Conn.Lima, "lima", "", "Connect to the local Lima VM `name`")
	pf.StringVar(&f.Conn.User, "user", "", "Log in as `user`")
	pf.StringArrayVar(&f.Conn.SSHOptions, "ssh-option", nil, "Extra ssh -o `option` (repeatable)")
	for _, name := range []string{"host", "lima", "user", "ssh-option"} {
		_ = pf.MarkHidden(name)
	}

	// Commands are listed in the order they're added, which is the order
	// people need them in.
	cobra.EnableCommandSorting = false
	root.AddGroup(groups...)
	root.AddCommand(
		newNew(f), newInit(f), newUp(f), newDown(f), newOpen(f), newWP(f), newDB(f), newLogs(f), newSSH(f), newExec(f),
		newPull(f),
		newStatus(f), newDeploy(f), newRollback(f), newPlan(f, false), newPlan(f, true),
		newServer(f),
		newCheck(f), newShow(f), newAccess(f), newSecrets(f), newCI(f), newLock(f), newEject(f),
	)
	setHelp(root)
	return root
}

// printError prints err to stderr, with its hint.
func printError(f *app.Factory, err error) {
	fmt.Fprintf(f.IO.ErrOut, "Error: %s\n", err)
	var e *app.Error
	if errors.As(err, &e) && e.Hint != "" {
		fmt.Fprintf(f.IO.ErrOut, "%s\n", e.Hint)
	}
}
