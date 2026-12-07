package cli

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/ops"
	"github.com/roots/trellis-cli/v2/internal/providers/acme"
	"github.com/roots/trellis-cli/v2/internal/providers/mariadb"
	"github.com/roots/trellis-cli/v2/internal/ui"
)

// A plan is something to approve, so it's shown by what it does: changes
// grouped by kind, what restarts said outright, and big groups summed up.
// Every resource is listed with --verbose; --json has everything.

// planGroups, in the order they're shown.
var planGroups = []string{"Packages", "Files", "Services", "Databases", "HTTPS", "Commands"}

// collapseAt is how many changes a group lists before it sums them up.
const collapseAt = 8

// planItem is one change as a plan shows it.
type planItem struct {
	op         string // +, ~, -, ↻ (restart), ▸ (a command runs)
	area, name string // where (nginx, php, a site…) and what
	note       string
	diff       string // optional unified diff for non-sensitive text files
}

// planGroup groups a plan's actions, and adds what restarts.
func planView(p *engine.Plan) map[string][]planItem {
	groups := map[string][]planItem{}
	installed := map[string]bool{}
	for _, a := range p.Actions {
		if a.Resource.Kind == manifest.KindPackage && a.Op == engine.OpCreate {
			installed[a.Resource.Name] = true
		}
	}
	for _, a := range p.Actions {
		// The engine starts these in this run rather than restarting them.
		if a.Resource.Kind == manifest.KindUnit && (a.Op == engine.OpCreate || slices.Contains(a.Reasons, "start")) {
			installed[unitName(a.Resource.Unit.Unit)] = true
		}
	}
	restarts := map[string]manifest.UnitAction{}
	var units []string
	for _, a := range p.Actions {
		r := a.Resource
		op := map[engine.Op]string{engine.OpCreate: "+", engine.OpUpdate: "~", engine.OpRemove: "-", engine.OpPrune: "-", engine.OpRun: "▸"}[a.Op]
		note := reasonNote(a)
		switch r.Kind {
		case manifest.KindPackage:
			groups["Packages"] = append(groups["Packages"], planItem{op: op, name: r.Describe(), note: note})
		case manifest.KindFile:
			area, name := fileArea(r.File.Path)
			groups["Files"] = append(groups["Files"], planItem{op: op, area: area, name: name, note: note, diff: a.Diff})
		case manifest.KindDownload:
			area, name := fileArea(r.Download.Path)
			if r.Download.SHA256 == "" && len(r.Download.Arch) == 0 {
				note = strings.TrimPrefix(note+", not pinned", ", ")
			}
			groups["Files"] = append(groups["Files"], planItem{op: op, area: area, name: name, note: note})
		case manifest.KindUnit:
			groups["Services"] = append(groups["Services"], planItem{op: op, name: unitName(r.Unit.Unit), note: note})
		case mariadb.KindDatabase:
			groups["Databases"] = append(groups["Databases"], planItem{op: op, name: r.Name, note: note})
		case mariadb.KindUser:
			user, _, _ := strings.Cut(r.Name, "@")
			groups["Databases"] = append(groups["Databases"], planItem{op: op, name: "user " + user, note: note})
		case acme.KindCert:
			var cs acme.CertSpec
			_ = r.DecodeSpec(&cs)
			name := r.Name
			if len(cs.Domains) > 0 {
				name = strings.Join(cs.Domains, ", ")
			}
			groups["HTTPS"] = append(groups["HTTPS"], planItem{op: op, name: name, note: strings.TrimPrefix(note+", "+cs.Provider, ", ")})
		case manifest.KindExec:
			groups["Commands"] = append(groups["Commands"], planItem{op: "▸", name: r.Name, note: note})
		default:
			if r.Kind.IsExtension() {
				g := extensionGroup(r)
				groups[g] = append(groups[g], planItem{op: op, area: r.Kind.Namespace(), name: r.Name, note: note})
			}
		}
		if a.Op == engine.OpRemove || a.Op == engine.OpPrune {
			continue
		}
		for _, n := range r.Notify {
			if n.Unit == "" || installed[unitName(n.Unit)] {
				continue // a new package's daemon starts, not restarts
			}
			if _, ok := restarts[n.Unit]; !ok {
				units = append(units, n.Unit)
			}
			if restarts[n.Unit] != manifest.Restart {
				restarts[n.Unit] = n.Action
			}
		}
	}
	var restart, reload []string
	for _, u := range units {
		if restarts[u] == manifest.Restart {
			restart = append(restart, unitName(u))
		} else {
			reload = append(reload, unitName(u))
		}
	}
	var says []string
	if len(restart) > 0 {
		says = append(says, "restarts "+strings.Join(restart, ", "))
	}
	if len(reload) > 0 {
		says = append(says, "reloads "+strings.Join(reload, ", "))
	}
	if len(says) > 0 {
		groups["Services"] = append(groups["Services"], planItem{op: "↻", name: strings.Join(says, " · ")})
	}
	return groups
}

