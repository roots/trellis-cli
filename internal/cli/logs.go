package cli

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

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

At a terminal, a summary comes first, systemd's own lines about WP-Cron's
runs are folded into the run, and repeats into one line; -v shows every
line as it is, as does output to a pipe. --json prints one object per line.

The first argument is an environment only if trellis.yml has one by that
name, and the next a site only if the environment has it.`,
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
			// For people at a terminal: tidied, and with a summary first,
			// unless they follow (entries keep coming) or ask for it all.
			tidy := f.IO.IsTerminal() && !f.IO.UI.Verbose
			if !tidy {
				return ops.Logs(cmd.Context(), f, e, s, o, func(le ops.LogEntry) { printLogEntry(f, le) })
			}
			if o.Follow {
				return ops.Logs(cmd.Context(), f, e, s, o, func(le ops.LogEntry) {
					if le, ok := tidyEntry(le); ok {
						printLogEntry(f, le)
					}
				})
			}
			var entries []ops.LogEntry
			if err := ops.Logs(cmd.Context(), f, e, s, o, func(le ops.LogEntry) { entries = append(entries, le) }); err != nil {
				return err
			}
			if !o.Server {
				printLogSummary(f, e.Name, s.Name, entries)
			}
			// One time format for them all, so the column lines up.
			layout := "15:04:05"
			if len(entries) > 0 && entries[0].Time.Local().Format(time.DateOnly) != f.Now().Local().Format(time.DateOnly) {
				layout = "Jan _2 15:04:05"
			}
			for _, g := range foldEntries(entries) {
				le := g.entry
				if g.count > 1 {
					le.Message += fmt.Sprintf(" ×%d (until %s)", g.count, g.last.Local().Format("15:04"))
				}
				printLogEntryAt(f, le, layout)
			}
			return nil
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
	layout := "2006-01-02 15:04:05"
	if f.IO.IsTerminal() {
		// People know which day it is.
		layout = "Jan _2 15:04:05"
		if le.Time.Local().Format(time.DateOnly) == f.Now().Local().Format(time.DateOnly) {
			layout = "15:04:05"
		}
	}
	printLogEntryAt(f, le, layout)
}

func printLogEntryAt(f *app.Factory, le ops.LogEntry, layout string) {
	ts := le.Time.Local().Format(layout)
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
	fmt.Fprintf(f.IO.UI.Stdout(), "%s  %s  %s\n", ts, src, msg)
}

// cronNoise are systemd's lines about a WP-Cron run that say nothing
// the run's own lines don't: dropped at a terminal.
var cronNoise = regexp.MustCompile(`^(Starting|Started|Condition check resulted in) |: (Deactivated successfully|Consumed .* CPU time.*|Failed with result .*)\.?$`)

// tidyEntry rewrites systemd's lines about WP-Cron's runs as what they
// mean, and drops the rest of them.
func tidyEntry(le ops.LogEntry) (ops.LogEntry, bool) {
	if le.Source != "cron" {
		return le, true
	}
	m := le.Message
	switch {
	case strings.HasSuffix(m, ": Skipped due to 'exec-condition'."):
		le.Message = "skipped: WordPress isn't installed (wp core is-installed)"
	case strings.HasPrefix(m, "Finished ") && strings.Contains(m, "wp-cron"):
		le.Message = "ran"
	case strings.Contains(m, ": Main process exited, code=exited, status="):
		_, status, _ := strings.Cut(m, "status=")
		le.Message = "failed (exit " + strings.TrimSuffix(strings.Split(status, "/")[0], ".") + ")"
	case cronNoise.MatchString(m):
		return le, false
	}
	return le, true
}

// foldedEntry is an entry, or a run of the same one: count of them, the
// last at last.
type foldedEntry struct {
	entry ops.LogEntry
	count int
	last  time.Time
}

// foldEntries tidies entries and folds repeats of the same line into the
// first, which says how many there were and until when.
func foldEntries(entries []ops.LogEntry) []foldedEntry {
	var out []foldedEntry
	for _, le := range entries {
		le, ok := tidyEntry(le)
		if !ok {
			continue
		}
		if n := len(out); n > 0 && out[n-1].entry.Source == le.Source && out[n-1].entry.Message == le.Message {
			out[n-1].count++
			out[n-1].last = le.Time
			continue
		}
		out = append(out, foldedEntry{entry: le, count: 1, last: le.Time})
	}
	return out
}

// printLogSummary says first what the entries amount to: errors by
// source, and WP-Cron's runs.
func printLogSummary(f *app.Factory, env, site string, entries []ops.LogEntry) {
	th := f.IO.UI.OutTheme
	head := th.Bold(site) + th.Dim(" "+th.Dot()+" "+env)
	if len(entries) == 0 {
		result(f, "%s %s", head, th.Dim(th.Dot()+" no entries"))
		return
	}
	result(f, "%s", head+th.Dim(fmt.Sprintf(" %s %d entries since %s", th.Dot(), len(entries), entries[0].Time.Local().Format("Jan _2 15:04"))))
	errs, warns := map[string]int{}, map[string]int{}
	ran, skipped, failed := 0, 0, 0
	for _, le := range entries {
		i := slices.Index(ops.Levels, le.Level)
		switch {
		case i >= 0 && i <= 3:
			errs[le.Source]++
		case i == 4:
			warns[le.Source]++
		}
		if t, ok := tidyEntry(le); ok && le.Source == "cron" {
			switch {
			case strings.HasPrefix(t.Message, "skipped"):
				skipped++
			case t.Message == "ran":
				ran++
			case strings.HasPrefix(t.Message, "failed"):
				failed++
			}
		}
	}
	var parts []string
	for _, src := range []struct{ key, name string }{{"php", "PHP"}, {"nginx", "nginx"}} {
		p := th.OK() + " no " + src.name + " errors"
		if n := errs[src.key]; n > 0 {
			p = th.Fail() + " " + plural(n, src.name+" error")
		}
		if n := warns[src.key]; n > 0 {
			p += " " + th.Dim("("+plural(n, "warning")+")")
		}
		parts = append(parts, p)
	}
	switch {
	case failed > 0:
		parts = append(parts, th.Fail()+" "+plural(failed, "WP-Cron run")+" failed")
	case skipped > 0 && ran == 0:
		parts = append(parts, th.Warn()+" WP-Cron skipped "+plural(skipped, "time")+": WordPress isn't installed")
	case ran > 0:
		parts = append(parts, th.Dim("WP-Cron ran "+plural(ran, "time")))
	}
	result(f, "  %s\n", strings.Join(parts, "   "))
}
