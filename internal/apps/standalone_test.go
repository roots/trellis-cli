package apps_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/roots/trellis-cli/v2/internal/apps/capability"
	"github.com/roots/trellis-cli/v2/internal/apps/layout"
	"github.com/roots/trellis-cli/v2/internal/apps/release"
	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
	"github.com/roots/trellis-cli/v2/internal/core/host"
	"github.com/roots/trellis-cli/v2/internal/core/host/hosttest"
	"github.com/roots/trellis-cli/v2/internal/core/manifest"
	"github.com/roots/trellis-cli/v2/internal/core/state"
	"github.com/roots/trellis-cli/v2/internal/overlay"
	"github.com/roots/trellis-cli/v2/internal/overlay/builder"
	"github.com/roots/trellis-cli/v2/internal/overlay/modules"
	"github.com/roots/trellis-cli/v2/internal/providers/postgres"
)

func callAgent(t *testing.T, srv *agent.Server, h host.Host, req agent.Request) []agent.Message {
	t.Helper()
	req.Protocol = agent.Protocol
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), h, bytes.NewReader(append(raw, '\n')), &out); err != nil {
		t.Fatalf("agent %s failed: %v\noutput: %s", req.Mode, err, out.String())
	}
	var msgs []agent.Message
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var m agent.Message
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("decode %q: %v", line, err)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

// TestStandaloneBareHostZeroProviders proves Layers 0 and 1 converge a bare
// Ubuntu host (zero apps, zero providers, zero Layer 3 Trellis code), detect
// text diffs, and prune removed overlay files.
func TestStandaloneBareHostZeroProviders(t *testing.T) {
	paths := state.MustPaths("shale")
	h := hosttest.NewFake()
	srv := agent.NewServer(paths, engine.NewRegistry(),
		agent.WithMode(modules.UpgradeMode()),
		agent.WithMode(modules.RebootMode()),
		agent.WithLocker(func(agent.LockSpec) (func(), error) { return func() {}, nil }),
	)

	buildHost := func(withExtra bool, motd string) *manifest.Manifest {
		b := builder.New("10.0.0.5", "ubuntu-24.04", "shale", nil)
		modules.Timezone(b, "UTC")
		modules.Identity(b, modules.IdentityConfig{AdminKeys: []string{"ssh-ed25519 AAAA ops"}, Passwordless: true})
		modules.SSH(b)
		modules.Firewall(b, modules.FirewallConfig{SSHAllowFrom: []string{"any"}, SSHRateLimit: true})
		modules.Swap(b, "auto")
		modules.Journald(b)
		modules.Updates(b, "distro", "ubuntu")

		files := []overlay.File{
			{Dest: "/etc/motd", Data: []byte(motd)},
		}
		if withExtra {
			files = append(files,
				overlay.File{Dest: "/etc/collector.env", Data: []byte("KEY=secret\n"), Sensitive: true},
				overlay.File{Dest: "/etc/systemd/system/collector.service", Data: []byte("[Service]\nEnvironmentFile=/etc/collector.env\nExecStart=/bin/true\n[Install]\nWantedBy=multi-user.target\n")},
			)
		}
		b.ApplyOverlay(files, nil)
		m, err := b.Finalize()
		if err != nil {
			t.Fatal(err)
		}
		return m
	}

	// First converge.
	m1 := buildHost(true, "v1\n")
	if m1.Requires != nil {
		t.Fatalf("bare host should require zero providers, got %+v", m1.Requires)
	}
	plan1 := callAgent(t, srv, h, agent.Request{Mode: agent.ModePlan, Manifest: m1})[0].Plan
	if plan1.Empty() {
		t.Fatal("expected non-empty initial plan")
	}
	callAgent(t, srv, h, agent.Request{Mode: agent.ModeApply, Manifest: m1, Expect: plan1.Hash()})

	// Second plan is empty.
	plan2 := callAgent(t, srv, h, agent.Request{Mode: agent.ModePlan, Manifest: m1})[0].Plan
	if !plan2.Empty() {
		t.Fatalf("expected empty plan after convergence, got %+v", plan2.Actions)
	}

	// Modify /etc/motd and remove collector.service -> plan shows unified diff + prune.
	m2 := buildHost(false, "v2\n")
	plan3 := callAgent(t, srv, h, agent.Request{Mode: agent.ModePlan, Manifest: m2})[0].Plan
	var sawDiff, sawPruneUnit bool
	for _, a := range plan3.Actions {
		if a.Resource.Name == "/etc/motd" && strings.Contains(a.Diff, "-v1") && strings.Contains(a.Diff, "+v2") {
			sawDiff = true
		}
		if a.Op == engine.OpPrune && a.Resource.Kind == manifest.KindUnit && a.Resource.Name == "collector.service" {
			sawPruneUnit = true
		}
	}
	if !sawDiff || !sawPruneUnit {
		t.Fatalf("expected diff=%v and pruneUnit=%v in actions %+v", sawDiff, sawPruneUnit, plan3.Actions)
	}
	callAgent(t, srv, h, agent.Request{Mode: agent.ModeApply, Manifest: m2, Expect: plan3.Hash()})
	if fi, _ := h.Stat("/etc/systemd/system/collector.service", false); fi.Exists {
		t.Error("pruned unit file still exists")
	}
}

