package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/engine"
)

// jsonVersion is the version of --json output. Its fields only change
// incompatibly in a new major version of trellis.
const jsonVersion = 1

// printJSON prints v (a JSON object) with a "version" field first.
func printJSON(f *app.Factory, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = bytes.TrimSpace(b)
	if len(b) < 2 || b[0] != '{' {
		return fmt.Errorf("--json output must be an object")
	}
	sep := ","
	if string(b) == "{}" {
		sep = ""
	}
	out := append([]byte(fmt.Sprintf(`{"version":%d%s`, jsonVersion, sep)), b[1:]...)
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, out, "", "  "); err != nil {
		return err
	}
	pretty.WriteByte('\n')
	_, err = f.IO.Out.Write(pretty.Bytes())
	return err
}

// progress prints a line about what's happening to stderr.
func progress(f *app.Factory, format string, args ...any) {
	f.IO.Status.Working(fmt.Sprintf(format, args...))
	fmt.Fprintf(f.IO.ErrOut, format+"\n", args...)
}

// outcome prints what a command did, which the terminal is told too once
// the command is done.
func outcome(f *app.Factory, format string, args ...any) {
	f.IO.Status.Outcome = fmt.Sprintf(format, args...)
	result(f, format, args...)
}

// reports marks a command that tells the terminal what it's doing while it
// runs: those people wait for.
const reports = "reports"

// startStatus begins telling the terminal what cmd does.
func startStatus(f *app.Factory, cmd *cobra.Command, args []string) {
	if cmd.Annotations[reports] != "" {
		f.IO.Status.Start(strings.Join(append([]string{cmd.CommandPath()}, args...), " "))
	}
}

// endStatus tells the terminal how the command ended. It's the last thing
// a command does.
func endStatus(ctx context.Context, f *app.Factory, err error) {
	switch {
	case ctx.Err() != nil || errors.Is(err, app.ErrCancelled):
		f.IO.Status.Stopped()
	case err != nil:
		f.IO.Status.Failed(err.Error())
	default:
		f.IO.Status.Done()
	}
}

// result prints a result line for people to stdout.
func result(f *app.Factory, format string, args ...any) {
	fmt.Fprintf(f.IO.Out, format+"\n", args...)
}

// event prints a step on a server as it happens.
func event(f *app.Factory) func(engine.Event) {
	return func(e engine.Event) {
		f.IO.Status.Working(e.Op + " " + e.Target)
		fmt.Fprintln(f.IO.ErrOut, e.String())
	}
}

// passExit makes a remote command's failure trellis's own exit status,
// without a message: the command printed its error. ssh's own failures
// (exit 255: couldn't connect or log in) keep theirs.
func passExit(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() > 0 && ee.ExitCode() != 255 {
		return app.Exit(ee.ExitCode())
	}
	return err
}
