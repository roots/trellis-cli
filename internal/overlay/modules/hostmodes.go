package modules

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

const (
	ModeHostUpgrade = "host/upgrade"
	ModeHostReboot  = "host/reboot"
)

// UpgradeResult answers host/upgrade (docs/spec/02-overlay.md Section 6).
type UpgradeResult struct {
	Upgraded       []string `json:"upgraded,omitempty"`
	Waiting        []string `json:"waiting,omitempty"`
	RebootRequired bool     `json:"reboot_required,omitempty"`
}

// RebootResult answers host/reboot (docs/spec/02-overlay.md Section 6).
type RebootResult struct {
	BootID string `json:"boot_id"`
}

// UpgradeMode returns the Layer 1 host/upgrade ModeHandler.
func UpgradeMode() agent.ModeHandler { return upgradeHandler{} }

type upgradeHandler struct{}

func (upgradeHandler) Mode() string             { return ModeHostUpgrade }
func (upgradeHandler) LockSpec() agent.LockSpec { return agent.LockSpec{Kind: agent.LockApply} }

func (upgradeHandler) Handle(ctx context.Context, env agent.ModeEnv, _ json.RawMessage) (any, error) {
	prev, err := engine.LoadGeneration(env.Host, env.Paths)
	if err != nil {
		return nil, err
	}
	if prev == nil {
		return nil, agent.NewError(agent.CodeInvalidRequest,
			"host has no recorded generation yet",
			"Run apply first before upgrading packages.")
	}
	if _, err := env.Host.Run(ctx, host.Cmd{Argv: []string{"apt-get", "update", "-q"}, Env: engine.AptEnv}); err != nil {
		return nil, err
	}
	out, err := env.Host.Run(ctx, engine.UpgradableCmd)
	if err != nil {
		return nil, err
	}
	before := engine.ParseUpgradable(out)
	res := &UpgradeResult{}
	if len(before) > 0 {
		env.Send(agent.Message{
			Type:  "event",
			Event: &engine.Event{Op: "upgrade", Target: fmt.Sprintf("%d packages", len(before)), Message: "unattended-upgrades"},
		})
		if _, err := env.Host.Run(ctx, host.Cmd{
			Argv: []string{"unattended-upgrade", "--no-minimal-upgrade-steps"},
			Env:  engine.AptEnv,
		}); err != nil {
			return nil, err
		}
		out, err := env.Host.Run(ctx, engine.UpgradableCmd)
		if err != nil {
			return nil, err
		}
		res.Waiting = engine.ParseUpgradable(out)
		for _, p := range before {
			if !slices.Contains(res.Waiting, p) {
				res.Upgraded = append(res.Upgraded, p)
			}
		}
	}
	if fi, err := env.Host.Stat(state.RebootRequiredPath, false); err == nil && fi.Exists {
		res.RebootRequired = true
	}
	return res, nil
}

// RebootMode returns the Layer 1 host/reboot ModeHandler.
func RebootMode() agent.ModeHandler { return rebootHandler{} }

type rebootHandler struct{}

func (rebootHandler) Mode() string             { return ModeHostReboot }
func (rebootHandler) LockSpec() agent.LockSpec { return agent.LockSpec{Kind: agent.LockApply} }

func (rebootHandler) Handle(ctx context.Context, env agent.ModeEnv, _ json.RawMessage) (any, error) {
	b, err := env.Host.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return nil, err
	}
	if _, err := env.Host.Run(ctx, host.Cmd{Argv: []string{
		"systemd-run", "--on-active=2", "--timer-property=AccuracySec=100ms",
		"--description=Scheduled reboot", "systemctl", "reboot",
	}}); err != nil {
		return nil, fmt.Errorf("schedule reboot: %w", err)
	}
	return &RebootResult{BootID: strings.TrimSpace(string(b))}, nil
}
