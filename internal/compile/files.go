package compile

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/roots/trellis-cli/v2/internal/config"
	m "github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/overlay"
	"github.com/roots/trellis-cli/v2/internal/secrets"
	"github.com/roots/trellis-cli/v2/internal/stack/php"
	"github.com/roots/trellis-cli/v2/internal/templates"
)

var (
	quadletInstallRe = regexp.MustCompile(`(?m)^\s*\[Install\]\s*$`)
	quadletSuffixes  = []string{".container", ".volume", ".network", ".pod", ".kube", ".image", ".build"}
)

var movedLocations = map[string]string{
	"nginx/http.d":   "server/files/etc/nginx/conf.d/",
	"nginx/sites":    "server/files/etc/nginx/includes.d/<site>/",
	"php/conf.d":     "server/files/etc/php/<version>/fpm/conf.d/",
	"mariadb/conf.d": "server/files/etc/mysql/mariadb.conf.d/",
	"systemd":        "server/files/etc/systemd/system/<unit>.d/",
}

// serverFiles delegates OS/systemd rules to Layer 1 overlay/v1 while
// registering Trellis-specific rules (nginx, php, mysql, fail2ban) and
// rendering .tmpl files.
func (b *builder) serverFiles() {
	if b.in.Project == nil {
		return
	}
	b.checkServerDir()

	// Register Layer 2/3 path rules onto the Layer 1 overlay compiler.
	b.hb.AddPathRule(b.trellisPathRule)

	roots := []string{"server/files", "server/env/" + b.env.Name + "/files"}
	files, errs := overlay.CollectLayers(b.in.Project, roots, func(dest, src string, raw []byte, execBit bool) (overlay.File, bool, error) {
		dest = strings.TrimSuffix(dest, ".tmpl")
		var site *config.Site
		if rest, ok := strings.CutPrefix(dest, "/etc/nginx/includes.d/"); ok {
			siteName, _, _ := strings.Cut(rest, "/")
			if site = b.findSite(siteName); site == nil {
				return overlay.File{}, false, nil // skip includes for absent site
			}
		}
		data := raw
		sensitive := false
		if strings.HasSuffix(src, ".tmpl") {
			rendered, sens, err := b.renderUserFile(src, string(raw), site)
			if err != nil {
				return overlay.File{}, false, err
			}
			data = []byte(rendered)
			sensitive = sens
		}
		return overlay.File{Dest: dest, Source: src, Data: data, Executable: execBit, Sensitive: sensitive}, true, nil
	})
	b.errs = append(b.errs, errs...)
	b.hb.ApplyOverlay(files, Providers().OwnedPathsFn())
}

// trellisPathRule extends overlay/v1 with Trellis-specific rules (nginx, PHP,
// MariaDB, fail2ban, and optional Podman Quadlets).
func (b *builder) trellisPathRule(dest string, data []byte) (overlay.RuleResult, error) {
	dir, name := path.Split(dest)
	switch {
	case strings.HasPrefix(dest, "/etc/nginx/"):
		return overlay.RuleResult{
			Matched: true,
			Phase:   m.PhaseFiles,
			Group:   "www-data",
			Notify:  []m.Notify{nginxReload},
		}, nil

	case strings.HasPrefix(dest, "/etc/php/"):
		if !php.Used(b.env.Sites) {
			return overlay.RuleResult{Matched: true}, errors.New("no site on this server runs PHP")
		}
		v := php.Version(b.env)
		version, rest, _ := strings.Cut(strings.TrimPrefix(dest, "/etc/php/"), "/")
		if version != v {
			return overlay.RuleResult{Matched: true}, fmt.Errorf("PHP is %s on this server; use /etc/php/%s/", v, v)
		}
		r := overlay.RuleResult{Matched: true, Phase: m.PhaseFiles}
		if strings.HasPrefix(rest, "fpm/") || strings.HasPrefix(rest, "mods-available/") {
			r.Notify = []m.Notify{php.Reload(b.env)}
		}
		return r, nil

	case strings.HasPrefix(dest, "/etc/mysql/"):
		r := overlay.RuleResult{Matched: true, Phase: m.PhaseFiles, Group: "mysql"}
		if b.env.LocalDB() {
			r.Notify = []m.Notify{mariadbRestart}
		}
		return r, nil

	case strings.HasPrefix(dest, "/etc/fail2ban/"):
		return overlay.RuleResult{
			Matched: true,
			Phase:   m.PhaseFiles,
			Notify:  []m.Notify{fail2banReload},
		}, nil

	case dir == "/etc/containers/systemd/" && slices.ContainsFunc(quadletSuffixes, func(s string) bool { return strings.HasSuffix(name, s) }):
		r := overlay.RuleResult{
			Matched:  true,
			Phase:    m.PhaseFiles,
			Notify:   []m.Notify{daemonReload},
			Packages: []string{"podman"},
		}
		if strings.HasSuffix(name, ".container") {
			unit := strings.TrimSuffix(name, ".container") + ".service"
			r.DefinesUnit = unit
			r.Notify = append(r.Notify, m.RestartUnit(unit))
			if quadletInstallRe.Match(data) {
				u := m.NewUnit(unit, nil, true)
				r.EmitUnit = &u
			}
		}
		return r, nil
	}
	return overlay.RuleResult{}, nil
}

