package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/release"
)

// LogEntry is one entry of a site's (or a server's) logs.
type LogEntry struct {
	Time time.Time `json:"time"`
	// Source is nginx, php, fpm (PHP-FPM itself), cron or access; with
	// --server, the journal's identifier.
	Source string `json:"source"`
	// Level is syslog's: emerg, alert, crit, err, warning, notice, info or
	// debug. A request's is err for 5xx, warning for 4xx, info otherwise.
	Level   string `json:"level"`
	Message string `json:"message"`
	Site    string `json:"site,omitempty"`
	cursor  string
}

// LogOptions narrow what Logs shows.
type LogOptions struct {
	// Lines is how many of the latest entries to show first (0 with
	// Follow: only new ones).
	Lines  int
	Follow bool
	// Since limits entries to a recent span: 30m, 2h, 1d.
	Since string
	// Level shows entries at that level or worse (err, warning, …).
	Level string
	// Grep shows entries whose message matches a regular expression.
	Grep string
	// Access adds the site's requests (its nginx access log).
	Access bool
	// Server shows the whole server's journal instead of one site's.
	Server bool
}

// Levels are syslog's, most severe first: a PRIORITY is an index.
var Levels = []string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}

var sinceRe = regexp.MustCompile(`^([1-9][0-9]*)([smhd])$`)

