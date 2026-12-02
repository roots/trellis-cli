package app

import (
	"errors"
	"fmt"
	"strconv"
)

// Exit codes. They're documented, so scripts and CI can rely on them.
const (
	ExitOK      = 0
	ExitError   = 1
	ExitPending = 2 // plan --exit-code: there are changes to apply
	ExitConfirm = 3 // a confirmation was needed, but there's no terminal and no --yes
)

// Error is an error for people: what went wrong, and what to do about it.
type Error struct {
	Message string
	// Hint is the next step ("run `trellis lock`"), printed on its own line.
	Hint string
	// Code is the exit code (default ExitError).
	Code int
	Err  error // the cause, if any
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Err }

// Errorf returns an Error with a formatted message.
func Errorf(format string, args ...any) *Error {
	err := fmt.Errorf(format, args...)
	return &Error{Message: err.Error(), Err: errors.Unwrap(err)}
}

// WithHint sets the hint.
func (e *Error) WithHint(format string, args ...any) *Error {
	e.Hint = fmt.Sprintf(format, args...)
	return e
}

// ErrCancelled is someone answering no. It exits 1 without an error message.
var ErrCancelled = errors.New("cancelled")

// ExitCode is the exit code for err.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	var st exitStatus
	if errors.As(err, &st) {
		return int(st)
	}
	var e *Error
	if errors.As(err, &e) && e.Code != 0 {
		return e.Code
	}
	return ExitError
}

// exitStatus is an exit code with nothing more to say: the command has
// already printed its results (check found problems, plan --exit-code
// found changes).
type exitStatus int

func (s exitStatus) Error() string { return "exit status " + strconv.Itoa(int(s)) }

// Exit makes the command exit with code, without an error message.
func Exit(code int) error { return exitStatus(code) }

// Silent reports whether err needs no message.
func Silent(err error) bool {
	var st exitStatus
	return errors.Is(err, ErrCancelled) || errors.As(err, &st)
}
