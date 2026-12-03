package agent

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

func TestChunks(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 300000) // more than two chunks
	var direct bytes.Buffer
	w := ChunkWriter{&direct}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	encoded, err := io.ReadAll(Chunks(bytes.NewReader(data)))
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"writer": direct.Bytes(), "reader": encoded} {
		for rname, r := range map[string]io.Reader{"whole": bytes.NewReader(b), "bytes": iotest.HalfReader(bytes.NewReader(b)), "with EOF": iotest.DataErrReader(bytes.NewReader(b))} {
			c := &ChunkReader{R: io.MultiReader(r, bytes.NewReader([]byte("what follows")))}
			got, err := io.ReadAll(c)
			if err != nil || !bytes.Equal(got, data) || !c.Ended() {
				t.Errorf("%s, %s: %v, %d of %d bytes", name, rname, err, len(got), len(data))
			}
			if rest, _ := io.ReadAll(c.R); string(rest) != "what follows" {
				t.Errorf("%s, %s: read into what follows: %q left", name, rname, rest)
			}
		}
		// Cut anywhere, it isn't the end.
		for _, n := range []int{0, 2, 4, 100, len(b) / 2, len(b) - 4, len(b) - 1} {
			c := &ChunkReader{R: bytes.NewReader(b[:n])}
			if _, err := io.ReadAll(c); !errors.Is(err, ErrCut) || c.Ended() {
				t.Errorf("%s cut at %d: %v", name, n, err)
			}
		}
	}
	// An error reading the source doesn't end the chunks.
	b, err := io.ReadAll(Chunks(io.MultiReader(bytes.NewReader(data), iotest.ErrReader(errors.New("lost")))))
	if err == nil || err.Error() != "lost" {
		t.Error(err)
	}
	if _, err := io.ReadAll(&ChunkReader{R: bytes.NewReader(b)}); !errors.Is(err, ErrCut) {
		t.Errorf("a source that failed passes for the end: %v", err)
	}
	if _, err := io.ReadAll(&ChunkReader{R: bytes.NewReader([]byte("Welcome to Ubuntu"))}); err == nil {
		t.Error("text passes for chunks")
	}
}
