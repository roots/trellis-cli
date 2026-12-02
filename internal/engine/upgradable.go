package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/state"
)

// UpgradableCachePath keeps the last waiting-updates check with a
// fingerprint of everything its answer depends on. It's only a cache:
// deleting it costs one simulated upgrade.
const UpgradableCachePath = state.Dir + "/upgradable.json"

// upgradableCacheVersion changes when what's cached, or how it's
// computed, changes.
const upgradableCacheVersion = "1"

// aptStateCmd fingerprints what a simulated dist-upgrade depends on:
// apt's configuration, sources, keys and pins (/etc/apt), its package lists
// and marks (/var/lib/apt), and what's installed (/var/lib/dpkg, without
// descending into its per-package info/). It prints each path's inode,
// size, change time and modification time. The change time is the
// kernel's: nothing in userspace can set it, so any write, rename or
// replacement of a file shows up, as does a file added to or removed from a
// directory (the directory's own times change). It takes about a
// millisecond, against half a second or more for the simulation.
var aptStateCmd = host.Cmd{Argv: []string{"find", "/etc/apt", "/var/lib/apt", "/var/lib/dpkg", "-maxdepth", "2",
	"(", "-path", "/var/lib/dpkg/info", "-prune", "-o", "-true", ")", "-printf", `%p %i %s %C@ %T@\n`}}

type upgradableCache struct {
	Fingerprint string   `json:"fingerprint"`
	Packages    []string `json:"packages"`
}

// upgradable lists installed packages with updates waiting, which plans
// report. Simulating an upgrade is the slowest part of observing a server,
// so the answer is kept until apt's or dpkg's state changes. Nil means
// it couldn't be found out, which is only a missing report.
func upgradable(ctx context.Context, h host.Host) []string {
	// The fingerprint is taken before the simulation: if apt's state
	// changes in between, the result is stored under the older
	// fingerprint and computed again next time, never reused stale.
	fp, fpErr := aptFingerprint(ctx, h)
	if fpErr == nil {
		if b, err := h.ReadFile(UpgradableCachePath); err == nil {
			var c upgradableCache
			if json.Unmarshal(b, &c) == nil && c.Fingerprint == fp {
				return c.Packages
			}
		}
	}
	out, err := h.Run(ctx, upgradableCmd)
	if err != nil {
		return nil
	}
	pkgs := parseUpgradable(out)
	if fpErr == nil {
		if b, err := json.Marshal(upgradableCache{Fingerprint: fp, Packages: pkgs}); err == nil {
			_ = h.WriteFile(UpgradableCachePath, b, 0o644, "root", "root", nil) // a cache: failing to write it costs nothing
		}
	}
	return pkgs
}

// aptFingerprint hashes apt's and dpkg's state (aptStateCmd), with the
// cache's version and the simulation's command.
func aptFingerprint(ctx context.Context, h host.Host) (string, error) {
	out, err := h.Run(ctx, aptStateCmd)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(bytes.TrimSpace(out)), "\n")
	slices.Sort(lines) // directory order isn't part of the state
	sum := sha256.New()
	sum.Write([]byte(upgradableCacheVersion + "\n" + strings.Join(upgradableCmd.Argv, " ") + "\n"))
	sum.Write([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum.Sum(nil)), nil
}
