package deploy_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/deploy"
	"github.com/roots/trellis-cli/v2/internal/stack/wordpress"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func entries(t *testing.T, data []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = string(b)
	}
}

func TestBuildPacksTheCommitNotTheWorkingTree(t *testing.T) {
	repo, bin := t.TempDir(), t.TempDir()
	write(t, filepath.Join(repo, "site/composer.json"), `{}`)
	write(t, filepath.Join(repo, "site/web/app/themes/t/style.css"), "committed")
	write(t, filepath.Join(repo, "site/web/app/themes/t/resources/app.scss"), "source")
	write(t, filepath.Join(repo, "site/resources/keep.txt"), "not under themes")
	write(t, filepath.Join(repo, "README.md"), "outside the subtree")
	write(t, filepath.Join(repo, "site/trellis/trellis.yml"), "version: 1")
	write(t, filepath.Join(repo, "site/trellis/secrets/production.yml.age"), "encrypted")
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "init")
	// Uncommitted changes must not be deployed.
	write(t, filepath.Join(repo, "site/web/app/themes/t/style.css"), "dirty")
	write(t, filepath.Join(repo, "site/untracked.php"), "untracked")

	composer := filepath.Join(bin, "composer")
	// Composer runs after the trellis/ directory is gone.
	write(t, composer, "#!/bin/sh\ntest ! -e trellis || exit 1\nmkdir -p vendor && echo '<?php' > vendor/autoload.php\n")
	wordpress := wordpress.Stack{}.Build(config.Site{})
	wordpress.Command[0] = composer
	// deploy.build as a script with its own interpreter (not executable).
	hook := filepath.Join(bin, "build.sh")
	write(t, hook, "#!/bin/bash\nset -euo pipefail\ntest -f vendor/autoload.php\nmkdir -p web/app/themes/t/dist web/app/themes/t/node_modules/x\necho built > web/app/themes/t/dist/app.js\necho map > web/app/themes/t/dist/app.js.map\necho junk > web/app/themes/t/node_modules/x/i.js\n")
	if err := os.Chmod(hook, 0o644); err != nil {
		t.Fatal(err)
	}

	art, err := deploy.Build(context.Background(), deploy.BuildOptions{
		Repo: repo, Ref: "main", Subtree: "site", Stack: wordpress, Command: deploy.Local(bin, "file:build.sh"),
		Exclude: []string{"*.map", "web/app/themes/*/resources"}, Omit: "trellis",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := entries(t, art.Data)
	if got["web/app/themes/t/style.css"] != "committed" {
		t.Errorf("style.css = %q, want the committed content", got["web/app/themes/t/style.css"])
	}
	for _, name := range []string{"untracked.php", "README.md", "trellis/trellis.yml", "trellis/secrets/production.yml.age", "web/app/themes/t/node_modules/x/i.js",
		"web/app/themes/t/dist/app.js.map", "web/app/themes/t/resources/app.scss"} {
		if _, ok := got[name]; ok {
			t.Errorf("%s must not be packed", name)
		}
	}
	for _, name := range []string{"vendor/autoload.php", "web/app/themes/t/dist/app.js", "composer.json", "resources/keep.txt"} {
		if _, ok := got[name]; !ok {
			t.Errorf("%s missing; have %v", name, keys(got))
		}
	}
	if len(art.Warnings) != 1 || !strings.Contains(art.Warnings[0], "no composer.lock") {
		t.Errorf("warnings = %q, want one about the missing composer.lock", art.Warnings)
	}
	if len(art.Commit) != 40 || len(art.SHA256) != 64 {
		t.Errorf("artifact = %s %s", art.Commit, art.SHA256)
	}

	if _, err := deploy.Build(context.Background(), deploy.BuildOptions{Repo: repo, Ref: "nope", Stack: wordpress}); err == nil || !strings.Contains(err.Error(), "no commit") {
		t.Errorf("unknown ref: %v", err)
	}
	if _, err := deploy.Build(context.Background(), deploy.BuildOptions{Repo: repo, Ref: "main", Stack: wordpress}); err == nil || !strings.Contains(err.Error(), "no composer.json") || !strings.Contains(err.Error(), "Bedrock directory") {
		t.Errorf("wrong subtree: %v", err)
	}
	// A one-line deploy.build that fails stops the build.
	_, err = deploy.Build(context.Background(), deploy.BuildOptions{Repo: repo, Ref: "main", Subtree: "site", Omit: "trellis", Stack: wordpress, Command: deploy.Local(bin, "false")})
	if err == nil || !strings.Contains(err.Error(), "deploy.build") {
		t.Errorf("failing deploy.build: %v", err)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestSpec(t *testing.T) {
	env := &config.Environment{Name: "production"}
	env.Server.PHP.Version = "8.4"
	off := false
	site := config.Site{Name: "example.com", Writable: []string{"web/app/uploads", "web/app/cache/"},
		Deploy: config.SiteDeploy{Keep: 3, UpdateDB: &off}}
	art := deploy.Artifact{SHA256: "ab12", Commit: "0123456789abcdef"}
	project := t.TempDir()
	write(t, filepath.Join(project, "deploy-hooks/release.sh"), "#!/bin/bash\nbin/migrate\n")
	rel, err := deploy.Server(project, "deploy.release", "file:deploy-hooks/release.sh", false)
	if err != nil {
		t.Fatal(err)
	}
	after, err := deploy.Server(project, "deploy.after", "wp cache flush", true)
	if err != nil {
		t.Fatal(err)
	}
	if none, err := deploy.Server(project, "deploy.after", "", true); none != nil || err != nil {
		t.Errorf("no command: %v %v", none, err)
	}
	if _, err := deploy.Server(project, "deploy.release", "file:missing.sh", false); err == nil {
		t.Error("a missing script must fail")
	}
	sr := wordpress.Stack{}.Release(env, site)
	s := deploy.Spec(env, site, art, sr, deploy.Commands{Release: rel, After: after}, time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC))
	if s.ID != "20261125120000-0123456" || s.Artifact != "/home/web/.cache/trellis/ab12.tar.gz" {
		t.Errorf("spec = %+v", s)
	}
	if len(s.Before) != 2 || s.Before[1].Script != "#!/bin/bash\nbin/migrate\n" || s.After[0].Script != "wp cache flush" || !s.After[0].Optional {
		t.Errorf("commands: before %+v after %+v", s.Before, s.After)
	}
	if !slices.Equal(s.Units, []release.Unit{{Name: "php8.4-fpm.service", Action: release.Reload}}) {
		t.Errorf("units = %v", s.Units)
	}
	want := []release.Link{
		{Path: ".env", Target: "shared/.env"},
		{Path: "web/app/uploads", Target: "shared/uploads"},
		{Path: "web/app/cache", Target: "shared/cache"},
	}
	if !slices.Equal(s.Shared, want) {
		t.Errorf("shared = %v", s.Shared)
	}
	if s.Keep != 3 || len(s.Upkeep) != 1 {
		t.Errorf("deploy settings not applied: keep=%d upkeep=%v", s.Keep, s.Upkeep)
	}
	if err := s.Validate(); err != nil {
		t.Error(err)
	}
}
