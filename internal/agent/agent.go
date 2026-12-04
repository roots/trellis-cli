// Package agent is the server-side entry point. The CLI uploads
// trellis-agent (a small static linux binary) and runs it over SSH with a
// Request on stdin; the agent streams Messages (JSON lines)
// on stdout. Keeping observe+plan+apply on the server means one SSH round
// trip per run instead of one per task.
package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/content"
	"github.com/roots/trellis-cli/v2/internal/engine"
	"github.com/roots/trellis-cli/v2/internal/host"
	"github.com/roots/trellis-cli/v2/internal/manifest"
	"github.com/roots/trellis-cli/v2/internal/release"
	"github.com/roots/trellis-cli/v2/internal/state"
)

// Protocol version; bump on incompatible changes. The CLI embeds the
// agent it speaks to, so a mismatch means a stale agent on the server.
const Protocol = 4

type Mode string

const (
	ModePlan     Mode = "plan"
	ModeApply    Mode = "apply"
	ModeDeploy   Mode = "deploy"
	ModeRollback Mode = "rollback"
	ModeUpgrade  Mode = "upgrade"
	// ModeStatus reports the server's health and sites' releases, and
	// plans the manifest, if there is one, unless an apply or deploy is
	// running.
	ModeStatus Mode = "status"
	// ModeExport sends a site's database: a "data" message, then chunks.
	ModeExport Mode = "export"
	// ModeImport replaces a site's database with the one in the chunks
	// after the request, and ModeUndo goes back to the one before.
	ModeImport Mode = "import"
	ModeUndo   Mode = "undo"
	// ModeReboot reboots the server once nothing else is running: it
	// reports the boot it's leaving, then reboots two seconds later.
	ModeReboot Mode = "reboot"
)

// Request is one line of JSON. An import's chunks follow it.

type Request struct {
	Protocol int                `json:"protocol"`
	Mode     Mode               `json:"mode"`
	Manifest *manifest.Manifest `json:"manifest"`
	// Expect is the plan hash the user approved. Apply refuses to run a
	// different plan (the host changed between plan and apply).
	Expect string `json:"expect,omitempty"`

	Deploy   *release.Spec    `json:"deploy,omitempty"`
	Rollback *RollbackRequest `json:"rollback,omitempty"`
	// Sites are the sites a status request reports releases for.
	Sites []string `json:"sites,omitempty"`

	Export *content.ExportRequest `json:"export,omitempty"`
	Import *content.ImportRequest `json:"import,omitempty"`
	Undo   *content.UndoRequest   `json:"undo,omitempty"`
}

// RollbackRequest switches a site back to its previous release, then
// reloads or restarts its units as a deploy would.
type RollbackRequest struct {
	Site  string         `json:"site"`
	Units []release.Unit `json:"units,omitempty"`
}

// StatusResult answers a status request.
type StatusResult struct {
	engine.ServerStatus
	// Busy says what's running (an apply or a deploy) when there's no plan
	// because of it.
	Busy string `json:"busy,omitempty"`
	// PlanError is why the manifest couldn't be planned.
	PlanError string `json:"plan_error,omitempty"`
}

// RebootResult reports a reboot that's about to happen.
type RebootResult struct {
	// BootID is the boot being left (/proc/sys/kernel/random/boot_id): the
	// server is back when it reports another.
	BootID string `json:"boot_id"`
}

// ReleaseResult reports a deploy or rollback.
type ReleaseResult struct {
	From string `json:"from,omitempty"`
	To   string `json:"to"`
}

type Message struct {
	// Type is plan, event, result, error, or data: an export's chunks
	// follow that line, and then more messages.
	Type    string                `json:"type"`
	Plan    *engine.Plan          `json:"plan,omitempty"`
	Event   *engine.Event         `json:"event,omitempty"`
	Result  *engine.Result        `json:"result,omitempty"`
	Release *ReleaseResult        `json:"release,omitempty"`
	Upgrade *engine.UpgradeResult `json:"upgrade,omitempty"`
	Status  *StatusResult         `json:"status,omitempty"`
	Export  *content.Exported     `json:"export,omitempty"`
	Import  *content.Imported     `json:"import,omitempty"`
	Undo    *content.Undone       `json:"undo,omitempty"`
	Reboot  *RebootResult         `json:"reboot,omitempty"`
	Error   string                `json:"error,omitempty"`
}

// Lock is what a run keeps others from doing at the same time.
type Lock int

const (
	// LockApply is provisioning's: nothing is applied or deployed.
	LockApply Lock = iota
	// LockRelease is for deploys and rollbacks, which run as web: no
	// others, and nothing is applied.
	LockRelease
	// LockContent is for imports: no others. A deploy can't hurt one, and
	// needn't wait for it.
	LockContent
)

// Locker serialises concurrent runs on a host.
type Locker func(Lock) (unlock func(), err error)

