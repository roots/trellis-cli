package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

func runReq(t *testing.T, srv *Server, h *hosttest.Fake, req Request) ([]Message, error) {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	var out bytes.Buffer
	err = srv.Serve(context.Background(), h, bytes.NewReader(b), &out)
	var msgs []Message
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var m Message
		if uerr := json.Unmarshal([]byte(line), &m); uerr != nil {
			t.Fatalf("decode response line %q: %v", line, uerr)
		}
		msgs = append(msgs, m)
	}
	return msgs, err
}

func TestCoreModesAndPlanExpectMismatch(t *testing.T) {
	h := hosttest.NewFake()
	paths := state.MustPaths("testcore")
	srv := NewServer(paths, nil, WithLocker(func(LockSpec) (func(), error) { return func() {}, nil }))

	m := manifest.New("host1")
	m.OS = "ubuntu-24.04"
	_ = m.Add(manifest.NewRootFile("/etc/hello", "hi\n", 0o644))
	m.Finalize()

	// Plan
	msgs, err := runReq(t, srv, h, Request{Protocol: Protocol, Mode: ModePlan, Manifest: m})
	if err != nil {
		t.Fatalf("plan failed: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Type != "plan" {
		t.Fatalf("unexpected plan msgs: %+v", msgs)
	}
	planHash := msgs[0].Plan.Hash()

	// Apply with wrong expect -> typed plan_changed error.
	msgs, err = runReq(t, srv, h, Request{Protocol: Protocol, Mode: ModeApply, Manifest: m, Expect: "deadbeefdeadbeef"})
	if err == nil {
		t.Fatal("expected plan_changed error")
	}
	last := msgs[len(msgs)-1]
	if last.Type != "error" || last.Code != CodePlanChanged {
		t.Fatalf("expected plan_changed error message, got %+v", last)
	}

	// Apply with matching expect -> succeeds.
	msgs, err = runReq(t, srv, h, Request{Protocol: Protocol, Mode: ModeApply, Manifest: m, Expect: planHash})
	if err != nil {
		t.Fatalf("apply failed: %v", err)
	}
	if msgs[len(msgs)-1].Type != "result" {
		t.Fatalf("expected result message, got %+v", msgs)
	}

	// Status reports capabilities + empty plan.
	msgs, err = runReq(t, srv, h, Request{Protocol: Protocol, Mode: ModeStatus, Manifest: m})
	if err != nil {
		t.Fatalf("status failed: %v", err)
	}
	var st StatusResult
	if err := json.Unmarshal(msgs[len(msgs)-1].Result, &st); err != nil {
		t.Fatal(err)
	}
	if st.Capabilities.Spec != manifest.SpecVersion || st.Capabilities.Protocol != Protocol {
		t.Errorf("unexpected capabilities: %+v", st.Capabilities)
	}
	if st.Applied == nil || st.Applied.Generation != 1 {
		t.Errorf("expected generation 1, got %+v", st.Applied)
	}
}

func TestOSMismatchAndMissingProviderErrors(t *testing.T) {
	h := hosttest.NewFake()
	paths := state.MustPaths("testcore")
	srv := NewServer(paths, engine.NewRegistry(), WithLocker(func(LockSpec) (func(), error) { return func() {}, nil }))

	mOS := manifest.New("host1")
	mOS.OS = "debian-13"
	mOS.Finalize()
	msgs, err := runReq(t, srv, h, Request{Protocol: Protocol, Mode: ModePlan, Manifest: mOS})
	if err == nil || msgs[len(msgs)-1].Code != CodeOSMismatch {
		t.Fatalf("expected os_mismatch, got err=%v msgs=%+v", err, msgs)
	}

	mProv := manifest.New("host1")
	mProv.OS = "ubuntu-24.04"
	ext, _ := manifest.NewExtension("mariadb/database", "app", manifest.PhasePost, map[string]string{"name": "app"}, nil)
	_ = mProv.Add(ext)
	mProv.Finalize()
	msgs, err = runReq(t, srv, h, Request{Protocol: Protocol, Mode: ModePlan, Manifest: mProv})
	if err == nil || msgs[len(msgs)-1].Code != CodeProviderMissing {
		t.Fatalf("expected provider_missing, got err=%v msgs=%+v", err, msgs)
	}
}

type dummyMode struct {
	name string
	lock LockSpec
}

func (d dummyMode) Mode() string       { return d.name }
func (d dummyMode) LockSpec() LockSpec { return d.lock }
func (d dummyMode) Handle(_ context.Context, _ ModeEnv, _ json.RawMessage) (any, error) {
	return map[string]bool{"ok": true}, nil
}

func TestLockAllDispatch(t *testing.T) {
	h := hosttest.NewFake()
	paths := state.MustPaths("testcore")
	var gotLock LockSpec
	srv := NewServer(paths, nil,
		WithMode(dummyMode{name: "host/reboot", lock: LockSpec{Kind: LockAll}}),
		WithLocker(func(ls LockSpec) (func(), error) {
			gotLock = ls
			return func() {}, nil
		}),
	)
	if _, err := runReq(t, srv, h, Request{Protocol: Protocol, Mode: "host/reboot"}); err != nil {
		t.Fatal(err)
	}
	if gotLock.Kind != LockAll {
		t.Fatalf("expected LockAll, got %+v", gotLock)
	}
}
