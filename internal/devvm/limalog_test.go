package devvm

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

type fakeLimactl struct{ out string }

func (f fakeLimactl) Run(_ context.Context, argv []string, _ io.Reader, stdout, _ io.Writer) error {
	if argv[1] != "--log-format=json" {
		return errors.New("no JSON log")
	}
	// In two writes, splitting a line.
	half := len(f.out) / 2
	_, _ = io.WriteString(stdout, f.out[:half])
	_, _ = io.WriteString(stdout, f.out[half:])
	if strings.Contains(f.out, "fatal") {
		return errors.New("exit status 1")
	}
	return nil
}

func TestLimaProgress(t *testing.T) {
	log := `{"level":"info","msg":"Starting the instance \"vm\" with VM driver \"vz\"","time":"t"}
{"level":"info","msg":"[hostagent] Waiting for the essential requirement 1 of 2: \"ssh\"","time":"t"}
not json
{"level":"info","msg":"READY. Run ` + "`limactl shell vm`" + ` to open the shell.","time":"t"}`
	var msgs, phases []string
	l := Lima{Exec: fakeLimactl{log}, Progress: func(m string) {
		msgs = append(msgs, m)
		if p := Phase(m); p != "" {
			phases = append(phases, p)
		}
	}}
	if err := l.Start(context.Background(), "vm"); err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 4 || msgs[2] != "not json" || strings.Join(phases, ", ") != "booting, waiting for SSH, ready" {
		t.Errorf("messages %q, phases %q", msgs, phases)
	}

	l = Lima{Exec: fakeLimactl{`{"level":"fatal","msg":"failed to start the instance","error":"disk is locked","time":"t"}`}}
	err := l.Start(context.Background(), "vm")
	if err == nil || !strings.Contains(err.Error(), "limactl start: exit status 1\nfailed to start the instance: disk is locked") {
		t.Errorf("error: %v", err)
	}
}
