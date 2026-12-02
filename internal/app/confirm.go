package app

import (
	"bufio"
	"fmt"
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
	fmt.Fprintf(s.ErrOut, "%s [y/N] ", question)
	answer, _ := bufio.NewReader(s.In).ReadString('\n')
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
	fmt.Fprintf(s.ErrOut, "%s\nType %s to continue: ", question, name)
	answer, _ := bufio.NewReader(s.In).ReadString('\n')
	if strings.TrimSpace(answer) == name {
		return nil
	}
	return ErrCancelled
}

func (s *IOStreams) needsYes(question string) error {
	return &Error{Message: question + " (no terminal to ask in)", Hint: "pass --yes to go ahead without asking", Code: ExitConfirm}
}