// Logs emits e's logs for site s (or, with Server, the whole server's),
// the latest Lines oldest first, merged by time; with Follow it then emits
// new entries as they arrive until ctx ends. A site's logs are in the
// journal, tagged for it (nginx's errors, PHP's errors, its WP-Cron), with
// PHP-FPM's own messages about its pool; requests are its nginx access log.
func Logs(ctx context.Context, f *app.Factory, e *config.Environment, s config.Site, o LogOptions, emit func(LogEntry)) error {
	var since time.Duration
	if o.Since != "" {
		m := sinceRe.FindStringSubmatch(o.Since)
		if m == nil {
			return app.Errorf("--since %s: give a span like 30m, 2h or 1d", o.Since)
		}
		n, _ := strconv.Atoi(m[1])
		since = time.Duration(n) * map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	}
	maxPrio := len(Levels) - 1
	if o.Level != "" {
		if maxPrio = slices.Index(Levels, o.Level); maxPrio < 0 {
			return app.Errorf("--level %s: one of %s", o.Level, strings.Join(Levels, ", "))
		}
	}
	if o.Grep != "" {
		if _, err := regexp.Compile(o.Grep); err != nil {
			return app.Errorf("--grep: %v", err)
		}
	}
	if o.Server {
		o.Access = false
	}
	ep, err := f.Endpoint(ctx, e, app.Admin)
	if err != nil {
		return err
	}
	t := ep.Target
	t.RunAs = ""
	run := func(ctx context.Context, argv []string, line func(string)) error {
		var errb bytes.Buffer
		lw := &lineWriter{line: line}
		err := ep.SSH.Interactive(ctx, t, "/", argv, false, nil, lw, &errb)
		lw.flush()
		if err != nil && ctx.Err() == nil {
			return fmt.Errorf("%s: %w: %s", f.ServerLabel(e), err, strings.TrimSpace(errb.String()))
		}
		return nil
	}
	// follow runs a command that doesn't end by itself (journalctl -f,
	// tail -F) until ctx ends. Without a terminal, the server would only
	// notice it has no reader the next time it writes, so its stdin stays
	// open while trellis runs and the server stops it when that closes:
	// on Ctrl-C, and even if trellis is killed. It has a connection of its
	// own: a shared one doesn't reliably pass that on.
	follow := func(ctx context.Context, argv []string, line func(string)) error {
		r, w, err := os.Pipe()
		if err != nil {
			return err
		}
		defer func() { _ = r.Close() }()
		go func() { <-ctx.Done(); _ = w.Close() }()
		var errb bytes.Buffer
		lw := &lineWriter{line: line}
		err = ep.SSH.OwnConnection().Interactive(ctx, t, "/", append([]string{"sh", "-c", untilClosed, "sh"}, argv...), false, r, lw, &errb)
		lw.flush()
		if err != nil && ctx.Err() == nil {
			return fmt.Errorf("%s: %w: %s", f.ServerLabel(e), err, strings.TrimSpace(errb.String()))
		}
		return nil
	}
	src := logSources{site: s, server: o.Server, maxPrio: maxPrio}
	accessLog := path.Join(release.Root, s.Name, "logs", "access.log")

	// What's there already: the journal and the access log at once.
	var (
		entries []LogEntry
		mu      sync.Mutex
		offset  int64
		errs    [2]error
		wg      sync.WaitGroup
	)
	add := func(le LogEntry, ok bool) {
		if ok {
			mu.Lock()
			entries = append(entries, le)
			mu.Unlock()
		}
	}
	history := o.Lines > 0 || !o.Follow
	// The last journal entry read, shown or not: following starts after it.
	cursor := ""
	if history {
		wg.Go(func() {
			errs[0] = run(ctx, journalArgv(src, o, since, ""), func(l string) {
				le, ok := src.journal(l)
				if le.cursor != "" {
					cursor = le.cursor
				}
				add(le, ok)
			})
		})
		if o.Access {
			wg.Go(func() {
				errs[1] = run(ctx, accessArgv(accessLog, o, since, f.Now(), -1), func(l string) {
					if n, ok := strings.CutPrefix(l, "#trellis-offset "); ok {
						offset, _ = strconv.ParseInt(n, 10, 64)
						return
					}
					add(src.access(l))
				})
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return err
			}
		}
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time.Before(entries[j].Time) })
		if len(entries) > o.Lines && o.Lines > 0 {
			entries = entries[len(entries)-o.Lines:]
		}
		for _, le := range entries {
			emit(le)
		}
	}
	if !o.Follow {
		return nil
	}

	// Then what comes, as it comes: from where the history ended.
	if !history && o.Access {
		offset = -2 // the end of the file
	}
	var out sync.Mutex
	send := func(le LogEntry, ok bool) {
		if ok {
			out.Lock()
			emit(le)
			out.Unlock()
		}
	}
	wg.Go(func() {
		errs[0] = follow(ctx, journalArgv(src, o, 0, orNew(cursor)), func(l string) { send(src.journal(l)) })
	})
	if o.Access {
		wg.Go(func() {
			errs[1] = follow(ctx, accessArgv(accessLog, o, 0, f.Now(), offset), func(l string) { send(src.access(l)) })
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// untilClosed runs its arguments in a process group of their own until
// its stdin closes, then stops the whole group (a pipeline included).
// (dash's kill takes -PGID, not -- -PGID.)
const untilClosed = `setsid "$@" & p=$!
cat >/dev/null
kill -TERM -"$p" 2>/dev/null
wait "$p" 2>/dev/null
exit 0`

// orNew is the cursor to follow after: the last one shown, or none (only
// new entries).
func orNew(cursor string) string {
	if cursor == "" {
		return "new"
	}
	return cursor
}

// journalArgv reads the journal: the site's entries (or every one), as
// JSON. after is a cursor to follow from ("new": only new entries; "":
// not following).
func journalArgv(src logSources, o LogOptions, since time.Duration, after string) []string {
	argv := []string{"journalctl", "--no-pager", "-q", "-o", "json",
		"--output-fields=PRIORITY,SYSLOG_IDENTIFIER,_SYSTEMD_UNIT,UNIT,MESSAGE," + config.LogSiteField}
	switch after {
	case "":
		argv = append(argv, "-n", strconv.Itoa(max(o.Lines, 1)))
	case "new":
		argv = append(argv, "-f", "-n", "0")
	default:
		argv = append(argv, "-f", "--after-cursor", after)
	}
	if since > 0 {
		argv = append(argv, "--since", "-"+strconv.Itoa(int(since.Seconds()))+"s")
	}
	if o.Level != "" {
		argv = append(argv, "-p", o.Level)
	}
	if o.Grep != "" {
		argv = append(argv, "--grep", o.Grep)
	}
	if !src.server {
		s := src.site
		argv = append(argv, config.LogSiteField+"="+s.Name,
			"+", "SYSLOG_IDENTIFIER="+s.LogTag("nginx"),
			"+", "SYSLOG_IDENTIFIER="+s.LogTag("php"),
			"+", "SYSLOG_IDENTIFIER=php-fpm")
	}
	return argv
}

// accessHistory prints the access log's last lines ($1: the file; $2:
// only lines from this epoch on, by nginx's $msec, the last field; $3: a
// pattern; $4: how many), as it is now, then the byte offset it ended at.
const accessHistory = `s=$(stat -c %s "$1" 2>/dev/null || echo 0)
head -c "$s" "$1" 2>/dev/null | awk -v t="$2" '$NF+0 >= t+0' | { if [ -n "$3" ]; then grep -E -e "$3"; else cat; fi; } | tail -n "$4"
echo "#trellis-offset $s"`

// accessFollow follows the access log from a byte offset ($2; -2 for its
// end), across rotations, through a pattern ($3).
const accessFollow = `if [ "$2" = -2 ]; then from="-n 0"; else from="-c +$(($2 + 1))"; fi
tail $from -F "$1" 2>/dev/null | { if [ -n "$3" ]; then grep --line-buffered -E -e "$3"; else cat; fi; }`

// accessArgv reads the access log: its history (offset -1), or following
// it from offset.
func accessArgv(file string, o LogOptions, since time.Duration, now time.Time, offset int64) []string {
	if offset == -1 {
		from := "0"
		if since > 0 {
			from = strconv.FormatInt(now.Add(-since).Unix(), 10)
		}
		return []string{"sh", "-c", accessHistory, "sh", file, from, o.Grep, strconv.Itoa(max(o.Lines, 1))}
	}
	return []string{"sh", "-c", accessFollow, "sh", file, strconv.FormatInt(offset, 10), o.Grep}
}

// logSources turns the journal's and the access log's lines into entries.
type logSources struct {
	site    config.Site
	server  bool
	maxPrio int
}

func (src logSources) journal(line string) (LogEntry, bool) {
	var j map[string]any
	if err := json.Unmarshal([]byte(line), &j); err != nil {
		return LogEntry{}, false
	}
	str := func(k string) string {
		switch v := j[k].(type) {
		case string:
			return v
		case []any: // not UTF-8: journald gives the bytes
			b := make([]byte, 0, len(v))
			for _, x := range v {
				if n, ok := x.(float64); ok {
					b = append(b, byte(n))
				}
			}
			return string(b)
		}
		return ""
	}
	le := LogEntry{Message: strings.TrimRight(str("MESSAGE"), "\n"), cursor: str("__CURSOR"), Level: "info"}
	if us, err := strconv.ParseInt(str("__REALTIME_TIMESTAMP"), 10, 64); err == nil {
		le.Time = time.UnixMicro(us)
	}
	if p, err := strconv.Atoi(str("PRIORITY")); err == nil && p >= 0 && p < len(Levels) {
		le.Level = Levels[p]
	}
	ident, unit := str("SYSLOG_IDENTIFIER"), str("UNIT")
	if unit == "" {
		unit = str("_SYSTEMD_UNIT")
	}
	if src.server {
		le.Source = ident
		if le.Source == "" {
			le.Source = strings.TrimSuffix(unit, ".service")
		}
		return le, true
	}
	s := src.site
	le.Site = s.Name
	switch {
	case str(config.LogSiteField) == s.Name:
		le.Source = "cron"
		if !strings.HasPrefix(unit, "wp-cron-") {
			le.Source = strings.TrimSuffix(unit, ".service")
		}
	case ident == s.LogTag("nginx"):
		le.Source = "nginx"
	case ident == s.LogTag("php"):
		le.Source = "php"
	case ident == "php-fpm":
		// PHP-FPM's messages about other sites' pools aren't this site's.
		if strings.Contains(le.Message, "[pool ") && !strings.Contains(le.Message, "[pool "+s.Name+"]") {
			return le, false // its cursor still counts
		}
		le.Source = "fpm"
	default:
		le.Source = ident
	}
	return le, true
}

var (
	timeLocalRe = regexp.MustCompile(`\[(\d{2}/[A-Z][a-z]{2}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4})\]`)
	statusRe    = regexp.MustCompile(`" (\d{3}) `)
)

// access parses a line of nginx's access log (Trellis's format: combined,
// then X-Forwarded-For and $msec).
func (src logSources) access(line string) (LogEntry, bool) {
	if strings.TrimSpace(line) == "" {
		return LogEntry{}, false
	}
	le := LogEntry{Source: "access", Site: src.site.Name, Level: "info", Message: line}
	if i := strings.LastIndexByte(line, ' '); i > 0 {
		if sec, err := strconv.ParseFloat(line[i+1:], 64); err == nil && sec > 1e9 {
			le.Time = time.UnixMicro(int64(sec * 1e6))
			le.Message = line[:i]
		}
	}
	if le.Time.IsZero() { // logged before $msec was added
		if m := timeLocalRe.FindStringSubmatch(line); m != nil {
			le.Time, _ = time.Parse("02/Jan/2006:15:04:05 -0700", m[1])
		}
	}
	if m := statusRe.FindStringSubmatch(line); m != nil {
		switch code, _ := strconv.Atoi(m[1]); {
		case code >= 500:
			le.Level = "err"
		case code >= 400:
			le.Level = "warning"
		}
	}
	if slices.Index(Levels, le.Level) > src.maxPrio {
		return LogEntry{}, false
	}
	return le, true
}

// lineWriter calls line for each complete line written to it.
type lineWriter struct {
	buf  []byte
	line func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.line(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
}

func (w *lineWriter) flush() {
	if len(w.buf) > 0 {
		w.line(string(w.buf))
		w.buf = nil
	}
}
