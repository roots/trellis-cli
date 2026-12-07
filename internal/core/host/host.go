// Package host is the engine's sole interface to the machine it manages.
package host

import (
	"context"
	"io"
	"io/fs"

	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// Cmd describes an external command executed on a Host.
// Secrets belong in Stdin or Env, never in Argv.
type Cmd struct {
	Argv  []string
	Stdin []byte
	Env   []string
	Dir   string

	// In and Out stream large payloads instead of buffering in Stdin/stdout.
	In  io.Reader
	Out io.Writer
}

// Host abstracts OS interactions for core/v1 observe, apply, and providers.
type Host interface {
	Stat(path string, hash bool) (state.FileInfo, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte, mode fs.FileMode, owner, group string, validate func(staged string) error) error
	Remove(path string) error
	Run(ctx context.Context, cmd Cmd) ([]byte, error)
	Fetch(ctx context.Context, url string) ([]byte, error)
}