// TestStandaloneMultiProcessPostgresApp proves Layers 0-2 plus the postgres
// reference provider converge and deploy a non-WordPress app (web + worker +
// timer job + static docs) with zero Layer 3 imports.
func TestStandaloneMultiProcessPostgresApp(t *testing.T) {
	paths := state.MustPaths("shale")
	h := hosttest.NewFake()
	pgDBs := map[string]bool{}
	pgRoles := map[string]bool{}
	currentRelease := ""
	releases := []string{}

	h.OnRun = func(_ context.Context, cmd host.Cmd) ([]byte, bool, error) {
		joined := strings.Join(cmd.Argv, " ")
		switch {
		case strings.Contains(joined, "psql"):
			sql := string(cmd.Stdin)
			switch {
			case strings.Contains(sql, "pg_database WHERE NOT datistemplate"):
				var b strings.Builder
				for d := range pgDBs {
					b.WriteString("db " + d + "\n")
				}
				for r := range pgRoles {
					b.WriteString("role " + r + "\n")
				}
				return []byte(b.String()), true, nil
			case strings.Contains(sql, "CREATE DATABASE"):
				pgDBs["api_prod"] = true
			case strings.Contains(sql, "CREATE ROLE"):
				pgRoles["api"] = true
			}
			return nil, true, nil
		case cmd.Argv[0] == "readlink":
			if currentRelease == "" {
				return nil, true, nil
			}
			return []byte("releases/" + currentRelease + "\n"), true, nil
		case cmd.Argv[0] == "ls":
			return []byte(strings.Join(releases, "\n") + "\n"), true, nil
		case strings.Contains(joined, "current.new"):
			id := cmd.Argv[len(cmd.Argv)-1]
			currentRelease = id
			releases = append(releases, id)
			return nil, true, nil
		case cmd.Argv[0] == "mkdir" || cmd.Argv[0] == "tar" || cmd.Argv[0] == "/bin/sh" || cmd.Argv[0] == "sudo":
			return nil, true, nil
		}
		return nil, false, nil
	}

	reg := engine.NewRegistry(postgres.NewProvider())
	srv := agent.NewServer(paths, reg,
		agent.WithMode(release.DeployMode()),
		agent.WithMode(release.RollbackMode()),
		agent.WithStatusProbe(release.StatusProbe("/srv/apps")),
		agent.WithLocker(func(agent.LockSpec) (func(), error) { return func() {}, nil }),
	)

	cfg := layout.Config{Root: "/srv/apps", User: "app", Group: "app", Namespace: "shale"}
	b := builder.New("203.0.113.42", "ubuntu-24.04", "shale", nil)
	b.Pkg("nginx", "postgresql")
	modules.Identity(b, modules.IdentityConfig{
		AdminKeys:  []string{"ssh-ed25519 AAAA alice"},
		ExtraUsers: []modules.UserAccount{{Name: "app", Group: "app"}},
	})
	layout.RegisterRoot(b, cfg)
	layout.AddAppDirs(b, cfg, "api", []string{"uploads"}, true)
	layout.AddAppDirs(b, cfg, "docs", nil, false)
	capability.RegisterNginxPathRule(b)

	envPath := capability.EnvFile(b, cfg, "api", capability.EnvSystemd, map[string]string{
		"DATABASE_URL": "postgres://api:secret@127.0.0.1/api_prod",
	})
	webUnit := capability.AddProcess(b, cfg, "api", capability.ProcessSpec{Name: "web", Run: "bin/api", Port: 8080, EnvFile: envPath})
	workerUnit := capability.AddProcess(b, cfg, "api", capability.ProcessSpec{Name: "worker", Run: "bin/worker", EnvFile: envPath})
	capability.AddJob(b, cfg, "api", capability.JobSpec{Name: "cleanup", Run: "bin/api cleanup", Schedule: "daily", EnvFile: envPath})
	capability.ProxySiteConf(b, "api", "api.example.com", 8080)
	capability.StaticSiteConf(b, cfg, "docs", "docs.example.com", "dist")

	b.Add(
		manifest.NewUnit("nginx.service", overlay.Enabled, true),
		manifest.NewUnit("postgresql.service", overlay.Enabled, true),
		postgres.NewDatabase("api_prod", "api", nil),
		postgres.NewRole("api", "secret", []string{"api_prod"}, nil),
	)
	m, err := b.Finalize(reg.OwnedPathsFn())
	if err != nil {
		t.Fatal(err)
	}

	// Converge host.
	p := callAgent(t, srv, h, agent.Request{Mode: agent.ModePlan, Manifest: m})[0].Plan
	callAgent(t, srv, h, agent.Request{Mode: agent.ModeApply, Manifest: m, Expect: p.Hash()})
	if !pgDBs["api_prod"] || !pgRoles["api"] {
		t.Fatalf("postgres resources not applied: dbs=%v roles=%v", pgDBs, pgRoles)
	}

	// Deploy two releases, inspect status probe, then roll back.
	units := []release.Unit{
		{Name: webUnit, Action: release.Restart},
		{Name: workerUnit, Action: release.Restart},
	}
	for _, id := range []string{"2026120701-aaaa", "2026120702-bbbb"} {
		spec, _ := json.Marshal(release.Spec{
			App: "api", Root: "/srv/apps", ID: id, Artifact: "/tmp/api.tar.gz",
			Shared: []release.Link{{Path: ".env", Target: "shared/.env"}},
			Units:  units,
		})
		callAgent(t, srv, h, agent.Request{Mode: release.ModeDeploy, Payload: spec})
	}

	// Status reports capabilities + extensions.apps.
	sp, _ := json.Marshal(release.StatusPayload{Root: "/srv/apps", Apps: []string{"api"}})
	stMsgs := callAgent(t, srv, h, agent.Request{Mode: agent.ModeStatus, Manifest: m, Payload: sp})
	var st agent.StatusResult
	if err := json.Unmarshal(stMsgs[len(stMsgs)-1].Result, &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Capabilities.Providers) != 1 || st.Capabilities.Providers[0] != "postgres" {
		t.Fatalf("unexpected capabilities: %+v", st.Capabilities)
	}
	appsRaw, _ := json.Marshal(st.Extensions["apps"])
	if !strings.Contains(string(appsRaw), `"current":"2026120702-bbbb"`) {
		t.Fatalf("unexpected apps probe output: %s", appsRaw)
	}

	// Rollback returns to 2026120701-aaaa.
	rb, _ := json.Marshal(release.RollbackSpec{App: "api", Root: "/srv/apps", Units: units})
	rbMsgs := callAgent(t, srv, h, agent.Request{Mode: release.ModeRollback, Payload: rb})
	var rbRes release.Result
	if err := json.Unmarshal(rbMsgs[len(rbMsgs)-1].Result, &rbRes); err != nil {
		t.Fatal(err)
	}
	if rbRes.From != "2026120702-bbbb" || rbRes.To != "2026120701-aaaa" {
		t.Fatalf("unexpected rollback result: %+v", rbRes)
	}
}
