package ops

import (
	"fmt"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
)

// MinMemory is the least memory a server needs, as /proc/meminfo's
// MemTotal reports it: a "1 GB" server reports a little less than 1 GiB.
const MinMemory = 900 << 20

// checkServer refuses a server that isn't one Trellis can provision: an OS
// other than trellis.yml's or one Trellis doesn't support, or too little
// memory. os is <ID>-<VERSION_ID> (empty when unknown), memory is in bytes
// (0 when unknown). Each error says what to do.
func checkServer(e *config.Environment, os string, memory uint64) *app.Error {
	want := e.Server.OS
	switch {
	case os == "" || os == want:
	case os == "unknown":
		return &app.Error{
			Message: fmt.Sprintf("%s's server has no /etc/os-release, so it isn't an OS Trellis supports", e.Name),
			Hint:    fmt.Sprintf("reinstall it with %s (trellis.yml's os)", want),
		}
	default:
		if _, ok := config.LookupOS(os); ok {
			return &app.Error{
				Message: fmt.Sprintf("%s's server runs %s, but trellis.yml says %s", e.Name, os, want),
				Hint: fmt.Sprintf("set `os: %s` under server: in trellis.yml (or under environments.%s.server for this environment only), or reinstall the server with %s",
					os, e.Name, want),
			}
		}
		others := slices.DeleteFunc(config.SupportedOS(), func(o string) bool { return o == want })
		return &app.Error{
			Message: fmt.Sprintf("%s's server runs %s, which Trellis doesn't support", e.Name, os),
			Hint:    fmt.Sprintf("reinstall it with %s (trellis.yml's os), or with %s and set os: to match", want, strings.Join(others, " or ")),
		}
	}
	if memory > 0 && memory < MinMemory {
		return &app.Error{
			Message: fmt.Sprintf("%s's server has %s of memory, and Trellis needs at least 1 GB", e.Name, Bytes(memory)),
			Hint:    "resize it at your provider (its plan or size), then run this again",
		}
	}
	return nil
}
