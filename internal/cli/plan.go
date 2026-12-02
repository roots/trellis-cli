package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

// newPlan is plan, or apply: both show the plan; apply asks, then makes
// the changes.
func newPlan(f *app.Factory, apply bool) *cobra.Command {
	var exitCode bool
	cmd := &cobra.Command{
		Use:               "plan <env>...",
		Short:             "Show what apply would change on servers",
		GroupID:           "ship",
		Args:              needEnv(1, -1),
		ValidArgsFunction: completeEnvs(f),
		Long: `Compiles trellis.yml for each environment, connects to its server and asks
what would change. Nothing changes on servers.`,
		Example: examples("trellis plan production", "trellis plan staging production --exit-code"),
	}
	if apply {
		cmd.Use = "apply <env>..."
		cmd.Short = "Change servers to match trellis.yml (shows the plan, asks first)"
		cmd.Long = `Shows the plan for each environment, asks once, then applies them in the
order given, stopping at the first failure. Only the plan you approved is
applied: if a server changed in between, apply refuses.`
		cmd.Example = examples("trellis apply production", "trellis apply staging production --yes")
	} else {
		cmd.Flags().BoolVar(&exitCode, "exit-code", false, "Exit 2 when there are changes (for CI)")
	}
	cmd.RunE = func(cmd *cobra.Command, envs []string) error {
		targets, err := ops.Plan(cmd.Context(), f, envs)
		if err != nil {
			return err
		}
		changes := 0
		for _, t := range targets {
			changes += t.Changes()
		}
		if !apply {
			if err := printPlans(f, targets, envs); err != nil {
				return err
			}
			if exitCode && changes > 0 {
				return app.Exit(app.ExitPending)
			}
			return nil
		}
		if !f.JSON {
			_ = printPlans(f, targets, nil)
		}
		if changes == 0 {
			if f.JSON {
				return printJSON(f, map[string]any{"applied": []ops.Applied{}})
			}
			return nil
		}
		if err := f.IO.Confirm(fmt.Sprintf("Apply these changes to %s?", strings.Join(envs, " and ")), f.Yes); err != nil {
			return err
		}
		var last *ops.Target
		applied, err := ops.Apply(cmd.Context(), targets, func(t *ops.Target, e engine.Event) {
			if t != last {
				progress(f, "%s", t.Server)
				last = t
			}
			fmt.Fprintln(f.IO.ErrOut, e.String())
		})
		if f.JSON {
			if jerr := printJSON(f, map[string]any{"applied": applied}); jerr != nil {
				return jerr
			}
			return err
		}
		for _, a := range applied {
			result(f, "Applied %s: generation %d on %s.", a.Environment, a.Generation, a.Server)
			if len(a.Upgradable) > 0 {
				result(f, "%d packages have updates waiting. Install them now with `trellis server update %s` (otherwise automatic updates start around 6:00 server time).", len(a.Upgradable), a.Environment)
			}
		}
		return err
	}
	return cmd
}

// printPlans prints each environment's plan. next is what to suggest when
// there are changes (plan's environments), or nil.
func printPlans(f *app.Factory, targets []*ops.Target, next []string) error {
	if f.JSON {
		return printJSON(f, map[string]any{"environments": targets})
	}
	changes := 0
	for _, t := range targets {
		t.Plan.Render(f.IO.Out, t.Environment+": "+t.Server)
		fmt.Fprintln(f.IO.Out)
		changes += t.Changes()
	}
	switch {
	case changes == 0:
		result(f, "No changes: servers match trellis.yml.")
	case next != nil:
		result(f, "Run `trellis apply %s` to make these changes.", strings.Join(next, " "))
	}
	return nil
}