func (b *builder) checkServerDir() {
	entries, err := fs.ReadDir(b.in.Project, "server")
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, "."), name == "files", name == "ejected":
		case name == "env":
			b.checkEnvDir()
		default:
			moved := false
			for _, old := range slices.Sorted(maps.Keys(movedLocations)) {
				if (old == name || strings.HasPrefix(old, name+"/")) && exists(b.in.Project, "server/"+old) {
					b.Errorf("server/%s/: moved to %s", old, movedLocations[old])
					moved = true
				}
			}
			if !moved {
				b.Errorf("server/%s: unknown location (server/ holds files/, env/<environment>/files/ and ejected/)", name)
			}
		}
	}
}

func exists(fsys fs.FS, p string) bool {
	_, err := fs.Stat(fsys, p)
	return err == nil
}

func (b *builder) checkEnvDir() {
	envs, _ := fs.ReadDir(b.in.Project, "server/env")
	for _, e := range envs {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if len(b.in.Environments) > 0 && !slices.Contains(b.in.Environments, name) {
			b.Errorf("server/env/%s: no environment named %q in trellis.yml", name, name)
			continue
		}
		inner, _ := fs.ReadDir(b.in.Project, "server/env/"+name)
		for _, f := range inner {
			if f.Name() != "files" && !strings.HasPrefix(f.Name(), ".") {
				b.Errorf("server/env/%s/%s: unknown location (server/env/%s/ holds files/)", name, f.Name(), name)
			}
		}
	}
}

func (b *builder) renderUserFile(src, content string, site *config.Site) (string, bool, error) {
	sensitive := false
	funcs := template.FuncMap{"secret": func(p string) (string, error) {
		sensitive = true
		v, err := secrets.Resolve(b.in.Secrets, "secret:"+p)
		if err != nil {
			return "", fmt.Errorf("secret %q: %w", p, err)
		}
		return v, nil
	}}
	t, err := templates.ParseFuncs(src, content, funcs)
	if err != nil {
		return "", false, err
	}
	out, err := templates.Execute(t, map[string]any{
		"Env": b.env.Name, "Host": b.env.Host, "Server": b.env.Server, "Sites": b.env.Sites, "Site": site,
	})
	return out, sensitive, err
}

func (b *builder) commands() {
	for _, c := range b.env.Server.Commands {
		name := c.CommandName()
		h := sha256.New()
		for _, on := range c.On {
			watched := b.watched(on)
			if len(watched) == 0 {
				b.Errorf("commands %s: on: %s matches no file Trellis manages (ship it under server/files/)", name, on)
			}
			for _, r := range watched {
				fmt.Fprintf(h, "%s\x00%s\n", r.Name, r.Digest())
			}
		}
		inputs := ""
		if len(c.On) > 0 {
			inputs = hex.EncodeToString(h.Sum(nil))
		}
		env := map[string]string{}
		for _, k := range slices.Sorted(maps.Keys(c.Env)) {
			env[k] = b.Secret(c.Env[k], "commands."+name+".env."+k)
		}
		b.Add(m.NewExec("user:"+name, []string{"/bin/sh", "-c", c.Run}, inputs).WithEnv(env))
	}
}

func (b *builder) watched(p string) []m.Resource {
	dir := strings.TrimSuffix(p, "/") + "/"
	var out []m.Resource
	for _, r := range b.hb.Manifest().Resources {
		if r.Kind != m.KindFile && r.Kind != m.KindDownload {
			continue
		}
		if r.Name == p || strings.HasPrefix(r.Name, dir) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, c m.Resource) int { return strings.Compare(a.Name, c.Name) })
	return out
}

func (b *builder) findSite(name string) *config.Site {
	for i := range b.env.Sites {
		if b.env.Sites[i].Name == name {
			return &b.env.Sites[i]
		}
	}
	return nil
}
