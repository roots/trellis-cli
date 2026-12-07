//go:build unix

package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"syscall"

	"github.com/roots/trellis-cli/v2/internal/core/state"
)

// LockKind identifies the host lock policy required by a mode.
type LockKind int

const (
	LockNone LockKind = iota
	// LockApply acquires root apply.lock plus all secondary locks marked
	// ExclusiveWithApply (in sorted order).
	LockApply
	// LockAll acquires root apply.lock plus every registered secondary lock
	// (for host-wide disruptive operations such as reboot).
	LockAll
	// LockSecondary acquires a single named secondary lock under
	// /var/lib/<ns>/locks/<Name>.lock.
	LockSecondary
)

// LockSpec declares what lock a mode acquires and its privilege requirement.
type LockSpec struct {
	Kind               LockKind
	Name               string // for LockSecondary
	ExclusiveWithApply bool   // if true, LockApply also acquires this lock
	Unprivileged       bool   // if true, must run as non-root (opens lock read-only)
}

// Locker serializes concurrent runs on a host.
type Locker func(LockSpec) (unlock func(), err error)

// NewFileLocker returns a Unix flock-based Locker rooted at paths.
// exclusiveSecondary lists named secondary locks that LockApply acquires;
// allSecondary lists every registered secondary lock that LockAll acquires.
func NewFileLocker(paths state.Paths, exclusiveSecondary, allSecondary []string) Locker {
	exc := slices.Clone(exclusiveSecondary)
	slices.Sort(exc)
	exc = slices.Compact(exc)

	all := slices.Concat(slices.Clone(exclusiveSecondary), slices.Clone(allSecondary))
	slices.Sort(all)
	all = slices.Compact(all)

	return func(spec LockSpec) (func(), error) {
		if spec.Kind == LockNone {
			return func() {}, nil
		}
		root := os.Geteuid() == 0

		if spec.Kind == LockSecondary && spec.Unprivileged {
			if root {
				return nil, NewError(CodeInvalidRequest, "this mode must run as an unprivileged user, not root", "")
			}
			f, err := os.Open(paths.SecondaryLockPath(spec.Name))
			if errors.Is(err, fs.ErrNotExist) {
				return nil, NewError(CodeInvalidRequest,
					fmt.Sprintf("host is not initialized for %s yet (missing %s)", spec.Name, paths.SecondaryLockPath(spec.Name)),
					"Run apply first to initialize the host.")
			}
			if err != nil {
				return nil, err
			}
			return flock(f, fmt.Sprintf("another %s or apply run is in progress on this host", spec.Name))
		}

		if !root {
			return nil, NewError(CodeInvalidRequest, "this mode must run as root", "")
		}
		// 0711: unprivileged users can open known lock paths without listing.
		if err := os.MkdirAll(paths.Dir, 0o711); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(paths.LocksDir, 0o711); err != nil {
			return nil, err
		}

		if spec.Kind == LockSecondary {
			f, err := os.OpenFile(paths.SecondaryLockPath(spec.Name), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				return nil, err
			}
			return flock(f, fmt.Sprintf("another %s run is in progress on this host", spec.Name))
		}

		// LockApply / LockAll: acquire apply.lock, then secondary locks in
		// sorted name order.
		f, err := os.OpenFile(paths.ApplyLockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		unlockApply, err := flock(f, "another apply run is in progress on this host")
		if err != nil {
			return nil, err
		}
		unlocks := []func(){unlockApply}
		sec := exc
		if spec.Kind == LockAll {
			sec = all
		}
		for _, name := range sec {
			sf, err := os.OpenFile(paths.SecondaryLockPath(name), os.O_CREATE|os.O_RDONLY, 0o644)
			if err != nil {
				runUnlocks(unlocks)
				return nil, err
			}
			u, err := flock(sf, fmt.Sprintf("a %s run is in progress on this host", name))
			if err != nil {
				runUnlocks(unlocks)
				return nil, err
			}
			unlocks = append(unlocks, u)
		}
		return func() { runUnlocks(unlocks) }, nil
	}
}

func runUnlocks(unlocks []func()) {
	for i := len(unlocks) - 1; i >= 0; i-- {
		unlocks[i]()
	}
}

func flock(f *os.File, held string) (func(), error) {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, NewError(CodeLockHeld, held, "Wait for the active run to finish and retry.")
		}
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
