package deploy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/config"
)

// Command is one of a site's deploy commands (config.DeployCommand) that
// runs locally: one line of shell, or a script in the project.
type Command struct {
	Line string // run with sh -ec
	File string // absolute path; run with its #! line, or sh -e
}

// Local resolves c against the project directory.
func Local(project string, c config.DeployCommand) Command {
	if f, ok := c.File(); ok {
		return Command{File: filepath.Join(project, filepath.FromSlash(f))}
	}
	return Command{Line: string(c)}
}

// IsZero reports whether there's nothing to run.
func (c Command) IsZero() bool { return c.Line == "" && c.File == "" }

// Run runs the command in dir.
func (c Command) Run(ctx context.Context, dir string, env []string, out io.Writer) error {
	if c.File == "" {
		return run(ctx, dir, out, env, "/bin/sh", "-ec", c.Line)
	}
	argv, err := scriptArgv(c.File)
	if err != nil {
		return err
	}
	return run(ctx, dir, out, env, argv...)
}

// scriptArgv runs a script with the interpreter on its #! line (and the
// line's one optional argument, as the kernel would), or sh -e. The file
// needn't be executable.
func scriptArgv(file string) ([]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil && err != io.EOF {
		return nil, err
	}
	interp, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "#!")
	if !ok {
		return []string{"/bin/sh", "-e", file}, nil
	}
	name, arg, _ := strings.Cut(strings.TrimSpace(interp), " ")
	if name == "" {
		return nil, fmt.Errorf("%s: empty #! line", file)
	}
	argv := []string{name}
	if arg = strings.TrimSpace(arg); arg != "" {
		argv = append(argv, arg)
	}
	return append(argv, file), nil
}

// Server resolves one of the site's server-side deploy commands
// (deploy.release or deploy.after) into a release.Command named after it.
// A file:<path> script is read now: the project isn't on the server.
func Server(project, name string, c config.DeployCommand, optional bool) (*release.Command, error) {
	if c == "" {
		return nil, nil
	}
	cmd := &release.Command{Name: name, Optional: optional, Script: string(c)}
	if f, ok := c.File(); ok {
		b, err := os.ReadFile(filepath.Join(project, filepath.FromSlash(f)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		cmd.Script = string(b)
	}
	return cmd, nil
}
