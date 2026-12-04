package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Log is a run's log file: everything a command printed and its steps'
// details, which the screen shows only in part. When a command fails, its
// path is what to look at.
type Log struct {
	mu    sync.Mutex
	f     *os.File
	path  string
	now   func() time.Time
	lines int
}

// OpenLog starts a log in dir named after the command (apply-production),
// and keeps only the newest keep logs there.
func OpenLog(dir, name string, keep int, now func() time.Time) (*Log, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == os.PathSeparator || r < ' ' {
			return '-'
		}
		return r
	}, name)
	// Before making the new one, which a clock that's behind could make
	// look older than the rest.
	prune(dir, keep-1)
	path := filepath.Join(dir, name+"-"+now().Format("20060102-150405")+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &Log{f: f, path: path, now: now}, nil
}

// prune removes all but the newest keep logs in dir.
func prune(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type log struct {
		path string
		mod  time.Time
	}
	var logs []log
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && !e.IsDir() && strings.HasSuffix(e.Name(), ".log") {
			logs = append(logs, log{filepath.Join(dir, e.Name()), fi.ModTime()})
		}
	}
	slices.SortFunc(logs, func(a, b log) int { return b.mod.Compare(a.mod) })
	for _, l := range logs[min(keep, len(logs)):] {
		_ = os.Remove(l.path)
	}
}

// Path is the log's file.
func (l *Log) Path() string { return l.path }

// Printf adds a line, with the time.
func (l *Log) Printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(l.f, "%s %s\n", l.now().Format("15:04:05.000"), fmt.Sprintf(format, args...))
	l.lines++
}

// Lines is how many lines it has.
func (l *Log) Lines() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines
}

// Remove closes and deletes the log: for runs that had nothing to keep.
func (l *Log) Remove() error {
	_ = l.Close()
	return os.Remove(l.path)
}

// Close closes the file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}
