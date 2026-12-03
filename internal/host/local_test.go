//go:build unix

package host

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestRunStreams(t *testing.T) {
	l := NewLocal()
	ctx := context.Background()
	data := strings.Repeat("0123456789", 500000)
	var out bytes.Buffer
	if _, err := l.Run(ctx, Cmd{Argv: []string{"cat"}, In: strings.NewReader(data), Out: &out}); err != nil || out.String() != data {
		t.Errorf("%v: %d of %d bytes", err, out.Len(), len(data))
	}

	// A stream that's cut off isn't the end of it, though the process
	// can't tell.
	lost := errors.New("lost")
	if _, err := l.Run(ctx, Cmd{Argv: []string{"cat"}, In: io.MultiReader(strings.NewReader(data), iotest.ErrReader(lost)), Out: io.Discard}); !errors.Is(err, lost) {
		t.Errorf("a stream that failed: %v", err)
	}

	// A process that ends doesn't wait for a stream that has nothing yet.
	never, w := io.Pipe()
	defer func() { _ = w.Close() }()
	start := time.Now()
	if _, err := l.Run(ctx, Cmd{Argv: []string{"sh", "-c", "echo no >&2; exit 3"}, In: never}); err == nil || !strings.Contains(err.Error(), "exit status 3: no") {
		t.Error(err)
	}
	if _, err := l.Run(ctx, Cmd{Argv: []string{"true"}, In: never}); err != nil {
		t.Errorf("a process that needs no input: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %s", d)
	}

	// Nor does stopping one.
	ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := l.Run(ctx, Cmd{Argv: []string{"cat"}, In: never, Out: io.Discard}); err == nil {
		t.Error("a stopped process didn't fail")
	}
}
