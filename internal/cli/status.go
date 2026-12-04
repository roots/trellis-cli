package cli

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/ops"
)

func newStatus(f *app.Factory) *cobra.Command {
	return &cobra.Command{
		Use:     "status [env]...",
		Short:   "Show whether servers and sites are OK",
		GroupID: "ship",
		Long: `Shows each environment (every one, unless you name some), all at once:

  each site     what it answers (asked directly of its server, so it works
                before DNS points there), its release, and its certificate
  trellis.yml   whether the server has what it says, and the last apply
  updates       packages waiting, and whether a reboot is needed
  server        its failed units, disks and memory

Below each are the problems that need attention: ✗ is an error, ! a warning.
It exits 1 if there's an error or a server can't be reached. Nothing
changes on servers.`,
		Example:           examples("trellis status", "trellis status production", "trellis status production --json"),
		ValidArgsFunction: completeEnvs(f),
		RunE: func(cmd *cobra.Command, envs []string) error {
			return runStatus(cmd, f, envs)
		},
	}
}

// rootStatus is trellis with no command: the status of every environment
// in a project, and help anywhere else.
func rootStatus(f *app.Factory) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		if _, err := f.Project(); errors.Is(err, config.ErrNotFound) {
			return cmd.Help()
		}
		return runStatus(cmd, f, nil)
	}
}

func runStatus(cmd *cobra.Command, f *app.Factory, envs []string) error {
	p, err := f.Project()
	if err != nil {
		return err
	}
	if len(envs) == 0 {
		envs = p.Config.EnvironmentNames()
	}
	for _, name := range envs {
		if _, err := environment(f, name); err != nil {
			return err
		}
	}
	statuses, err := ops.Status(cmd.Context(), f, envs)
	if err != nil {
		return err
	}
	if f.JSON {
		if err := printJSON(f, map[string]any{"environments": statuses}); err != nil {
			return err
		}
	} else {
		// Environments without a server yet share a line.
		var none []*ops.EnvStatus
		printed := false
		flush := func() {
			if len(none) == 0 {
				return
			}
			if printed {
				result(f, "")
			}
			printNoServer(f, none)
			none, printed = nil, true
		}
		for _, s := range statuses {
			if s.State == ops.StateNoServer {
				none = append(none, s)
				continue
			}
			flush()
			if printed {
				result(f, "")
			}
			printStatus(f, s)
			printed = true
		}
		flush()
	}
	for _, s := range statuses {
		if !s.OK() {
			return app.Exit(app.ExitError)
		}
	}
	return nil
}

// statusRow is one line of an environment's status.
type statusRow struct{ label, text string }

// printNoServer prints environments that have no server yet, on one line.
func printNoServer(f *app.Factory, envs []*ops.EnvStatus) {
	th := f.IO.UI.OutTheme
	names := make([]string, len(envs))
	for i, s := range envs {
		names[i] = s.Environment
	}
	hint := envs[0].Hint
	if len(envs) > 1 {
		hint = "set their hosts in trellis.yml"
	}
	result(f, "%s%s %s", th.Bold(strings.Join(names, ", ")), th.Dim(" "+th.Dot()+" no server yet"), fix(f, hint))
}

// fix is what to do about a problem: → and a command, or a sentence.
func fix(f *app.Factory, hint string) string {
	th := f.IO.UI.OutTheme
	if hint == "" {
		return ""
	}
	return th.Command(th.Arrow() + " " + hint)
}

func printStatus(f *app.Factory, s *ops.EnvStatus) {
	paint := func(code, text string) string {
		if !f.IO.Color() {
			return text
		}
		return code + text + ansiReset
	}
	th := f.IO.UI.OutTheme
	header := paint(ansiBold, s.Environment) + paint(ansiDim, " "+th.Dot()+" "+strings.TrimPrefix(s.Server, "VM "))
	switch s.State {
	case ops.StateNoServer:
		printNoServer(f, []*ops.EnvStatus{s})
		return
	case ops.StateStopped:
		result(f, "%s isn't running %s", header, fix(f, s.Hint))
		return
	case ops.StateUnreachable:
		result(f, "%s", header)
		result(f, "  %s %s", paint(ansiRed, th.Fail()), strings.ReplaceAll(s.Error, "\n", "\n    "))
		if s.Hint != "" {
			result(f, "    %s", fix(f, s.Hint))
		}
		return
	}
	result(f, "%s", header)

	rows := []statusRow{}
	for _, r := range s.Sites {
		rows = append(rows, statusRow{r.Name, siteText(f, r)})
	}
	rows = append(rows, statusRow{ops.SubjectConfig, configText(f, s)}, statusRow{ops.SubjectUpdates, updatesText(s)}, statusRow{ops.SubjectServer, serverText(s)})
	width := 0
	for _, r := range rows {
		width = max(width, utf8.RuneCountInString(r.label))
	}
	for _, r := range rows {
		mark, notes := paint(ansiGreen, "✓"), []ops.Problem{}
		for _, p := range s.Problems {
			if p.Subject != r.label {
				continue
			}
			notes = append(notes, p)
			if p.Level == ops.LevelError {
				mark = paint(ansiRed, "✗")
			} else if len(notes) == 1 {
				mark = paint(ansiYellow, "!")
			}
		}
		if r.label == ops.SubjectConfig && s.Config.Busy != "" {
			mark = paint(ansiDim, "·")
		}
		result(f, "  %s %s  %s", mark, r.label+strings.Repeat(" ", width-utf8.RuneCountInString(r.label)), r.text)
		for _, p := range notes {
			text := p.Message
			if p.Level == ops.LevelError {
				text = paint(ansiRed, text)
			} else {
				text = paint(ansiYellow, text)
			}
			if p.Hint != "" {
				text += " " + fix(f, p.Hint)
			}
			result(f, "    %s  %s", strings.Repeat(" ", width), text)
		}
	}
	if len(s.Records) > 0 {
		result(f, "")
		result(f, "  %s", "To point the domains at this server, set these DNS records:")
		nameWidth := 0
		for _, r := range s.Records {
			nameWidth = max(nameWidth, len(r.Name))
		}
		for _, r := range s.Records {
			result(f, "    %s  %-4s  %s", r.Name+strings.Repeat(" ", nameWidth-len(r.Name)), r.Type, r.Value)
		}
	}
}

