package agent_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/agent"
	"github.com/roots/trellis-cli/v2/internal/content"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/release"
)

func request(t *testing.T, mode agent.Mode, m *manifest.Manifest, expect string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(agent.Request{Protocol: agent.Protocol, Mode: mode, Manifest: m, Expect: expect}); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func messages(t *testing.T, out *bytes.Buffer) []agent.Message {
	t.Helper()
	var msgs []agent.Message
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var m agent.Message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

// written lists the files a run left on h, beside /etc/os-release (the
// fake's own) and the waiting-updates cache, the one file a plan writes.
func written(h *hosttest.Fake) []string {
	var paths []string
	for p := range h.Files {
		if p != "/etc/os-release" && p != engine.UpgradableCachePath && !strings.HasPrefix(p, "/proc/") {
			paths = append(paths, p)
		}
	}
	return paths
}

func testManifest() *manifest.Manifest {
	m := manifest.New("n", []string{"web"})
	_ = m.Add(
		manifest.NewPackage("nginx", ""),
		manifest.NewRootFile("/etc/nginx/nginx.conf", "conf", 0o644, manifest.ReloadUnit("nginx.service", "nginx", "-t")),
		manifest.NewService("nginx.service", manifest.Ptr(true), true),
	)
	m.Finalize()
	return m
}

func TestPlanThenApplyWithApproval(t *testing.T) {
	h := hosttest.New()
	m := testManifest()

	var out bytes.Buffer
	if err := agent.Serve(context.Background(), h, nil, request(t, agent.ModePlan, m, ""), &out); err != nil {
		t.Fatal(err)
	}
	msgs := messages(t, &out)
	if len(msgs) != 1 || msgs[0].Type != "plan" || len(msgs[0].Plan.Actions) != 3 {
		t.Fatalf("plan messages = %+v", msgs)
	}
	approved := msgs[0].Plan.Hash()
	if got := written(h); len(got) > 0 {
		t.Fatalf("plan mode must not change the host: wrote %v", got)
	}

	out.Reset()
	if err := agent.Serve(context.Background(), h, nil, request(t, agent.ModeApply, m, approved), &out); err != nil {
		t.Fatal(err)
	}
	msgs = messages(t, &out)
	last := msgs[len(msgs)-1]
	if last.Type != "result" || last.Result.Generation != 1 {
		t.Fatalf("last message = %+v", last)
	}
	events := 0
	for _, msg := range msgs {
		if msg.Type == "event" {
			events++
		}
	}
	if events == 0 {
		t.Error("expected streamed events")
	}

	// A no-op apply doesn't churn generations.
	out.Reset()
	if err := agent.Serve(context.Background(), h, nil, request(t, agent.ModeApply, m, ""), &out); err != nil {
		t.Fatal(err)
	}
	msgs = messages(t, &out)
	if r := msgs[len(msgs)-1].Result; r == nil || r.Generation != 1 {
		t.Errorf("no-op apply result = %+v", msgs[len(msgs)-1])
	}
}

func TestApplyRefusesChangedPlan(t *testing.T) {
	h := hosttest.New()
	m := testManifest()
	var out bytes.Buffer
	_ = agent.Serve(context.Background(), h, nil, request(t, agent.ModePlan, m, ""), &out)
	approved := messages(t, &out)[0].Plan.Hash()

	h.Packages["nginx"] = "1.0" // someone changed the host in between
	out.Reset()
	err := agent.Serve(context.Background(), h, nil, request(t, agent.ModeApply, m, approved), &out)
	if err == nil || !strings.Contains(err.Error(), "changed since the plan was reviewed") {
		t.Fatalf("expected approval mismatch, got %v", err)
	}
	if got := written(h); len(got) > 0 {
		t.Errorf("nothing should be applied: wrote %v", got)
	}
	if msgs := messages(t, &out); msgs[len(msgs)-1].Type != "error" {
		t.Error("error must be reported on the stream")
	}
}

func TestRejectsProtocolMismatch(t *testing.T) {
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(agent.Request{Protocol: 999, Mode: agent.ModePlan, Manifest: testManifest()})
	if err := agent.Serve(context.Background(), hosttest.New(), nil, &buf, &bytes.Buffer{}); err == nil {
		t.Fatal("expected protocol error")
	}
}

func TestRefusesADifferentOS(t *testing.T) {
	h := hosttest.New()
	h.Files["/etc/os-release"].Data = []byte("ID=debian\nVERSION_ID=\"13\"\n")
	m := testManifest()
	m.OS = "ubuntu-24.04"
	var out bytes.Buffer
	err := agent.Serve(context.Background(), h, nil, request(t, agent.ModePlan, m, ""), &out)
	if err == nil || !strings.Contains(err.Error(), "the server runs debian-13 but trellis.yml says os: ubuntu-24.04") {
		t.Fatalf("err = %v", err)
	}
	if got := engine.OSRelease([]byte("NAME=\"Ubuntu\"\nID=ubuntu\nVERSION_ID=\"26.04\"\n")); got != "ubuntu-26.04" {
		t.Errorf("OSRelease = %q", got)
	}
}

// Deploys take the deploy lock (as web), imports and undoing them their
// own, and exports none; everything else takes the full provisioning lock
// (as root).
func TestLockKinds(t *testing.T) {
	var got []agent.Lock
	lock := func(l agent.Lock) (func(), error) {
		got = append(got, l)
		return func() {}, nil
	}
	h := hosttest.New()
	var out bytes.Buffer
	if err := agent.Serve(context.Background(), h, lock, request(t, agent.ModePlan, testManifest(), ""), &out); err != nil {
		t.Fatal(err)
	}
	for _, req := range []agent.Request{
		{Mode: agent.ModeRollback, Rollback: &agent.RollbackRequest{Site: "example.com", Units: []release.Unit{{Name: "php8.4-fpm.service", Action: release.Reload}}}},
		{Mode: agent.ModeExport, Export: &content.ExportRequest{Database: "a"}},
		{Mode: agent.ModeImport, Import: &content.ImportRequest{Database: "a"}},
		{Mode: agent.ModeUndo, Undo: &content.UndoRequest{Database: "a"}},
	} {
		req.Protocol = agent.Protocol
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(req)
		_ = agent.Serve(context.Background(), h, lock, &buf, &out)
	}
	if want := []agent.Lock{agent.LockApply, agent.LockRelease, agent.LockContent, agent.LockContent}; !slices.Equal(got, want) {
		t.Errorf("locks taken = %v, want %v", got, want)
	}
}

// A status has the server's facts, and a plan when there's a manifest and
// nothing else is running.
func TestStatus(t *testing.T) {
	serve := func(m *manifest.Manifest, lock agent.Locker) (*agent.StatusResult, *engine.Plan) {
		t.Helper()
		var out bytes.Buffer
		if err := agent.Serve(context.Background(), hosttest.New(), lock, request(t, agent.ModeStatus, m, ""), &out); err != nil {
			t.Fatal(err)
		}
		var st *agent.StatusResult
		var plan *engine.Plan
		for _, msg := range messages(t, &out) {
			if msg.Plan != nil {
				plan = msg.Plan
			}
			if msg.Status != nil {
				st = msg.Status
			}
		}
		if st == nil {
			t.Fatal("no status")
		}
		return st, plan
	}

	st, plan := serve(testManifest(), nil)
	if plan == nil || len(plan.Actions) != 3 || st.Busy != "" || st.PlanError != "" {
		t.Errorf("status = %+v, plan = %+v", st, plan)
	}
	if st, plan = serve(nil, nil); plan != nil || st.PlanError != "" {
		t.Errorf("without a manifest: status = %+v, plan = %+v", st, plan)
	}
	busy := func(agent.Lock) (func(), error) {
		return nil, errors.New("another trellis run is in progress on this host")
	}
	if st, plan = serve(testManifest(), busy); plan != nil || !strings.Contains(st.Busy, "in progress") {
		t.Errorf("during an apply: status = %+v, plan = %+v", st, plan)
	}
	// Status is asked often: it never holds a lock while it works.
	h := &lockWatcher{Fake: hosttest.New()}
	var out bytes.Buffer
	lock := func(agent.Lock) (func(), error) {
		h.held = true
		return func() { h.held = false }, nil
	}
	if err := agent.Serve(context.Background(), h, lock, request(t, agent.ModeStatus, testManifest(), ""), &out); err != nil || h.ranHeld != "" {
		t.Errorf("err %v; ran while holding the lock: %s", err, h.ranHeld)
	}
	m := testManifest()
	m.OS = "debian-13"
	if st, plan = serve(m, nil); plan != nil || !strings.Contains(st.PlanError, "trellis.yml says os: debian-13") {
		t.Errorf("another OS: status = %+v, plan = %+v", st, plan)
	}
}

// lockWatcher records a command run while the lock is held.
type lockWatcher struct {
	*hosttest.Fake
	held    bool
	ranHeld string
}

func (h *lockWatcher) Run(ctx context.Context, c host.Cmd) ([]byte, error) {
	if h.held {
		h.ranHeld = strings.Join(c.Argv, " ")
	}
	return h.Fake.Run(ctx, c)
}

// An import stops when the connection closes, also once all of the dump is
// here: nobody is waiting for it any more.
func TestImportStopsWithTheConnection(t *testing.T) {
	h := &blockingHost{Fake: hosttest.New(), started: make(chan struct{})}
	h.Files["/srv/www/example.com/current"] = &hosttest.File{}
	h.SetTables("site", map[string]string{"wp_posts": "mine"})
	in, w := io.Pipe()
	go func() {
		_ = json.NewEncoder(w).Encode(agent.Request{Protocol: agent.Protocol, Mode: agent.ModeImport, Import: &content.ImportRequest{
			Database: "site", To: content.Place{Site: "example.com"}, Commands: []release.Command{{Name: "slow", Argv: []string{"sleep", "60"}}},
		}})
		c := agent.ChunkWriter{W: w}
		_, _ = c.Write([]byte("CREATE TABLE `wp_posts` ();\ntheirs\n"))
		_ = c.Close()
		<-h.started // all of it was imported, and a command is running
		_ = w.Close()
	}()
	var out bytes.Buffer
	err := agent.Serve(context.Background(), h, nil, in, &out)
	if err == nil || !strings.Contains(err.Error(), "the connection closed, so nothing was changed") {
		t.Errorf("err = %v", err)
	}
	if h.Tables["site"]["wp_posts"] != "mine" || h.Databases["site__incoming"] {
		t.Errorf("databases: %v", h.Tables)
	}
}

// blockingHost's site commands run until they're stopped.
type blockingHost struct {
	*hosttest.Fake
	started chan struct{}
}

func (h *blockingHost) Run(ctx context.Context, c host.Cmd) ([]byte, error) {
	if c.Argv[0] == "unshare" {
		close(h.started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return nil, nil
		}
	}
	return h.Fake.Run(ctx, c)
}

func TestReboot(t *testing.T) {
	h := hosttest.New()
	// It doesn't reboot while something holds a lock it needs.
	var asked []agent.Lock
	busy := func(l agent.Lock) (func(), error) {
		asked = append(asked, l)
		if l == agent.LockContent {
			return nil, errors.New("an import is in progress on this host")
		}
		return func() {}, nil
	}
	var out bytes.Buffer
	if err := agent.Serve(context.Background(), h, busy, request(t, agent.ModeReboot, nil, ""), &out); err == nil || h.Reboots != 0 {
		t.Fatalf("rebooted during an import: %v", err)
	}
	if len(asked) != 2 || asked[0] != agent.LockApply {
		t.Errorf("locks asked for: %v", asked)
	}

	out.Reset()
	if err := agent.Serve(context.Background(), h, nil, request(t, agent.ModeReboot, nil, ""), &out); err != nil {
		t.Fatal(err)
	}
	msgs := messages(t, &out)
	if len(msgs) != 1 || msgs[0].Reboot == nil || msgs[0].Reboot.BootID != "8b1c7e1f-5d47-4f0a-9a43-0d3b3e1f2a01" || h.Reboots != 1 {
		t.Errorf("messages %+v, reboots %d", msgs, h.Reboots)
	}
	if !slices.ContainsFunc(h.Log, func(l string) bool { return strings.HasPrefix(l, "systemd-run --on-active=2 ") }) {
		t.Errorf("reboot not scheduled after the result: %q", h.Log)
	}
}
