package remote

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
)

type fakeExec struct {
	srv      *agent.Server
	host     *hosttest.Fake
	uploaded bool
}

func (f *fakeExec) Run(ctx context.Context, argv []string, stdin io.Reader, stdout, _ io.Writer) error {
	remoteCmd := argv[len(argv)-1]
	switch {
	case strings.Contains(remoteCmd, "uname -m"):
		_, _ = io.WriteString(stdout, "x86_64\nroot\nubuntu-24.04\n2097152\n")
		return nil
	case strings.Contains(remoteCmd, "sha256sum -c"):
		f.uploaded = true
		_, _ = io.Copy(io.Discard, stdin)
		return nil
	default:
		return f.srv.Serve(ctx, f.host, stdin, stdout)
	}
}

func TestSSHProbeEnsureAndCall(t *testing.T) {
	paths := state.MustPaths("mycore")
	h := hosttest.NewFake()
	srv := agent.NewServer(paths, nil, agent.WithLocker(func(agent.LockSpec) (func(), error) { return func() {}, nil }))
	fe := &fakeExec{srv: srv, host: h}

	ssh := NewSSH(paths)
	ssh.Exec = fe
	tgt, err := ssh.Connect(context.Background(), "10.0.0.1", 22, "root")
	if err != nil {
		t.Fatal(err)
	}
	if tgt.OS() != "ubuntu-24.04" {
		t.Fatalf("os = %q", tgt.OS())
	}
	arch, err := ssh.Arch(context.Background(), tgt)
	if err != nil || arch != "amd64" {
		t.Fatalf("arch = %q err=%v", arch, err)
	}
	bin := Binary{SHA256: strings.Repeat("a", 64), Data: []byte("elf")}
	if err := ssh.EnsureAgent(context.Background(), tgt, bin); err != nil {
		t.Fatal(err)
	}
	if !fe.uploaded {
		t.Fatal("expected agent upload")
	}

	m := manifest.New("10.0.0.1")
	m.OS = "ubuntu-24.04"
	_ = m.Add(manifest.NewRootFile("/etc/a", "1\n", 0o644))
	m.Finalize()

	var gotPlan bool
	err = ssh.Call(context.Background(), tgt, bin, agent.Request{Protocol: agent.Protocol, Mode: agent.ModePlan, Manifest: m}, func(msg agent.Message) {
		if msg.Type == "plan" && len(msg.Plan.Actions) == 1 {
			gotPlan = true
		}
	})
	if err != nil || !gotPlan {
		t.Fatalf("call plan: err=%v gotPlan=%v", err, gotPlan)
	}

	// Verify typed WireError propagation.
	mBad := manifest.New("10.0.0.1")
	mBad.OS = "debian-13"
	mBad.Finalize()
	err = ssh.Call(context.Background(), tgt, bin, agent.Request{Protocol: agent.Protocol, Mode: agent.ModePlan, Manifest: mBad}, nil)
	var we *agent.WireError
	if !errors.As(err, &we) || we.Code != agent.CodeOSMismatch {
		t.Fatalf("expected WireError os_mismatch, got %v", err)
	}
}
