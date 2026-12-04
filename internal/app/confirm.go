package app

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Confirm asks a yes/no question (default no). yes (--yes) answers it
// without asking. Without a terminal and without --yes it fails with
// ExitConfirm rather than guessing.
func (s *IOStreams) Confirm(question string, yes bool) error {
	if yes {
		return nil
	}
	if !s.CanPrompt() {
		return s.needsYes(question)
	}
	defer s.Status.Blocked(needsPermission, question)()
	defer s.UI.Pause()()
	fmt.Fprintf(s.ErrOut, "%s [y/N] ", question)
	answer, _ := s.readLine()
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	}
	return ErrCancelled
}

// ConfirmName asks someone to type name (an environment's) to go ahead,
// for what can't be undone. yes answers it without asking.
func (s *IOStreams) ConfirmName(question, name string, yes bool) error {
	if yes {
		return nil
	}
	if !s.CanPrompt() {
		return s.needsYes(question)
	}
	defer s.Status.Blocked(needsPermission, question)()
	defer s.UI.Pause()()
	fmt.Fprintf(s.ErrOut, "%s\nType %s to continue: ", question, name)
	answer, _ := s.readLine()
	if strings.TrimSpace(answer) == name {
		return nil
	}
	return ErrCancelled
}

func (s *IOStreams) needsYes(question string) error {
	return &Error{Message: question + " (no terminal to ask in)", Hint: "pass --yes to go ahead without asking", Code: ExitConfirm}
}

// Question is something to ask, with a default answer.
type Question struct {
	Prompt string
	// Default is the answer when someone just presses Enter, and without
	// asking with --yes or without a terminal. With no default, those fail.
	Default string
	// Flag answers the question on the command line; errors name it.
	Flag string
	// Check validates an answer: asking repeats until one passes.
	Check func(string) error
}

// Ask asks q. yes (--yes) takes the default without asking, as does
// having no terminal; without a default, both fail and name q.Flag.
func (s *IOStreams) Ask(q Question, yes bool) (string, error) {
	if yes || !s.CanPrompt() {
		if q.Default != "" {
			return q.Default, nil
		}
		why := "no terminal to ask in"
		if yes {
			why = "--yes takes defaults, and there's none"
		}
		return "", &Error{Message: q.Prompt + ": no answer (" + why + ")", Hint: "pass " + q.Flag}
	}
	defer s.Status.Blocked(needsAnswer, q.Prompt)()
	defer s.UI.Pause()()
	for {
		if q.Default != "" {
			fmt.Fprintf(s.ErrOut, "%s [%s]: ", q.Prompt, q.Default)
		} else {
			fmt.Fprintf(s.ErrOut, "%s: ", q.Prompt)
		}
		answer, err := s.readLine()
		answer = strings.TrimSpace(answer)
		if answer == "" && err != nil {
			return "", ErrCancelled
		}
		if answer == "" {
			answer = q.Default
		}
		if answer == "" {
			continue
		}
		if q.Check != nil {
			if err := q.Check(answer); err != nil {
				fmt.Fprintf(s.ErrOut, "%s\n", err)
				continue
			}
		}
		return answer, nil
	}
}

// Choose asks which of options (shown numbered) to use and returns its
// index. The first is the default: yes, or no terminal, takes it. A single
// option is taken without asking.
func (s *IOStreams) Choose(prompt string, options []string, yes bool) (int, error) {
	if len(options) == 0 {
		return 0, errors.New("nothing to choose from")
	}
	if len(options) == 1 || yes || !s.CanPrompt() {
		return 0, nil
	}
	defer s.UI.Pause()()
	fmt.Fprintln(s.ErrOut, prompt)
	for i, o := range options {
		fmt.Fprintf(s.ErrOut, "  %d) %s\n", i+1, o)
	}
	answer, err := s.Ask(Question{Prompt: "Choose", Default: "1", Check: func(a string) error {
		var n int
		if _, err := fmt.Sscan(a, &n); err != nil || n < 1 || n > len(options) || fmt.Sprint(n) != a {
			return fmt.Errorf("enter a number from 1 to %d", len(options))
		}
		return nil
	}}, false)
	if err != nil {
		return 0, err
	}
	var n int
	_, _ = fmt.Sscan(answer, &n)
	return n - 1, nil
}

// readLine reads one line of input, through the shared buffer.
func (s *IOStreams) readLine() (string, error) {
	if s.in == nil {
		s.in = bufio.NewReader(s.In)
	}
	line, err := s.await(func() (string, error) { return s.in.ReadString('\n') })
	if errors.Is(err, ErrCancelled) {
		fmt.Fprintln(s.ErrOut) // after ^C
	}
	if errors.Is(err, io.EOF) && line != "" {
		err = nil
	}
	return line, err
}
