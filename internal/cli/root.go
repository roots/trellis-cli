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
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/core/agent"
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
	f.IO.UI.Close() // steps still running end above the error
	if err != nil && !app.Silent(err) {
		printError(f, err)
	}
	endStatus(ctx, f, err)
	if l := f.IO.UI.Log(); l != nil {
		if f.IO.UI.Started() {
			_ = l.Close()
		} else {
			_ = l.Remove() // nothing happened: a mistyped command
		}
	}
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
	pf.BoolVarP(&f.IO.UI.Verbose, "verbose", "v", false, "Show every step's details as they happen")
	// A fresh server whose image keeps root out (AWS's log in as ubuntu)
	// needs --user for the first apply.
	pf.StringVar(&f.Conn.User, "user", "", "Log in as `user`: once, for a fresh server whose image doesn't let root in")
	// Reaching servers some other way, e.g. a local VM.
	pf.StringVar(&f.Conn.Host, "host", "", "Connect to `address` instead of the environment's host")
	pf.StringVar(&f.Conn.Lima, "lima", "", "Connect to the local Lima VM `name`")
	pf.StringArrayVar(&f.Conn.SSHOptions, "ssh-option", nil, "Extra ssh -o `option` (repeatable)")
	for _, name := range []string{"host", "lima", "ssh-option"} {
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
		newCheck(f), newShow(f), newAccess(f), newSecrets(f), newCI(f), newLock(f), newEject(f), newDocs(f),
	)
	setHelp(root)
	return root
}

// printError prints err to stderr: what failed, then why on the lines
// after, then what to do (its hint), then the run's log. In color it starts
// with ✗; plain text keeps "Error:", which is easier to look for.
func printError(f *app.Factory, err error) {
	t, w := f.IO.UI.ErrTheme, f.IO.UI.Stderr()
	first, rest, _ := strings.Cut(err.Error(), "\n")
	if t.Color {
		fmt.Fprintf(w, "%s %s\n", t.Fail(), t.Bold(first))
	} else {
		fmt.Fprintf(w, "Error: %s\n", first)
	}
	for _, l := range strings.Split(rest, "\n") {
		if strings.TrimSpace(l) != "" {
			fmt.Fprintf(w, "  %s\n", t.Dim(l))
		}
	}
	hint := ""
	var e *app.Error
	if errors.As(err, &e) && e.Hint != "" {
		hint = e.Hint
	} else {
		var we *agent.WireError
		if errors.As(err, &we) && we.Hint != "" {
			hint = we.Hint
		}
	}
	if hint != "" {
		for i, l := range strings.Split(hint, "\n") {
			if i == 0 && t.Color {
				l = t.Cyan(t.Arrow()) + " " + l
			}
			fmt.Fprintf(w, "  %s\n", t.Inline(l))
		}
	}
	if l := f.IO.UI.Log(); l != nil && f.IO.UI.Started() {
		fmt.Fprintf(w, "  %s %s\n", t.Dim("Log:"), t.Link("file://"+l.Path(), t.Dim(l.Path())))
	}
}
