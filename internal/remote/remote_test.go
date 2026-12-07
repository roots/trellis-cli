package remote_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/remote"
	"github.com/roots/trellis-cli/v2/internal/remote/remotetest"
	"github.com/roots/trellis-cli/v2/internal/trellistest"
)

func TestArgvMultiplexes(t *testing.T) {
	s := &remote.SSH{Options: []string{"StrictHostKeyChecking=accept-new"}}
	got := strings.Join(s.Argv(remote.Target{Host: "h", Port: 2222, User: "admin"}, "true"), " ")
	for _, want := range []string{"ControlMaster=auto", "ControlPersist=10m", "ServerAliveInterval=10", "ServerAliveCountMax=3", "BatchMode=yes", "-p 2222", "StrictHostKeyChecking=accept-new", "admin@h -- true"} {
		if !strings.Contains(got, want) {
			t.Errorf("argv missing %q: %s", want, got)
		}
	}
}

func TestEndToEndOverFakeSSH(t *testing.T) {
	f := &remotetest.FakeSSH{Host: trellistest.New(), Users: map[string]bool{"root": true}, Installed: map[string]bool{}}
	s := &remote.SSH{Exec: f}
	ctx := context.Background()
	b := remotetest.Binary(t)

	target, err := s.Connect(ctx, "203.0.113.10", 22, "root")
	if err != nil || target.User != "root" {
		t.Fatalf("connect: %v %v", target, err)
	}
	if arch, err := s.Arch(ctx, target); err != nil || arch != "amd64" {
		t.Fatalf("arch: %v %v", arch, err)
	}
	for range 2 {
		if err := s.EnsureAgent(ctx, target, b); err != nil {
			t.Fatal(err)
		}
	}
	if f.Uploads != 1 {
		t.Errorf("agent uploaded %d times, want 1 (content-addressed)", f.Uploads)
	}
	// One round trip before the agent runs: the probe, then the upload.
	if len(f.Calls) != 2 || !strings.Contains(f.Calls[0], "root@203.0.113.10 uname -m; ") {
		t.Errorf("setup calls = %q", f.Calls)
	}

	m := manifest.New("n")
	_ = m.Add(manifest.NewRootFile("/etc/motd", "hi\n", 0o644))
	m.Finalize()

	var plan *agent.Message
	if err := s.Call(ctx, target, b, agent.Request{Mode: agent.ModePlan, Manifest: m}, func(msg agent.Message) {
		if msg.Type == "plan" {
			plan = &msg
		}
	}); err != nil {
		t.Fatal(err)
	}
	if plan == nil || len(plan.Plan.Actions) != 1 {
		t.Fatalf("plan = %+v", plan)
	}

	var result *agent.Message
	err = s.Call(ctx, target, b, agent.Request{Mode: agent.ModeApply, Manifest: m, Expect: plan.Plan.Hash()}, func(msg agent.Message) {
		if msg.Type == "result" {
			result = &msg
		}
	})
	if err != nil || result == nil {
		t.Fatalf("apply: %v %+v", err, result)
	}
	if string(f.Host.Files["/etc/motd"].Data) != "hi\n" {
		t.Error("file not applied through the agent")
	}

	// --user admin: the agent runs through passwordless sudo.
	f.Users = map[string]bool{"admin": true}
	target, err = s.Connect(ctx, "203.0.113.10", 22, "admin")
	if err != nil || s.CheckSudo(ctx, target) != nil {
		t.Fatalf("connect as admin: %v %v", target, err)
	}
	if err := s.Call(ctx, target, b, agent.Request{Mode: agent.ModePlan, Manifest: m}, func(agent.Message) {}); err != nil {
		t.Fatalf("plan as admin: %v", err)
	}
}

func TestAgentErrorsPropagate(t *testing.T) {
	f := &remotetest.FakeSSH{Host: trellistest.New(), Users: map[string]bool{"root": true}, Installed: map[string]bool{}}
	s := &remote.SSH{Exec: f}
	m := manifest.New("n")
	_ = m.Add(manifest.NewRootFile("/etc/motd", "hi\n", 0o644))
	m.Finalize()
	err := s.Call(context.Background(), remote.Target{Host: "h", User: "root"}, remotetest.Binary(t),
		agent.Request{Mode: agent.ModeApply, Manifest: m, Expect: "stale"}, func(agent.Message) {})
	var we *agent.WireError
	if !errors.As(err, &we) || we.Code != agent.CodePlanChanged {
		t.Fatalf("expected agent plan_changed error, got %v", err)
	}
}

