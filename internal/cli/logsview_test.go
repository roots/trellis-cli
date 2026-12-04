package cli

import (
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/ops"
)

func TestFoldEntries(t *testing.T) {
	at := func(min int) time.Time { return time.Date(2026, 12, 3, 23, min, 0, 0, time.UTC) }
	cron := func(min int, msg string) ops.LogEntry {
		return ops.LogEntry{Time: at(min), Source: "cron", Level: "info", Message: msg}
	}
	var entries []ops.LogEntry
	for _, m := range []int{0, 5, 10} {
		entries = append(entries,
			cron(m, "Starting wp-cron-example-com.service - WP-Cron for example.com..."),
			cron(m, "wp-cron-example-com.service: Skipped due to 'exec-condition'."),
			cron(m, "Condition check resulted in wp-cron-example-com.service - WP-Cron for example.com being skipped."))
	}
	entries = append(entries,
		ops.LogEntry{Time: at(12), Source: "php", Level: "err", Message: "PHP Fatal error: Uncaught Error"},
		cron(15, "Started wp-cron-example-com.service - WP-Cron for example.com."),
		cron(15, "wp-cron-example-com.service: Main process exited, code=exited, status=1/FAILURE"),
		cron(15, "wp-cron-example-com.service: Failed with result 'exit-code'."),
		cron(15, "wp-cron-example-com.service: Consumed 1.204s CPU time."),
		cron(20, "Finished wp-cron-example-com.service - WP-Cron for example.com."),
		cron(20, "wp-cron-example-com.service: Deactivated successfully."))
	got := foldEntries(entries)
	want := []struct {
		msg   string
		count int
	}{
		{"skipped: WordPress isn't installed (wp core is-installed)", 3},
		{"PHP Fatal error: Uncaught Error", 1},
		{"failed (exit 1)", 1},
		{"ran", 1},
	}
	if len(got) != len(want) {
		t.Fatalf("folded to %+v", got)
	}
	for i, w := range want {
		if got[i].entry.Message != w.msg || got[i].count != w.count {
			t.Errorf("%d: %q ×%d, want %q ×%d", i, got[i].entry.Message, got[i].count, w.msg, w.count)
		}
	}
	if !got[0].last.Equal(at(10)) {
		t.Errorf("last skip at %s", got[0].last)
	}
}
