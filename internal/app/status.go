package app

import (
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Status tells the terminal what a command is doing, so it can show that
// the command works, waits for you, or is done while you're elsewhere. It's
// the Program Status Protocol (OSC 7501):
// https://www.superlogical.com/rex/docs/build/program-status
//
// It's nothing to look at: terminals that don't know it ignore it. Nothing
// is reported until Start, so commands choose to: those people wait for.
type Status struct {
	out io.Writer // the terminal; nil when there's none

	// Outcome is what the command did, for Done.
	Outcome string

	mu      sync.Mutex
	started bool
	command string // the command, when there's no Outcome
	working string // what it's doing, to go back to after a question
}

// What a command that's blocked needs.
const (
	needsPermission = "permission" // approval
	needsAnswer     = "question"   // something typed
	needsAuth       = "auth"       // a password or passphrase
)

// Start begins reporting on command (trellis deploy production).
func (s *Status) Start(command string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.out != nil {
		s.started, s.command, s.working = true, command, command
		s.report("working", "", command)
	}
}

// Working reports what the command is doing now.
func (s *Status) Working(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started && msg != s.working {
		s.working = msg
		s.report("working", "", msg)
	}
}

// Blocked reports that the command waits for someone, and why. Calling
// what it returns reports that it goes on.
func (s *Status) Blocked(need, msg string) (answered func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		return func() {}
	}
	s.report("blocked", need, msg)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.started {
			s.report("working", "", s.working)
		}
	}
}

// Done reports that the command finished, with its Outcome.
func (s *Status) Done() {
	msg := s.Outcome
	if msg == "" {
		msg = s.command
	}
	s.end("done", msg)
}

// Failed reports that the command failed, and why.
func (s *Status) Failed(msg string) { s.end("error", msg) }

// Stopped reports that someone stopped the command: there's nothing to
// come back for.
func (s *Status) Stopped() { s.end("idle", "") }

func (s *Status) end(state, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		s.started = false
		s.report(state, "", msg)
	}
}

// report writes one report. Each replaces the one before it, so it has
// everything.
func (s *Status) report(state, kind, msg string) {
	pairs := "state=" + state
	if kind != "" {
		pairs += ":kind=" + kind
	}
	pairs += ":app=trellis"
	if msg = oneLine(msg); msg != "" {
		pairs += ":msg=" + base64.StdEncoding.EncodeToString([]byte(msg))
	}
	// In one write, so it's never in the middle of other output.
	fmt.Fprint(s.out, "\x1b]7501;"+pairs+"\x1b\\")
}

// maxStatus is how many characters of a message are reported. The
// protocol's limit is 2048 bytes; nobody reads that much.
const maxStatus = 200

// oneLine is a message as the protocol takes it: one line, without control
// characters (a report with any is discarded).
func oneLine(msg string) string {
	msg, _, _ = strings.Cut(strings.TrimSpace(strings.ToValidUTF8(msg, "")), "\n")
	msg = strings.Join(strings.FieldsFunc(msg, func(r rune) bool { return unicode.IsControl(r) || r == ' ' }), " ")
	msg = strings.TrimRight(msg, "…: ")
	if utf8.RuneCountInString(msg) > maxStatus {
		msg = string([]rune(msg)[:maxStatus-1]) + "…"
	}
	return msg
}
