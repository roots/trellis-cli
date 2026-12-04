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
	"github.com/roots/trellis-cli/v2/internal/ui"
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
	_, err = f.IO.UI.Stdout().Write(pretty.Bytes())
	return err
}

// progress prints a line about what's happening to stderr.
func progress(f *app.Factory, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	f.IO.Status.Working(msg)
	fmt.Fprintln(f.IO.UI.Stderr(), f.IO.UI.ErrTheme.Inline(msg))
}

// outcome prints what a command did, after a ✓. The terminal is told too,
// once the command is done.
func outcome(f *app.Factory, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	f.IO.Status.Outcome = msg
	t := f.IO.UI.OutTheme
	text := t.Inline(msg)
	if !strings.Contains(msg, "`") {
		text = t.Bold(msg)
	}
	fmt.Fprintf(f.IO.UI.Stdout(), "%s %s\n", t.OK(), text)
}

// problem is an error or a warning for a results line: "✗ …" or "! …" in
// color, "error: …" or "warning: …" in plain text, which is easier to look
// for.
func problem(f *app.Factory, isErr bool, msg string) string {
	th := f.IO.UI.OutTheme
	switch {
	case th.Color && isErr:
		return th.Fail() + " " + th.Inline(msg)
	case th.Color:
		return th.Warn() + " " + th.Inline(msg)
	case isErr:
		return "error: " + msg
	}
	return "warning: " + msg
}

// next prints what to run next, after a label: "  Undo: trellis rollback
// production".
func next(f *app.Factory, label, command string) {
	t := f.IO.UI.OutTheme
	fmt.Fprintf(f.IO.UI.Stdout(), "  %s %s\n", t.Dim(label+":"), t.Command(command))
}

// reports marks a command that tells the terminal what it's doing while it
// runs: those people wait for.
const reports = "reports"

// keepLogs is how many logs of long commands are kept.
const keepLogs = 20

// startStatus begins telling the terminal what cmd does, and keeping a log
// of it.
func startStatus(f *app.Factory, cmd *cobra.Command, args []string) {
	if cmd.Annotations[reports] == "" {
		return
	}
	line := strings.Join(append([]string{cmd.CommandPath()}, args...), " ")
	f.IO.Status.Start(line)
	name := strings.Join(append(strings.Fields(cmd.CommandPath())[1:], args...), "-")
	if l, err := ui.OpenLog(app.LogDir(), name, keepLogs, f.Now); err == nil {
		l.Printf("%s (trellis %s)", line, f.Version)
		f.IO.UI.SetLog(l)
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

// result prints a result line for people to stdout. `code` in it is a
// command.
func result(f *app.Factory, format string, args ...any) {
	fmt.Fprintln(f.IO.UI.Stdout(), f.IO.UI.OutTheme.Inline(fmt.Sprintf(format, args...)))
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
