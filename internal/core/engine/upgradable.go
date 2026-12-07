package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

const upgradableCacheVersion = "1"

var aptStateCmd = host.Cmd{Argv: []string{
	"find", "/etc/apt", "/var/lib/apt", "/var/lib/dpkg", "-maxdepth", "2",
	"(", "-path", "/var/lib/dpkg/info", "-prune", "-o", "-true", ")",
	"-printf", `%p %i %s %C@ %T@\n`,
}}

type upgradableCache struct {
	Fingerprint string   `json:"fingerprint"`
	Packages    []string `json:"packages"`
}

func upgradable(ctx context.Context, h host.Host, paths state.Paths) []string {
	fp, fpErr := aptFingerprint(ctx, h)
	if fpErr == nil {
		if b, err := h.ReadFile(paths.UpgradableCachePath); err == nil {
			var c upgradableCache
			if json.Unmarshal(b, &c) == nil && c.Fingerprint == fp {
				return c.Packages
			}
		}
	}
	out, err := h.Run(ctx, UpgradableCmd)
	if err != nil {
		return nil
	}
	pkgs := ParseUpgradable(out)
	if fpErr == nil {
		if b, err := json.Marshal(upgradableCache{Fingerprint: fp, Packages: pkgs}); err == nil {
			_ = h.WriteFile(paths.UpgradableCachePath, b, 0o644, "root", "root", nil)
		}
	}
	return pkgs
}

func aptFingerprint(ctx context.Context, h host.Host) (string, error) {
	out, err := h.Run(ctx, aptStateCmd)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(bytes.TrimSpace(out)), "\n")
	slices.Sort(lines)
	sum := sha256.New()
	sum.Write([]byte(upgradableCacheVersion + "\n" + strings.Join(UpgradableCmd.Argv, " ") + "\n"))
	sum.Write([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum.Sum(nil)), nil
}
