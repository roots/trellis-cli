package engine_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/pkg/converge/config"
	"github.com/roots/trellis-cli/pkg/converge/engine"
	"github.com/roots/trellis-cli/pkg/converge/host/hosttest"
	"github.com/roots/trellis-cli/pkg/converge/state"
)

const phpINI = "/etc/php/8.4/fpm/conf.d/90-trellis.ini"

// Plans can show what a changed file holds now, but only what anyone with a
// shell on the server could already read.
func TestAddCurrentContent(t *testing.T) {
	for _, c := range []struct {
		name string
		// before changes the host after the first converge; after changes it
		// (or what was observed) between observing and reading.
		before func(h *hosttest.Fake)
		after  func(h *hosttest.Fake, obs *state.Observed)
		want   bool
	}{
		{name: "world-readable text", want: true},
		{name: "private on the host", before: func(h *hosttest.Fake) { h.Files[phpINI].Mode = 0o600 }},
		{name: "replaced since observed", after: func(h *hosttest.Fake, _ *state.Observed) {
			h.Files[phpINI].Data = []byte("root:$6$secret:19000:0:99999:7:::\n")
		}},
		{name: "sensitive when last applied", after: func(_ *hosttest.Fake, obs *state.Observed) {
			for i := range obs.Previous.Manifest.Resources {
				if r := &obs.Previous.Manifest.Resources[i]; r.Name == phpINI {
					r.File.Sensitive = true
				}
			}
		}},
		{name: "too large", before: func(h *hosttest.Fake) { h.Files[phpINI].Data = bytes.Repeat([]byte("x\n"), 200<<10) }},
		{name: "not UTF-8", before: func(h *hosttest.Fake) { h.Files[phpINI].Data = []byte("\xff\xfe\n") }},
		{name: "NUL bytes", before: func(h *hosttest.Fake) { h.Files[phpINI].Data = []byte("a\x00b\n") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newFake()
			converge(t, h, compileEnv(t, "minimal", "production", nil))
			if c.before != nil {
				c.before(h)
			}
			changed := compileEnv(t, "minimal", "production", func(e *config.Environment) {
				e.Server.PHP.INI = map[string]string{"memory_limit": "512M"}
			})
			p, obs := plan(t, h, changed)
			live := string(h.Files[phpINI].Data)
			if c.after != nil {
				c.after(h, obs)
			}
			engine.AddCurrentContent(h, p, obs)

			var found bool
			for _, a := range p.Actions {
				if a.Resource.File == nil || a.Resource.File.Path != phpINI {
					continue
				}
				found = true
				switch {
				case c.want && (a.Current == nil || *a.Current != live):
					t.Errorf("current content not attached (reasons %v)", a.Reasons)
				case !c.want && a.Current != nil:
					t.Errorf("attached %q", truncate(*a.Current))
				}
			}
			if !found {
				t.Fatalf("plan doesn't change %s:\n%s", phpINI, describe(p))
			}
		})
	}
}

// Sensitive files never carry their content, and the plan an approval binds
// to doesn't depend on what's attached.
func TestAddCurrentContentSkipsSecretsAndKeepsTheHash(t *testing.T) {
	h := newFake()
	converge(t, h, compileEnv(t, "minimal", "production", nil))
	changed := compileEnv(t, "minimal", "production", func(e *config.Environment) {
		e.Server.PHP.INI = map[string]string{"memory_limit": "512M"}
		e.Sites[0].Env = map[string]string{"FEATURE_FLAG": "on"} // changes the sensitive .env
	})
	p, obs := plan(t, h, changed)
	before := p.Hash()
	engine.AddCurrentContent(h, p, obs)
	sawEnv := false
	for _, a := range p.Actions {
		if f := a.Resource.File; f != nil && strings.HasSuffix(f.Path, "/shared/.env") {
			sawEnv = true
			if a.Current != nil {
				t.Errorf("%s: sensitive content attached", f.Path)
			}
		}
	}
	if !sawEnv {
		t.Fatalf("plan doesn't change .env:\n%s", describe(p))
	}
	if p.Hash() != before {
		t.Error("Current changes the plan hash")
	}
}

func truncate(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}
