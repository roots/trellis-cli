package cli

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newLogs(f *app.Factory) *cobra.Command {
	var o ops.LogOptions
	cmd := &cobra.Command{
		Use:     "logs [env] [site]",
		Short:   "Show a site's errors and events: nginx, PHP, WP-Cron (-f to follow)",
		GroupID: "develop",
		Long: `Shows a site's logs on the environment's server (development's VM unless
you name an environment), oldest first, in one timeline:

  nginx    nginx's errors for the site
  php      PHP's errors (warnings, fatals, uncaught exceptions)
  fpm      PHP-FPM's own messages about the site's pool
  cron     WP-Cron's runs and their output

With --access, the site's requests are in the timeline too. They're kept in
its access log; everything else is in the server's journal.

The first argument is an environment only if trellis.yml has one by that
name, and the next a site only if the environment has it. --json prints
one object per line.`,
		Example: examples(
			"trellis logs",
			"trellis logs production -f",
			"trellis logs production --level err --since 1h",
			"trellis logs production shop.example.com --access --grep checkout",
			"trellis logs production --server --level warning",
		),
		ValidArgsFunction: completeEnvSite(f, anySite),
		RunE: func(cmd *cobra.Command, args []string) error {
			if o.Lines < 0 || o.Lines == 0 && !o.Follow {
				return &app.Error{Message: "-n must be at least 1 (or 0 with -f, for only new entries)"}
			}
			var e *config.Environment
			var s config.Site
			if o.Server {
				env := config.DevelopmentEnv
				if len(args) > 0 {
					env = args[0]
				}
				if len(args) > 1 {
					return &app.Error{Message: "--server shows the whole server: no site", Hint: "usage: trellis logs [env] --server"}
				}
				var err error
				if e, err = environment(f, env); err != nil {
					return err
				}
			} else {
				var rest []string
				var err error
				if e, s, rest, err = envSiteArgs(f, args, -1, anySite, "logs"); err != nil {
					return err
				}
				if len(rest) > 0 {
					return &app.Error{Message: fmt.Sprintf("%s isn't an environment or one of %s's sites", rest[0], e.Name), Hint: "usage: trellis logs [env] [site]"}
				}
			}
			if f.JSON {
				enc := json.NewEncoder(f.IO.Out)
				return ops.Logs(cmd.Context(), f, e, s, o, func(le ops.LogEntry) {
					_ = enc.Encode(struct {
						Version int `json:"version"`
						ops.LogEntry
					}{jsonVersion, le})
				})
			}
			return ops.Logs(cmd.Context(), f, e, s, o, func(le ops.LogEntry) { printLogEntry(f, le) })
		},
	}
	fl := cmd.Flags()
	fl.IntVarP(&o.Lines, "lines", "n", 100, "Show the last `n` entries first (0 with -f: only new ones)")
	fl.BoolVarP(&o.Follow, "follow", "f", false, "Keep showing new entries as they come (Ctrl-C stops)")
	fl.StringVar(&o.Since, "since", "", "Only entries from the last `span`: 30m, 2h, 1d")
	fl.StringVar(&o.Level, "level", "", "Only entries at `level` or worse: err, warning, notice, info")
	fl.StringVar(&o.Grep, "grep", "", "Only entries matching a regular `expression`")
	fl.BoolVar(&o.Access, "access", false, "Include the site's requests (its access log)")
	fl.BoolVar(&o.Server, "server", false, "The whole server's journal, not one site's")
	return cmd
}

// ANSI colors for log sources and levels.
const (
	ansiReset  = "\x1b[0m"
	ansiBold   = "\x1b[1m"
	ansiDim    = "\x1b[2m"
	ansiRed    = "\x1b[31m"
	ansiGreen  = "\x1b[32m"
	ansiYellow = "\x1b[33m"
)

var sourceColors = map[string]string{"nginx": "\x1b[36m", "php": "\x1b[35m", "fpm": "\x1b[34m", "cron": "\x1b[32m", "access": ansiDim}

func printLogEntry(f *app.Factory, le ops.LogEntry) {
	ts := le.Time.Local().Format("2006-01-02 15:04:05")
	src := fmt.Sprintf("%-6s", le.Source)
	msg := le.Message
	if f.IO.Color() {
		ts = ansiDim + ts + ansiReset
		if c, ok := sourceColors[le.Source]; ok {
			src = c + src + ansiReset
		}
		switch i := slices.Index(ops.Levels, le.Level); {
		case i >= 0 && i <= 3:
			msg = ansiRed + msg + ansiReset
		case i == 4:
			msg = ansiYellow + msg + ansiReset
		}
	}
	fmt.Fprintf(f.IO.Out, "%s  %s  %s\n", ts, src, msg)
}