func TestEmbeddedAgentUploadsCompressed(t *testing.T) {
	b, err := remote.FindBinary("", "amd64")
	if err != nil {
		t.Skip("no embedded agents (run go generate ./internal/agentbin)")
	}
	if !b.Gzipped || len(b.SHA256) != 64 {
		t.Fatalf("embedded binary = %s gzipped=%v sha=%q", b.Source, b.Gzipped, b.SHA256)
	}
	f := &remotetest.FakeSSH{Host: trellistest.New(), Users: map[string]bool{"admin": true}, Installed: map[string]bool{}}
	s := &remote.SSH{Exec: f}
	tgt := remote.Target{Host: "h", User: "admin"}
	if err := s.EnsureAgent(context.Background(), tgt, b); err != nil {
		t.Fatal(err)
	}
	if got := f.Calls[len(f.Calls)-1]; !strings.Contains(got, "gzip -dc >") || !strings.Contains(got, "admin@h sudo -n sh -c ") {
		t.Errorf("upload command = %s", got)
	}
}

func TestExplicitAgentOverridesEmbedded(t *testing.T) {
	b := remotetest.Binary(t)
	if b.Gzipped || !strings.HasSuffix(b.Source, "trellis-agent-linux-amd64") {
		t.Fatalf("binary = %+v", b)
	}
}

// Trellis never sends a sudo password: a user whose sudo needs one is
// refused up front, and a failed login says how to get in.
func TestConnectErrors(t *testing.T) {
	ctx := context.Background()
	f := &remotetest.FakeSSH{Host: trellistest.New(), Users: map[string]bool{"ubuntu": true}, Installed: map[string]bool{}, PasswordSudo: true}
	s := &remote.SSH{Exec: f}
	tgt, err := s.Connect(ctx, "h", 22, "ubuntu")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CheckSudo(ctx, tgt); err == nil || !strings.Contains(err.Error(), "sudo needs a password") {
		t.Errorf("password sudo: %v", err)
	}
	hint := func(err error) string {
		var le *remote.LoginError
		if !errors.As(err, &le) {
			t.Fatalf("not a LoginError: %v", err)
		}
		return le.Hint()
	}
	_, err = s.Connect(ctx, "h", 22, "root")
	if h := hint(err); !strings.Contains(err.Error(), "Permission denied") || !strings.Contains(h, "access.admins") || !strings.Contains(h, "--user") {
		t.Errorf("root login refused: %v (%s)", err, h)
	}
	f.Users["root"], f.LoginAs = true, "ubuntu"
	if _, err := s.Connect(ctx, "h", 22, "root"); !strings.Contains(hint(err), "--user ubuntu") {
		t.Errorf("image that keeps root out: %v (%s)", err, hint(err))
	}
	f.UnknownHostKey = true
	if _, err := s.Connect(ctx, "h", 22, "web"); !strings.Contains(hint(err), "known_hosts") || !strings.Contains(hint(err), "trellis ci github") {
		t.Errorf("unknown host key: %v", err)
	}
	if remote.HostKeyChecking(true) != "StrictHostKeyChecking=yes" || remote.HostKeyChecking(false) != "StrictHostKeyChecking=accept-new" {
		t.Error("host key checking")
	}
}

// A process that ends doesn't wait for what's still to be sent to it.
func TestOSExecStdin(t *testing.T) {
	never, w := io.Pipe()
	defer func() { _ = w.Close() }()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- remote.OSExec{}.Run(context.Background(), []string{"sh", "-c", "head -c 5"}, io.MultiReader(strings.NewReader("hello"), never), &out, io.Discard)
	}()
	select {
	case err := <-done:
		if err != nil || out.String() != "hello" {
			t.Errorf("%v: %q", err, out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting")
	}
	out.Reset()
	if err := (remote.OSExec{}).Run(context.Background(), []string{"cat"}, strings.NewReader("all of it"), &out, io.Discard); err != nil || out.String() != "all of it" {
		t.Errorf("%v: %q", err, out.String())
	}
}
