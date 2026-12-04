// Package app is what every command shares: where output goes, how
// errors become exit codes, how to ask for confirmation, and the Factory
// that builds a command's dependencies.
package app

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/term"
)

// IOStreams is where a command reads and writes. Results go to Out;
// progress, warnings, errors and prompts go to ErrOut, so Out stays
// clean for pipes and --json.
type IOStreams struct {
	In     io.Reader
	Out    io.Writer
	ErrOut io.Writer

	inTTY, outTTY, errTTY bool
	color                 bool
	// in buffers In for prompts, shared so one prompt never reads ahead
	// into the next one's answer.
	in *bufio.Reader
	// Interrupted is closed by Ctrl-C, which stops a prompt.
	Interrupted <-chan struct{}
	// Status tells the terminal what the command is doing.
	Status Status
}

// System is the process's own streams.
func System() *IOStreams {
	s := &IOStreams{In: os.Stdin, Out: os.Stdout, ErrOut: os.Stderr,
		inTTY:  term.IsTerminal(int(os.Stdin.Fd())),
		outTTY: term.IsTerminal(int(os.Stdout.Fd())),
		errTTY: term.IsTerminal(int(os.Stderr.Fd())),
	}
	_, noColor := os.LookupEnv("NO_COLOR")
	s.color = s.outTTY && !noColor && os.Getenv("TERM") != "dumb"
	if s.errTTY && os.Getenv("TERM") != "dumb" {
		s.Status.out = s.ErrOut
	}
	return s
}

// Test returns streams backed by buffers, with no terminal.
func Test() (s *IOStreams, in, out, errOut *bytes.Buffer) {
	in, out, errOut = &bytes.Buffer{}, &bytes.Buffer{}, &bytes.Buffer{}
	return &IOStreams{In: in, Out: out, ErrOut: errOut}, in, out, errOut
}

// SetTTY pretends the streams are (or aren't) a terminal, for tests.
func (s *IOStreams) SetTTY(tty bool) {
	s.inTTY, s.outTTY, s.errTTY = tty, tty, tty
	if s.Status.out = nil; tty {
		s.Status.out = s.ErrOut
	}
}

// CanPrompt reports whether there's someone to ask: input and the prompt's
// output are both a terminal.
func (s *IOStreams) CanPrompt() bool { return s.inTTY && s.errTTY }

// IsTerminal reports whether results go to a terminal.
func (s *IOStreams) IsTerminal() bool { return s.outTTY }

// ErrIsTerminal reports whether progress goes to a terminal.
func (s *IOStreams) ErrIsTerminal() bool { return s.errTTY }

// Color reports whether output may use color.
func (s *IOStreams) Color() bool { return s.color }

// DisableColor turns color off (--no-color).
func (s *IOStreams) DisableColor() { s.color = false }

// ReadSecret asks for something that mustn't echo, like a key's
// passphrase.
func (s *IOStreams) ReadSecret(prompt string) (string, error) {
	f, ok := s.In.(*os.File)
	if !s.CanPrompt() || !ok {
		return "", errors.New("a passphrase is needed, but there's no terminal to ask in (set TRELLIS_AGE_KEY or TRELLIS_AGE_KEY_FILE)")
	}
	defer s.Status.Blocked(needsAuth, prompt)()
	fmt.Fprint(s.ErrOut, prompt+" ")
	fd := int(f.Fd())
	echoing, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	answer, err := s.await(func() (string, error) {
		b, err := term.ReadPassword(fd)
		return string(b), err
	})
	if errors.Is(err, ErrCancelled) {
		_ = term.Restore(fd, echoing) // ReadPassword is still waiting
	}
	fmt.Fprintln(s.ErrOut)
	return answer, err
}

// await runs a read that blocks until someone answers, or presses Ctrl-C:
// then it's ErrCancelled.
func (s *IOStreams) await(read func() (string, error)) (string, error) {
	type answer struct {
		text string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		text, err := read()
		got <- answer{text, err}
	}()
	select {
	case a := <-got:
		return a.text, a.err
	case <-s.Interrupted:
		return "", ErrCancelled
	}
}
