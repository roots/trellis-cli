package content

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/roots/trellis-cli/v2/internal/core/agent"
	"github.com/roots/trellis-cli/v2/internal/core/engine"
)

const (
	ModeExport = "content/export"
	ModeImport = "content/import"
	ModeUndo   = "content/undo"
	LockName   = "content"
)

var contentLock = agent.LockSpec{
	Kind:               agent.LockSecondary,
	Name:               LockName,
	ExclusiveWithApply: false,
	Unprivileged:       false,
}

// ExportMode returns the Layer 3 core/v1 ModeHandler for content/export.
func ExportMode() agent.ModeHandler { return exportHandler{} }

type exportHandler struct{}

func (exportHandler) Mode() string             { return ModeExport }
func (exportHandler) LockSpec() agent.LockSpec { return agent.LockSpec{Kind: agent.LockNone} }

func (exportHandler) Handle(ctx context.Context, env agent.ModeEnv, payload json.RawMessage) (any, error) {
	var req ExportRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, agent.NewError(agent.CodeInvalidRequest, "decode export request: "+err.Error(), "")
	}
	data := &dataWriter{
		start: func() { env.Send(agent.Message{Type: "data"}) },
		w:     ChunkWriter{env.Out},
	}
	res, err := Export(ctx, env.Host, req, data)
	if data.started {
		if cerr := data.w.Close(); err == nil {
			err = cerr
		}
	}
	return res, err
}

// ImportMode returns the Layer 3 core/v1 ModeHandler for content/import.
func ImportMode() agent.ModeHandler { return importHandler{} }

type importHandler struct{}

func (importHandler) Mode() string             { return ModeImport }
func (importHandler) LockSpec() agent.LockSpec { return contentLock }

func (importHandler) Handle(ctx context.Context, env agent.ModeEnv, payload json.RawMessage) (any, error) {
	var req ImportRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, agent.NewError(agent.CodeInvalidRequest, "decode import request: "+err.Error(), "")
	}
	log := func(step, detail string) {
		env.Send(agent.Message{Type: "event", Event: &engine.Event{Op: "import", Target: step, Message: detail}})
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	res, err := Import(ctx, env.Host, req, &untilGone{ChunkReader{R: env.In}, env.In, cancel}, log)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && ctx.Err() != nil {
			err = cause
		}
		return nil, err
	}
	return res, nil
}

// UndoMode returns the Layer 3 core/v1 ModeHandler for content/undo.
func UndoMode() agent.ModeHandler { return undoHandler{} }

type undoHandler struct{}

func (undoHandler) Mode() string             { return ModeUndo }
func (undoHandler) LockSpec() agent.LockSpec { return contentLock }

func (undoHandler) Handle(ctx context.Context, env agent.ModeEnv, payload json.RawMessage) (any, error) {
	var req UndoRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, agent.NewError(agent.CodeInvalidRequest, "decode undo request: "+err.Error(), "")
	}
	log := func(step, detail string) {
		env.Send(agent.Message{Type: "event", Event: &engine.Event{Op: "undo", Target: step, Message: detail}})
	}
	return Undo(ctx, env.Host, req, log)
}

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
