package remote

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/pkg/converge/engine"
	"github.com/roots/trellis-cli/pkg/converge/manifest"
)

func TestLineDiff(t *testing.T) {
	cfg := "[PHP]\nmax_execution_time = 120\nmemory_limit = 256M\nupload_max_filesize = 64M\npost_max_size = 64M\nopcache.enable = 1\n"
	for _, c := range []struct {
		name, a, b string
		want       string
	}{
		{"equal", cfg, cfg, ""},
		{"one line changed", cfg, strings.Replace(cfg, "256M", "512M", 1), `@@ -1,5 +1,5 @@
 [PHP]
 max_execution_time = 120
-memory_limit = 256M
+memory_limit = 512M
 upload_max_filesize = 64M
 post_max_size = 64M`},
		{"appended", "a\nb\n", "a\nb\nc\n", `@@ -1,2 +1,3 @@
 a
 b
+c`},
		{"removed first", "a\nb\nc\n", "b\nc\n", `@@ -1,3 +1,2 @@
-a
 b
 c`},
		{"new file", "", "a\nb\n", `@@ -0,0 +1,2 @@
+a
+b`},
		{"two hunks", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n", "1\nTWO\n3\n4\n5\n6\n7\n8\nNINE\n10\n", `@@ -1,4 +1,4 @@
 1
-2
+TWO
 3
 4
@@ -7,4 +7,4 @@
 7
 8
-9
+NINE
 10`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := lineDiff(c.a, c.b, 2)
			if !ok {
				t.Fatal("too large")
			}
			if s := strings.Join(got, "\n"); s != c.want {
				t.Errorf("diff:\n%s\nwant:\n%s", s, c.want)
			}
		})
	}
}

func TestLineDiffTooLarge(t *testing.T) {
	var a, b strings.Builder
	for i := range 3000 {
		a.WriteString(strings.Repeat("a", i%7) + "\n")
		b.WriteString(strings.Repeat("b", i%5) + "\n")
	}
	if _, ok := lineDiff(a.String(), b.String(), 2); ok {
		t.Error("diffed two 3000-line files with nothing in common")
	}
}

func fileUpdate(path string, mode uint32, current *string, content string, reasons ...string) engine.Action {
	return engine.Action{Op: engine.OpUpdate, Reasons: reasons, Current: current, Resource: manifest.Resource{
		Kind: manifest.KindFile, Name: path, File: &manifest.File{Path: path, Mode: fs.FileMode(mode), Content: content}}}
}

func TestWriteFileDiffs(t *testing.T) {
	old := "memory_limit = 256M\nupload_max_filesize = 64M\n"
	secret := fileUpdate("/srv/www/example.com/shared/.env", 0o640, nil, "<sha256:…>", "content")
	secret.Resource.File.Sensitive = true
	p := &engine.Plan{Actions: []engine.Action{
		fileUpdate("/etc/php/8.4/fpm/conf.d/90-trellis.ini", 0o644, &old, "memory_limit = 512M\nupload_max_filesize = 64M\n", "content"),
		secret,
		fileUpdate("/etc/private.conf", 0o600, nil, "x", "content"),
		fileUpdate("/etc/mode-only", 0o644, nil, "", "mode 0600 → 0644"),
	}}
	var out strings.Builder
	writeFileDiffs(&out, p, style(false), false)
	want := `  /etc/php/8.4/fpm/conf.d/90-trellis.ini
    @@ -1,2 +1,2 @@
    -memory_limit = 256M
    +memory_limit = 512M
     upload_max_filesize = 64M

  /srv/www/example.com/shared/.env  content changed (contains secrets, not shown)

  /etc/private.conf  content changed (not world-readable, not shown)

  /etc/mode-only  mode 0600 → 0644

`
	if out.String() != want {
		t.Errorf("diffs:\n%s\nwant:\n%s", out.String(), want)
	}
}

// A template change across sites is shown once, and a long plan is cut short.
func TestWriteFileDiffsGroupsAndLimits(t *testing.T) {
	var p engine.Plan
	for i := range 3 {
		// The same change at a different line in each site's config.
		before := strings.Repeat("# site\n", i*5)
		old := before + "listen 443;\n"
		p.Actions = append(p.Actions, fileUpdate(fmt.Sprintf("/etc/nginx/sites/site%d.conf", i), 0o644, &old, before+"listen 443 quic;\n", "content"))
	}
	for i := range 8 {
		cur := fmt.Sprintf("v%d\n", i)
		p.Actions = append(p.Actions, fileUpdate(fmt.Sprintf("/etc/other%d.conf", i), 0o644, &cur, "new\n", "content"))
	}
	var out strings.Builder
	writeFileDiffs(&out, &p, style(false), false)
	got := out.String()
	for _, want := range []string{
		"  /etc/nginx/sites/site0.conf and 2 other files with the same change\n",
		"  …and 4 more files (-v shows all)\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "site1.conf\n") || strings.Contains(got, "other4.conf") {
		t.Errorf("shown more than once or past the limit:\n%s", got)
	}
	out.Reset()
	writeFileDiffs(&out, &p, style(false), true)
	if !strings.Contains(out.String(), "/etc/other7.conf") {
		t.Errorf("-v doesn't show every file:\n%s", out.String())
	}
}

func TestLineDiffNewlineAtEndOfFile(t *testing.T) {
	got, _ := lineDiff("a\nb", "a\nb\n", 2)
	want := `@@ -1,2 +1,2 @@
 a
-b
\ No newline at end of file
+b`
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("diff:\n%s\nwant:\n%s", s, want)
	}
}

// Server files can't send escape sequences to the admin's terminal.
func TestDiffShowsControlCharacters(t *testing.T) {
	cur := "a\r\n\x1b]52;c;ZXZpbA==\x07\n"
	p := &engine.Plan{Actions: []engine.Action{fileUpdate("/etc/x", 0o644, &cur, "a\n", "content")}}
	var out strings.Builder
	writeFileDiffs(&out, p, style(true), false)
	got := out.String()
	if strings.Contains(got, "\r") || strings.Contains(got, "\x1b]") || strings.Contains(got, "\x07") {
		t.Errorf("control characters reach the terminal: %q", got)
	}
	if !strings.Contains(got, "-a^M") || !strings.Contains(got, "^[]52;c;ZXZpbA==^G") {
		t.Errorf("control characters not shown: %q", got)
	}
	if got := visible("allow \u202eyrtne"); got != `allow \u202eyrtne` {
		t.Errorf("bidi override shown as %q", got)
	}
}