// Serve handles one request.
func Serve(ctx context.Context, h host.Host, lock Locker, in io.Reader, out io.Writer) error {
	enc := json.NewEncoder(out)
	send := func(m Message) { _ = enc.Encode(m) }
	err := serve(ctx, h, lock, in, out, send)
	if err != nil {
		send(Message{Type: "error", Error: err.Error()})
	}
	return err
}

func serve(ctx context.Context, h host.Host, lock Locker, in io.Reader, out io.Writer, send func(Message)) error {
	rest := bufio.NewReaderSize(in, 64<<10)
	line, err := rest.ReadBytes('\n')
	if err != nil && err != io.EOF {
		return fmt.Errorf("read request: %w", err)
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return fmt.Errorf("decode request: %w", err)
	}
	if req.Protocol != Protocol {
		return fmt.Errorf("protocol mismatch: client %d, agent %d (re-upload the agent)", req.Protocol, Protocol)
	}
	switch req.Mode {
	case ModeDeploy, ModeRollback:
		return serveRelease(ctx, h, lock, req, send)
	case ModeStatus:
		return serveStatus(ctx, h, lock, req, send)
	case ModeExport, ModeImport, ModeUndo:
		return serveContent(ctx, h, lock, req, rest, out, send)
	case ModeReboot:
		return serveReboot(ctx, h, lock, send)
	}
	if req.Manifest == nil {
		return fmt.Errorf("request has no manifest")
	}
	if err := prepare(req.Manifest); err != nil {
		return err
	}
	if lock != nil {
		unlock, err := lock(LockApply)
		if err != nil {
			return err
		}
		defer unlock()
	}
	if err := checkOS(h, req.Manifest.OS); err != nil {
		return err
	}
	if req.Mode == ModeUpgrade {
		res, err := engine.Upgrade(ctx, h, func(e engine.Event) { send(Message{Type: "event", Event: &e}) })
		if err != nil {
			return err
		}
		send(Message{Type: "result", Upgrade: res})
		return nil
	}

	obs, err := engine.Observe(ctx, h, req.Manifest)
	if err != nil {
		return err
	}
	p := engine.Compute(req.Manifest, obs)
	send(Message{Type: "plan", Plan: p.Redacted()})
	if req.Mode != ModeApply {
		return nil
	}
	if req.Expect != "" && req.Expect != p.Hash() {
		return fmt.Errorf("the host changed since the plan was reviewed (expected plan %s, now %s); run plan again", req.Expect, p.Hash())
	}
	prev := obs.Previous
	if p.Empty() && prev != nil && !prev.Failed && prev.Manifest.Hash() == p.ManifestHash {
		send(Message{Type: "result", Result: &engine.Result{Generation: prev.Number}})
		return nil
	}
	res, err := engine.Apply(ctx, h, req.Manifest, p, prev, engine.Options{
		Log: func(e engine.Event) { send(Message{Type: "event", Event: &e}) },
	})
	if err != nil {
		return err
	}
	send(Message{Type: "result", Result: res})
	return nil
}

// prepare readies a manifest from the CLI for planning on this server.
func prepare(m *manifest.Manifest) error {
	// Downloads that differ by architecture: this server's.
	if err := m.ForArch(runtime.GOARCH); err != nil {
		return err
	}
	if err := m.Validate(); err != nil {
		return err
	}
	m.Finalize()
	return nil
}

// serveStatus reports the server's status, then its plan for the
// manifest (if any). An apply or deploy in progress isn't waited for: the
// status says so, without a plan.
func serveStatus(ctx context.Context, h host.Host, lock Locker, req Request, send func(Message)) error {
	st, err := engine.Status(ctx, h, req.Sites)
	if err != nil {
		return err
	}
	res := &StatusResult{ServerStatus: *st}
	defer func() { send(Message{Type: "result", Status: res}) }()
	if lock != nil {
		unlock, err := lock(LockApply)
		if err != nil {
			res.Busy = err.Error()
			return nil
		}
		// Only to see whether something is running: status is asked often
		// (monitoring), and must never make a deploy fail by holding it.
		unlock()
	}
	if req.Manifest == nil {
		return nil
	}
	err = prepare(req.Manifest)
	if err == nil {
		err = checkOS(h, req.Manifest.OS)
	}
	var obs *state.Observed
	if err == nil {
		obs, err = engine.Observe(ctx, h, req.Manifest)
	}
	if err != nil {
		res.PlanError = err.Error()
		return nil
	}
	send(Message{Type: "plan", Plan: engine.Compute(req.Manifest, obs).Redacted()})
	return nil
}