// reasonNote is why something changes, when it isn't the obvious reason
// (a file's content, something missing).
func reasonNote(a engine.Action) string {
	var notes []string
	for _, r := range a.Reasons {
		switch r {
		case "content", "missing", "never ran", "absent":
		default:
			notes = append(notes, r)
		}
	}
	return strings.Join(notes, ", ")
}

func unitName(unit string) string { return strings.TrimSuffix(unit, ".service") }

// fileArea is where a file belongs, as people think of it (nginx, php, a
// site's files, someone's keys), and its name there.
func fileArea(p string) (area, name string) {
	prefixes := []struct{ dir, area string }{
		{"/etc/nginx/", "nginx"}, {"/etc/mysql/", "mariadb"}, {"/etc/fail2ban/", "fail2ban"},
		{"/etc/ssh/", "ssh"}, {"/etc/systemd/system/", "systemd"}, {"/etc/systemd/", "systemd"},
		{"/etc/apt/keyrings/", "apt"}, {"/etc/apt/", "apt"}, {"/etc/sudoers.d/", "sudo"},
		{"/etc/logrotate.d/", "logrotate"}, {"/usr/local/bin/", "tools"}, {"/etc/letsencrypt/", "certbot"},
	}
	switch {
	case strings.HasPrefix(p, "/etc/php/"):
		// /etc/php/8.4/fpm/pool.d/example.com.conf: fpm/pool.d/…
		rest := strings.TrimPrefix(p, "/etc/php/")
		if _, after, ok := strings.Cut(rest, "/"); ok {
			rest = after
		}
		return "php", rest
	case strings.HasSuffix(p, "/.ssh/authorized_keys"):
		user := path.Base(path.Dir(path.Dir(p)))
		if p == "/root/.ssh/authorized_keys" {
			user = "root"
		}
		return "keys", user
	case strings.HasPrefix(p, "/srv/www/"):
		site, rest, _ := strings.Cut(strings.TrimPrefix(p, "/srv/www/"), "/")
		for _, d := range []string{"current/", "shared/"} {
			rest = strings.TrimPrefix(rest, d)
		}
		return site, rest
	case p == "/etc/nftables.conf":
		return "firewall", "nftables.conf"
	case strings.HasPrefix(p, "/etc/sysusers.d/") || strings.HasPrefix(p, "/etc/tmpfiles.d/"):
		return "systemd", strings.TrimPrefix(p, "/etc/")
	}
	for _, x := range prefixes {
		if strings.HasPrefix(p, x.dir) {
			return x.area, strings.TrimPrefix(p, x.dir)
		}
	}
	if rest, ok := strings.CutPrefix(p, "/etc/"); ok {
		if dir, name, ok := strings.Cut(rest, "/"); ok {
			return strings.TrimSuffix(dir, ".d"), name
		}
	}
	return path.Dir(p), path.Base(p)
}

// extensionGroup maps a core/v1 extension resource's Group metadata (or
// provider namespace) to a display plan group.
func extensionGroup(r manifest.Resource) string {
	switch strings.ToLower(r.Group) {
	case "database", "databases":
		return "Databases"
	case "https", "tls", "certs":
		return "HTTPS"
	case "firewall", "files":
		return "Files"
	case "services":
		return "Services"
	case "packages":
		return "Packages"
	case "commands":
		return "Commands"
	case "":
		return titleCase(r.Kind.Namespace())
	default:
		return titleCase(r.Group)
	}
}

