package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"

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
	fmt.Fprintf(f.IO.ErrOut, format+"\n", args...)
}

// result prints a result line for people to stdout.
func result(f *app.Factory, format string, args ...any) {
	fmt.Fprintf(f.IO.Out, format+"\n", args...)
}

// event prints a step on a server as it happens.
func event(f *app.Factory) func(engine.Event) {
	return func(e engine.Event) { fmt.Fprintln(f.IO.ErrOut, e.String()) }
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
