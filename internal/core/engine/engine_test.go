package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

func TestParseDpkgStatusStrict(t *testing.T) {
	out := []byte("nginx\t1.28.0\tii \nopenssl\t3.0\thi \nbroken\t1.0\tiiR\nremoved\t1.0\trc \nunpacked\t1.0\tiU \n")
	got := parseDpkg(out)
	if got["nginx"] != "1.28.0" || got["openssl"] != "3.0" {
		t.Fatalf("missing installed packages: %+v", got)
	}
	for _, bad := range []string{"broken", "removed", "unpacked"} {
		if _, ok := got[bad]; ok {
			t.Errorf("package %q should not count as installed", bad)
		}
	}
}

func TestConvergeIdempotentAndTextDiff(t *testing.T) {
	ctx := context.Background()
	h := hosttest.NewFake()
	paths := state.MustPaths("testcore")
	now := func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }

	m := manifest.New("host1")
	m.OS = "ubuntu-24.04"
	if err := m.Add(
		manifest.NewPackage("nginx", ""),
		manifest.NewRootFile("/etc/nginx/nginx.conf", "worker_processes 1;\n", 0o644, manifest.ReloadUnit("nginx.service", "nginx", "-t")),
		manifest.NewFile("/etc/secret.env", "SECRET=abc\n", 0o600, "root", "root").AsSensitive(),
		manifest.NewUnit("nginx.service", manifest.Ptr(true), true),
		manifest.NewExec("hello", []string{"/bin/true"}, "v1"),
	); err != nil {
		t.Fatal(err)
	}
	m.Finalize()

	obs, err := Observe(ctx, h, m, paths, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := Compute(m, obs, nil)
	if len(p.Actions) != 5 {
		t.Fatalf("expected 5 actions, got %d", len(p.Actions))
	}
	res, err := Apply(ctx, h, m, p, obs.Previous, Options{Paths: paths, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.Generation != 1 {
		t.Fatalf("generation = %d, want 1", res.Generation)
	}

	// Second run: no-op.
	obs2, err := Observe(ctx, h, m, paths, nil)
	if err != nil {
		t.Fatal(err)
	}
	p2 := Compute(m, obs2, nil)
	if !p2.Empty() {
		t.Fatalf("expected empty plan on second run, got %+v", p2.Actions)
	}

	// Modify non-sensitive text file and sensitive file: diff only on non-sensitive.
	m2 := manifest.New("host1")
	m2.OS = "ubuntu-24.04"
	_ = m2.Add(
		manifest.NewPackage("nginx", ""),
		manifest.NewRootFile("/etc/nginx/nginx.conf", "worker_processes 4;\n", 0o644, manifest.ReloadUnit("nginx.service", "nginx", "-t")),
		manifest.NewFile("/etc/secret.env", "SECRET=xyz\n", 0o600, "root", "root").AsSensitive(),
		manifest.NewUnit("nginx.service", manifest.Ptr(true), true),
		manifest.NewExec("hello", []string{"/bin/true"}, "v1"),
	)
	m2.Finalize()
	obs3, err := Observe(ctx, h, m2, paths, nil)
	if err != nil {
		t.Fatal(err)
	}
	p3 := Compute(m2, obs3, nil).Redacted()
	if len(p3.Actions) != 2 {
		t.Fatalf("expected 2 updates, got %d", len(p3.Actions))
	}
	for _, a := range p3.Actions {
		switch a.Resource.Name {
		case "/etc/nginx/nginx.conf":
			if !strings.Contains(a.Diff, "-worker_processes 1;") || !strings.Contains(a.Diff, "+worker_processes 4;") {
				t.Errorf("unexpected diff: %q", a.Diff)
			}
		case "/etc/secret.env":
			if a.Diff != "" {
				t.Errorf("sensitive file must not include diff: %q", a.Diff)
			}
		}
	}
}

func TestCheckFailureRestoresFile(t *testing.T) {
	ctx := context.Background()
	h := hosttest.NewFake()
	h.SetFile("/etc/nginx/nginx.conf", "good\n", 0o644)
	h.Units["nginx.service"] = state.Unit{LoadState: "loaded", ActiveState: "active", UnitFileState: "enabled"}
	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		if len(cmd.Argv) == 2 && cmd.Argv[0] == "nginx" && cmd.Argv[1] == "-t" {
			return nil, true, errors.New("syntax error")
		}
		return nil, false, nil
	}
	paths := state.MustPaths("testcore")
	m := manifest.New("host1")
	_ = m.Add(
		manifest.NewRootFile("/etc/nginx/nginx.conf", "bad\n", 0o644, manifest.ReloadUnit("nginx.service", "nginx", "-t")),
		manifest.NewUnit("nginx.service", manifest.Ptr(true), true),
	)
	m.Finalize()
	obs, _ := Observe(ctx, h, m, paths, nil)
	p := Compute(m, obs, nil)
	_, err := Apply(ctx, h, m, p, obs.Previous, Options{Paths: paths})
	var cfe *CheckFailedError
	if !errors.As(err, &cfe) {
		t.Fatalf("expected CheckFailedError, got %v", err)
	}
	got, _ := h.ReadFile("/etc/nginx/nginx.conf")
	if string(got) != "good\n" {
		t.Errorf("expected restored file content 'good\\n', got %q", got)
	}
}

// stubProvider exercises single-pass Provider observe/diff/apply/prune + OwnedPaths.
type stubProvider struct {
	items map[string]string
	warn  bool
}

func (s *stubProvider) Namespace() string                   { return "stub" }
func (s *stubProvider) Validate(_ *manifest.Resource) error { return nil }
func (s *stubProvider) OwnedPaths(r *manifest.Resource) []string {
	var spec struct {
		Path string `json:"path"`
	}
	_ = r.DecodeSpec(&spec)
	if spec.Path != "" {
		return []string{spec.Path}
	}
	return nil
}
func (s *stubProvider) Observe(_ context.Context, _ host.Host, rs []manifest.Resource) (map[manifest.ID]any, error) {
	out := map[manifest.ID]any{}
	for _, r := range rs {
		if v, ok := s.items[r.Name]; ok {
			out[r.ID()] = v
		}
	}
	return out, nil
}
func (s *stubProvider) Diff(desired *manifest.Resource, observed any, prev *state.Generation) (Op, []string) {
	if observed == nil {
		return OpCreate, []string{"missing"}
	}
	if old := prev.Applied(desired.ID()); old == nil || old.Digest() != desired.Digest() {
		return OpUpdate, []string{"changed"}
	}
	return "", nil
}
func (s *stubProvider) PrunePolicy(prev *manifest.Resource, _ *manifest.Manifest, observed any) PruneDecision {
	if s.warn {
		return PruneDecision{Action: PruneWarn, Message: prev.Name + " kept"}
	}
	if observed != nil {
		return PruneDecision{Action: PruneDelete}
	}
	return PruneDecision{Action: PruneKeep}
}
func (s *stubProvider) Apply(_ context.Context, h host.Host, a Action) error {
	var spec struct {
		Path string `json:"path"`
	}
	_ = a.Resource.DecodeSpec(&spec)
	s.items[a.Resource.Name] = spec.Path
	if spec.Path != "" {
		return h.WriteFile(spec.Path, []byte("from-provider"), 0o644, "root", "root", nil)
	}
	return nil
}
func (s *stubProvider) Prune(_ context.Context, h host.Host, r manifest.Resource, _ *manifest.Manifest, claimed func(string) bool) error {
	delete(s.items, r.Name)
	for _, p := range s.OwnedPaths(&r) {
		if !claimed(p) {
			_ = h.Remove(p)
		}
	}
	return nil
}

func TestProviderLifecycleAndClaimedHandoff(t *testing.T) {
	ctx := context.Background()
	h := hosttest.NewFake()
	paths := state.MustPaths("testcore")
	prov := &stubProvider{items: map[string]string{}}
	reg := NewRegistry(prov)

	ext, err := manifest.NewExtension("stub/item", "one", manifest.PhasePost, map[string]string{"path": "/etc/shared.crt"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m1 := manifest.New("host1")
	_ = m1.Add(ext)
	m1.Finalize()
	if err := reg.ValidateManifest(m1); err != nil {
		t.Fatal(err)
	}
	obs1, err := Observe(ctx, h, m1, paths, reg)
	if err != nil {
		t.Fatal(err)
	}
	p1 := Compute(m1, obs1, reg)
	if _, err := Apply(ctx, h, m1, p1, obs1.Previous, Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}

	// Now switch /etc/shared.crt from provider resource to a plain file resource:
	// pruning stub/item must respect claimed(/etc/shared.crt) and keep the new file!
	m2 := manifest.New("host1")
	_ = m2.Add(manifest.NewRootFile("/etc/shared.crt", "from-file", 0o644))
	m2.Finalize()
	obs2, err := Observe(ctx, h, m2, paths, reg)
	if err != nil {
		t.Fatal(err)
	}
	p2 := Compute(m2, obs2, reg)
	if _, err := Apply(ctx, h, m2, p2, obs2.Previous, Options{Paths: paths, Providers: reg}); err != nil {
		t.Fatal(err)
	}
	got, err := h.ReadFile("/etc/shared.crt")
	if err != nil || string(got) != "from-file" {
		t.Fatalf("claimed handoff failed: err=%v got=%q", err, got)
	}
}
