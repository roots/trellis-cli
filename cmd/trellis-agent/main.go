// Command trellis-agent runs on a server. trellis uploads it over SSH and
// sends one core/v1 NDJSON request on stdin.
//
// It composes Layer 0 (core/agent, core/engine), Layer 1 (host/upgrade,
// host/reboot), Layer 2 (release/deploy, release/rollback, apps status probe),
// optional providers (acme, mariadb), and Layer 3 (content/export|import|undo)
// into a single stdlib-only static Linux binary.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/content"
	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/state"
	"github.com/roots/trellis-cli/v2/internal/overlay/modules"
	"github.com/roots/trellis-cli/v2/internal/providers/acme"
	"github.com/roots/trellis-cli/v2/internal/providers/mariadb"
)

func main() {
	if len(os.Args) > 1 {
		fmt.Fprintf(os.Stderr, "trellis-agent (core/v1 protocol %d) takes no arguments; it is run by `trellis`\n", agent.Protocol)
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)

	paths := state.MustPaths("trellis")
	providers := engine.NewRegistry(
		acme.NewProvider(),
		mariadb.NewProvider(),
	)
	srv := agent.NewServer(paths, providers,
		agent.WithMode(modules.UpgradeMode()),
		agent.WithMode(modules.RebootMode()),
		agent.WithMode(release.DeployMode()),
		agent.WithMode(release.RollbackMode()),
		agent.WithStatusProbe(release.StatusProbe("/srv/www")),
		agent.WithMode(content.ExportMode()),
		agent.WithMode(content.ImportMode()),
		agent.WithMode(content.UndoMode()),
	)
	if err := srv.Serve(ctx, host.NewLocal(), os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
}