// serveReboot reboots the server, unless an apply, a deploy or an import
// is running: it would cut them off halfway. (Unattended upgrades hold off
// a shutdown themselves until they're done.) The reboot starts two seconds
// after the result is sent, so the result gets out first.
func serveReboot(ctx context.Context, h host.Host, lock Locker, send func(Message)) error {
	if lock != nil {
		for _, l := range []Lock{LockApply, LockContent} {
			unlock, err := lock(l)
			if err != nil {
				return err
			}
			defer unlock()
		}
	}
	b, err := h.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}
	if _, err := h.Run(ctx, host.Cmd{Argv: []string{"systemd-run", "--on-active=2", "--timer-property=AccuracySec=100ms",
		"--description=Reboot for trellis server reboot", "systemctl", "reboot"}}); err != nil {
		return fmt.Errorf("schedule the reboot: %w", err)
	}
	send(Message{Type: "result", Reboot: &RebootResult{BootID: strings.TrimSpace(string(b))}})
	return nil
}

// serveRelease handles deploy and rollback, as web. They share a lock
// with apply, so a deploy never runs during provisioning.
func serveRelease(ctx context.Context, h host.Host, lock Locker, req Request, send func(Message)) error {
	if lock != nil {
		unlock, err := lock(LockRelease)
		if err != nil {
			return err
		}
		defer unlock()
	}
	log := func(step, detail string) {
		send(Message{Type: "event", Event: &engine.Event{Op: string(req.Mode), Target: step, Message: detail}})
	}
	switch req.Mode {
	case ModeDeploy:
		if req.Deploy == nil {
			return fmt.Errorf("deploy request has no spec")
		}
		from := release.Current(ctx, h, req.Deploy.Site)
		if err := release.Activate(ctx, h, *req.Deploy, log); err != nil {
			return err
		}
		send(Message{Type: "result", Release: &ReleaseResult{From: from, To: req.Deploy.ID}})
	case ModeRollback:
		if req.Rollback == nil {
			return fmt.Errorf("rollback request has no site")
		}
		from, to, err := release.Rollback(ctx, h, req.Rollback.Site, req.Rollback.Units, log)
		if err != nil {
			return err
		}
		send(Message{Type: "result", Release: &ReleaseResult{From: from, To: to}})
	}
	return nil
}

// serveContent exports and imports databases.
func serveContent(ctx context.Context, h host.Host, lock Locker, req Request, in io.Reader, out io.Writer, send func(Message)) error {
	if lock != nil && req.Mode != ModeExport {
		unlock, err := lock(LockContent)
		if err != nil {
			return err
		}
		defer unlock()
	}
	log := func(step, detail string) {
		send(Message{Type: "event", Event: &engine.Event{Op: string(req.Mode), Target: step, Message: detail}})
	}
	switch {
	case req.Mode == ModeExport && req.Export != nil:
		// Data starts with the first bytes: an export that fails before
		// them is only an error.
		data := &dataWriter{start: func() { send(Message{Type: "data"}) }, w: ChunkWriter{out}}
		res, err := content.Export(ctx, h, *req.Export, data)
		if data.started {
			if cerr := data.w.Close(); err == nil {
				err = cerr
			}
		}
		if err != nil {
			return err
		}
		send(Message{Type: "result", Export: res})
	case req.Mode == ModeImport && req.Import != nil:
		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		res, err := content.Import(ctx, h, *req.Import, &untilGone{ChunkReader{R: in}, in, cancel}, log)
		if err != nil {
			if cause := context.Cause(ctx); cause != nil && ctx.Err() != nil {
				err = cause
			}
			return err
		}
		send(Message{Type: "result", Import: res})
	case req.Mode == ModeUndo && req.Undo != nil:
		res, err := content.Undo(ctx, h, *req.Undo, log)
		if err != nil {
			return err
		}
		send(Message{Type: "result", Undo: res})
	default:
		return fmt.Errorf("%s request has nothing to %s", req.Mode, req.Mode)
	}
	return nil
}

// dataWriter writes chunks, calling start before the first.
type dataWriter struct {
	start   func()
	started bool
	w       ChunkWriter
}

func (d *dataWriter) Write(p []byte) (int, error) {
	if !d.started {
		d.started = true
		d.start()
	}
	return d.w.Write(p)
}

// untilGone reads an import's chunks. The client keeps the connection open
// after them: when it closes, nobody is waiting for the import any more.
type untilGone struct {
	ChunkReader
	in     io.Reader
	cancel context.CancelCauseFunc
}

func (u *untilGone) Read(p []byte) (int, error) {
	ended := u.Ended()
	n, err := u.ChunkReader.Read(p)
	if u.Ended() && !ended {
		go func() {
			_, _ = io.Copy(io.Discard, u.in)
			u.cancel(errors.New("the connection closed, so nothing was changed"))
		}()
	}
	return n, err
}

// checkOS refuses to plan for a different operating system than the
// manifest was compiled for: repositories and packages are OS-specific, and
// an in-place OS upgrade should be a deliberate config change.
func checkOS(h host.Host, want string) error {
	if want == "" {
		return nil
	}
	b, err := h.ReadFile("/etc/os-release")
	if err != nil {
		return fmt.Errorf("read /etc/os-release: %w", err)
	}
	have := engine.OSRelease(b)
	if have != want {
		return fmt.Errorf("the server runs %s but trellis.yml says os: %s", have, want)
	}
	return nil
}