func siteText(f *app.Factory, r ops.SiteReport) string {
	var parts []string
	switch resp := r.Response; {
	case resp == nil:
		parts = append(parts, "not checked")
	case resp.Error != "":
		parts = append(parts, "no response")
	default:
		answer := fmt.Sprint(resp.Status)
		if resp.Location != "" {
			loc := resp.Location
			// On the site itself, its path says enough.
			if u, err := url.Parse(loc); err == nil && u.Path != "" && strings.HasPrefix(loc, strings.TrimSuffix(r.URL, "/")) {
				loc = u.RequestURI()
			}
			answer += " → " + loc
		}
		parts = append(parts, answer, shortDuration(time.Duration(resp.Millis)*time.Millisecond))
	}
	switch {
	case r.Mounted:
		parts = append(parts, "your files")
	case r.Release == nil:
		parts = append(parts, "not deployed")
	default:
		d := "release " + r.Release.ID
		if !r.Release.Time.IsZero() {
			d = "released " + ago(f.Now(), r.Release.Time)
			if r.Release.Commit != "" {
				d += " (" + r.Release.Commit + ")"
			}
		}
		parts = append(parts, d)
	}
	if c := r.Certificate; c != nil {
		days := int(c.NotAfter.Sub(f.Now()).Hours() / 24)
		switch {
		case r.HTTPS == config.HTTPSSelfSigned && c.Error == "": // the development CA's: nothing to watch
		case r.HTTPS == config.HTTPSSelfSigned:
			parts = append(parts, "self-signed certificate")
		case c.Error == "":
			parts = append(parts, fmt.Sprintf("certificate valid for %d days", days))
		}
	}
	return strings.Join(parts, " · ")
}

func configText(f *app.Factory, s *ops.EnvStatus) string {
	var parts []string
	if c := s.Config; c.Busy != "" {
		parts = append(parts, c.Busy)
	}
	if s.Applied == nil {
		parts = append(parts, "not applied")
	} else {
		t := fmt.Sprintf("generation %d", s.Applied.Generation)
		if !s.Applied.Time.IsZero() {
			t += ", applied " + ago(f.Now(), s.Applied.Time)
		}
		parts = append(parts, t)
	}
	if s.Config.Checked && s.Config.Changes == 0 {
		parts = append(parts, "no changes")
	}
	return strings.Join(parts, " · ")
}

func updatesText(s *ops.EnvStatus) string {
	u := s.Updates
	if len(u.Waiting) == 0 {
		return "none waiting"
	}
	t := fmt.Sprintf("%d waiting", len(u.Waiting))
	switch u.Automatic {
	case config.UpdatesAll:
		t += ", installed automatically"
	case config.UpdatesDistro:
		t += ", security fixes installed automatically"
	}
	return t
}

func serverText(s *ops.EnvStatus) string {
	sys := s.System
	parts := []string{ops.OSName(sys.OS), "up " + span(time.Duration(sys.Uptime)*time.Second)}
	for _, d := range sys.Disks {
		if d.Size == 0 {
			continue
		}
		label := "disk"
		if d.Path != "/" {
			label = d.Path
		}
		parts = append(parts, fmt.Sprintf("%s %d%% full", label, 100-int(d.Free*100/d.Size)))
	}
	if m := sys.Memory; m.Total > 0 {
		parts = append(parts, fmt.Sprintf("%s of %s memory free", ops.Bytes(m.Available), ops.Bytes(m.Total)))
	}
	return strings.Join(parts, " · ")
}

// shortDuration is a response time: 182ms, 1.4s.
func shortDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

// ago is how long before now t was: 3 days ago.
func ago(now, t time.Time) string {
	d := now.Sub(t)
	if d < time.Minute {
		return "just now"
	}
	return span(d) + " ago"
}

// span is a length of time in its largest unit: 3 days, 2 hours.
func span(d time.Duration) string {
	n, unit := int(d.Minutes()), "minute"
	switch {
	case d >= 48*time.Hour:
		n, unit = int(d.Hours()/24), "day"
	case d >= 2*time.Hour:
		n, unit = int(d.Hours()), "hour"
	}
	n = cmp.Or(n, 1)
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}
