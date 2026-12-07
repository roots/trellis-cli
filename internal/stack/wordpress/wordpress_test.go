package wordpress_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/stack/wordpress"
)

func env() *config.Environment {
	return &config.Environment{Name: "production", Server: config.Server{PHP: config.PHP{Version: "8.4"}}}
}

func names(cs []release.Command) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func TestRelease(t *testing.T) {
	r := wordpress.Stack{}.Release(env(), config.Site{Name: "example.com"})
	if got := names(r.Before); !slices.Equal(got, []string{"check PHP platform"}) {
		t.Errorf("before: %v", got)
	}
	if got := names(r.Upkeep); !slices.Equal(got, []string{"update database", "clear theme roots cache"}) {
		t.Errorf("upkeep: %v", got)
	}
	if !slices.Equal(r.Units, []release.Unit{{Name: "php8.4-fpm.service", Action: release.Reload}}) {
		t.Errorf("units: %v", r.Units)
	}
	if !slices.Equal(r.Shared, []release.Link{{Path: ".env", Target: "shared/.env"}}) {
		t.Errorf("shared: %v", r.Shared)
	}
}

func TestReleaseOptions(t *testing.T) {
	off := false
	s := config.Site{Name: "example.com", Deploy: config.SiteDeploy{UpdateDB: &off}, Multisite: config.Multisite{Enabled: true, Mode: "subdomains"}}
	r := wordpress.Stack{}.Release(env(), s)
	if slices.Contains(names(r.Upkeep), "update database") {
		t.Error("update database ran with update_db: false")
	}
	if cmd := strings.Join(r.Upkeep[0].Argv, " "); !strings.Contains(cmd, "--network") || !strings.Contains(cmd, "wp network meta delete") {
		t.Errorf("multisite theme cache: %s", cmd)
	}
}

func TestSecretsAndBuild(t *testing.T) {
	gen := wordpress.Stack{}.Secrets(config.Site{Name: "example.com"})
	if len(gen) != 9 || strings.Join(gen[0].Path, "/") != "sites/example.com/db_password" || gen[8].Length != 64 {
		t.Errorf("secrets: %+v", gen)
	}
	b := wordpress.Stack{}.Build(config.Site{})
	if b.Requires[0].File != "composer.json" || b.Command[0] != "composer" || !slices.Contains(b.Command, "--ignore-platform-reqs") {
		t.Errorf("build: %+v", b)
	}
}

func TestDetectBedrock(t *testing.T) {
	bedrock := fstest.MapFS{
		"composer.json":          {Data: []byte("{}")},
		"config/application.php": {Data: []byte("<?php")},
		"web/wp-config.php":      {Data: []byte("<?php")},
	}
	if !(wordpress.Stack{}).Detect(bedrock) {
		t.Error("didn't detect Bedrock")
	}
	// A classic WordPress install has wp-config.php at its root.
	classic := fstest.MapFS{"wp-config.php": {}, "wp-content/index.php": {}, "composer.json": {}}
	if (wordpress.Stack{}).Detect(classic) {
		t.Error("detected a non-Bedrock site")
	}
}

// A replaced database is updated (unless the site does that itself), never
// with the live database's object cache, which is emptied afterwards.
func TestImport(t *testing.T) {
	i := wordpress.Stack{}.Import(config.Site{})
	if len(i.Commands) != 2 || strings.Join(i.Commands[0].Argv, " ") != "wp core update-db" || !strings.Contains(i.Commands[1].Argv[2], "wp option delete _site_transient_theme_roots") ||
		!slices.Equal(i.Hide, []string{"web/app/object-cache.php"}) || len(i.Flush) != 1 || !strings.Contains(i.Uses, "DB_NAME") {
		t.Errorf("%+v", i)
	}
	i = wordpress.Stack{}.Import(config.Site{Multisite: config.Multisite{Enabled: true}})
	if strings.Join(i.Commands[0].Argv, " ") != "wp core update-db --network" || !strings.Contains(i.Commands[1].Argv[2], "wp network meta delete 1") {
		t.Errorf("a network's: %+v", i.Commands)
	}
	off := false
	if i = (wordpress.Stack{}).Import(config.Site{Deploy: config.SiteDeploy{UpdateDB: &off}}); len(i.Commands) != 1 {
		t.Errorf("update_db: false: %+v", i.Commands)
	}
	for _, c := range append(i.Commands, i.Flush...) {
		if !c.Optional {
			t.Errorf("%s would stop an import", c.Name)
		}
	}
}