func titleCase(s string) string {
	if s == "" {
		return "Other"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// orderedGroups returns planGroups followed by any extra groups in sorted order.
func orderedGroups(groups map[string][]planItem) []string {
	out := slices.Clone(planGroups)
	var extra []string
	for g := range groups {
		if !slices.Contains(planGroups, g) {
			extra = append(extra, g)
		}
	}
	slices.Sort(extra)
	return append(out, extra...)
}

// printPlan prints one environment's plan.
func printPlan(f *app.Factory, t *ops.Target, showDiff bool) {
	th := f.IO.UI.OutTheme
	p := t.Plan
	gen := "first apply"
	switch {
	case p.Generation > 1 && p.Empty(): // applying it makes no new generation
		gen = fmt.Sprintf("generation %d", p.Generation-1)
	case p.Generation > 1:
		gen = fmt.Sprintf("generation %d → %d", p.Generation-1, p.Generation)
	}
	meta := fmt.Sprintf(" %s %s %s %s", th.Dot(), t.Server, th.Dot(), gen)
	if !p.Empty() {
		meta += fmt.Sprintf(" %s plan %s", th.Dot(), p.Hash())
	}
	head := th.Bold(t.Environment) + th.Dim(meta)
	if p.Empty() {
		result(f, "%s", head)
		result(f, "  %s no changes %s", th.OK(), th.Dim(fmt.Sprintf("(%d up to date)", p.Unchanged)))
	} else {
		result(f, "%s\n", head)
		groups := planView(p)
		for _, g := range orderedGroups(groups) {
			for i, line := range groupLines(f, groups[g], showDiff) {
				label := ""
				if i == 0 {
					label = g
				}
				result(f, "  %s %s", th.Bold(ui.Pad(label, 10)), line)
			}
		}
		result(f, "  %s %s", strings.Repeat(" ", 10), th.Dim(fmt.Sprintf("%d unchanged", p.Unchanged)))
	}
	for _, w := range p.Warnings {
		result(f, "%s", problem(f, false, w))
	}
}

// groupLines are a group's lines: each change, or a summary of many.
func groupLines(f *app.Factory, items []planItem, showDiff bool) []string {
	th := f.IO.UI.OutTheme
	if len(items) == 0 {
		return nil
	}
	sym := func(op string) string {
		switch op {
		case "+":
			return th.Add()
		case "~":
			return th.Change()
		case "-":
			return th.Remove()
		case "↻":
			return th.Restart()
		}
		if th.Unicode {
			return th.Cyan("▸")
		}
		return th.Cyan(">")
	}
	hasDiffs := showDiff && slices.ContainsFunc(items, func(it planItem) bool { return it.diff != "" })
	if len(items) > collapseAt && !f.IO.UI.Verbose && !hasDiffs {
		return summaryLines(f, items, sym)
	}
	items = merge(items)
	width := 0
	for _, it := range items {
		width = max(width, min(ui.Width(it.area), 10))
	}
	var lines []string
	for _, it := range items {
		prefix := sym(it.op) + " "
		if width > 0 {
			prefix += ui.Pad(it.area, width) + "  "
		}
		names := []string{it.name}
		if it.area == "" && it.op != "↻" {
			names = wrapJoin(strings.Split(it.name, ", "), ", ", 60-ui.Width(it.note))
		}
		for i, n := range names {
			line := prefix + n
			if i > 0 {
				line = strings.Repeat(" ", ui.Width(prefix)) + n
			}
			if i == len(names)-1 && it.note != "" {
				line += "  " + th.Dim(it.note)
			}
			lines = append(lines, line)
		}
		if showDiff && it.diff != "" {
			indent := strings.Repeat(" ", ui.Width(prefix))
			for _, dl := range renderDiffLines(th, it.diff) {
				lines = append(lines, indent+dl)
			}
		}
	}
	return lines
}

// renderDiffLines formats a unified diff using Theme colors and a subtle gutter.
func renderDiffLines(th ui.Theme, diff string) []string {
	gutter := th.Dim("| ")
	if th.Unicode {
		gutter = th.Dim("│ ")
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(diff, "\n"), "\n") {
		if strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") {
			continue
		}
		switch {
		case strings.HasPrefix(line, "@@ "):
			lines = append(lines, gutter+th.Cyan(line))
		case strings.HasPrefix(line, "+"):
			lines = append(lines, gutter+th.Green(line))
		case strings.HasPrefix(line, "-"):
			lines = append(lines, gutter+th.Red(line))
		default:
			lines = append(lines, gutter+th.Dim(line))
		}
	}
	return lines
}

// merge joins changes without an area that change the same way: "~
// nginx, php8.4-fpm  enable, start".
func merge(items []planItem) []planItem {
	var out []planItem
	for _, it := range items {
		if it.area == "" && it.op != "↻" {
			if i := slices.IndexFunc(out, func(o planItem) bool { return o.area == "" && o.op == it.op && o.note == it.note }); i >= 0 {
				out[i].name += ", " + it.name
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

// summaryLines sum up a big group: how many of each change, and where.
func summaryLines(f *app.Factory, items []planItem, sym func(string) string) []string {
	th := f.IO.UI.OutTheme
	counts := map[string]int{}
	areas := map[string]int{}
	var order []string
	var restarts []string
	for _, it := range items {
		if it.op == "↻" {
			restarts = append(restarts, sym(it.op)+" "+it.name)
			continue
		}
		counts[it.op]++
		key := it.area
		if key == "" {
			key = it.name
		}
		if areas[key] == 0 {
			order = append(order, key)
		}
		areas[key]++
	}
	var parts []string
	for _, op := range []string{"+", "~", "-", "▸"} {
		if n := counts[op]; n > 0 {
			word := map[string]string{"+": "new", "~": "changed", "-": "removed", "▸": "to run"}[op]
			parts = append(parts, fmt.Sprintf("%s %d %s", sym(op), n, word))
		}
	}
	lines := []string{strings.Join(parts, "  ")}
	if items[0].area == "" {
		// Packages: the ones people know, and how many more.
		names := slices.Clone(order)
		slices.SortStableFunc(names, func(a, b string) int { return cmp.Compare(notable(a), notable(b)) })
		shown := names[:min(5, len(names))]
		text := strings.Join(shown, ", ")
		if more := len(names) - len(shown); more > 0 {
			text += fmt.Sprintf(" and %d more", more)
		}
		lines[0] += th.Dim(": " + text)
		return append(lines, restarts...)
	}
	slices.SortStableFunc(order, func(a, b string) int { return cmp.Compare(areas[b], areas[a]) })
	var where []string
	for _, a := range order {
		if areas[a] > 1 {
			where = append(where, fmt.Sprintf("%s %d", a, areas[a]))
		} else {
			where = append(where, a)
		}
	}
	for _, l := range wrapJoin(where, " · ", 64) {
		lines = append(lines, th.Dim(l))
	}
	return append(lines, restarts...)
}

// wrapJoin joins items with sep into lines of at most width columns,
// breaking only between items (the separator ends the line before).
func wrapJoin(items []string, sep string, width int) []string {
	var lines []string
	cur := ""
	for _, it := range items {
		switch {
		case cur == "":
			cur = it
		case ui.Width(cur+sep+it) > width:
			lines = append(lines, cur+strings.TrimRight(sep, " "))
			cur = it
		default:
			cur += sep + it
		}
	}
	return append(lines, cur)
}

// notable orders packages by how well people know them: servers first.
func notable(pkg string) int {
	for i, p := range []string{"nginx", "php", "mariadb-server", "fail2ban", "certbot", "nftables", "redis", "memcached"} {
		if pkg == p || strings.HasPrefix(pkg, p) && strings.HasSuffix(pkg, "-fpm") {
			return i
		}
	}
	return 100
}

// planSummary sums up what a plan changed, for a step's line: "1 package ·
// 3 files · reloaded nginx".
func planSummary(p *engine.Plan) string {
	groups := planView(p)
	var parts []string
	nouns := map[string][2]string{
		"Packages": {"package", "packages"}, "Files": {"file", "files"}, "Databases": {"database change", "database changes"},
		"HTTPS": {"certificate", "certificates"}, "Commands": {"command", "commands"}, "Services": {"service", "services"},
	}
	var restarted string
	for _, g := range orderedGroups(groups) {
		n := 0
		for _, it := range groups[g] {
			if it.op == "↻" {
				restarted = strings.NewReplacer("restarts", "restarted", "reloads", "reloaded").Replace(it.name)
				continue
			}
			n++
		}
		if n == 0 {
			continue
		}
		noun := strings.ToLower(g)
		if pair, ok := nouns[g]; ok {
			noun = pair[1]
			if n == 1 {
				noun = pair[0]
			}
		}
		parts = append(parts, fmt.Sprintf("%d %s", n, noun))
	}
	if restarted != "" {
		parts = append(parts, restarted)
	}
	return strings.Join(parts, " · ")
}

// eventText describes an apply event as it happens, for a step's line.
func eventText(e engine.Event) string {
	first, _, _ := strings.Cut(e.Target, " ")
	switch e.Op {
	case "install":
		names := strings.Fields(e.Target)
		if len(names) == 1 {
			return "installing " + names[0]
		}
		return fmt.Sprintf("installing %d packages", len(names))
	case "fetch":
		return "downloading " + e.Target
	case "notify":
		verb := "reloading "
		if e.Message == string(manifest.Restart) {
			verb = "restarting "
		}
		return verb + unitName(e.Target)
	case "start":
		return "starting " + unitName(e.Target)
	case "issue":
		return "getting a certificate for " + e.Message
	case "run":
		if name, _, ok := strings.Cut(e.Target, ": "); ok && !strings.Contains(name, " ") {
			return "running " + name
		}
		return "running " + first
	case "rollback":
		return "restoring " + first
	}
	if strings.HasPrefix(first, "/") {
		area, name := fileArea(first)
		verb := map[string]string{"create": "writing", "update": "updating", "remove": "removing", "prune": "removing"}[e.Op]
		if verb == "" {
			verb = e.Op
		}
		return verb + " " + area + " " + name
	}
	return e.Op + " " + first
}

// actionEvents is how many of a plan's actions an event accounts for.
func actionEvents(e engine.Event) int {
	switch e.Op {
	case "install":
		return len(strings.Fields(e.Target))
	case string(engine.OpCreate), string(engine.OpUpdate), string(engine.OpRemove), string(engine.OpRun), string(engine.OpPrune):
		return 1
	}
	return 0
}
