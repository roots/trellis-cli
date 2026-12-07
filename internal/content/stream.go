package content

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Binary chunk framing for streaming database dumps alongside NDJSON agent
// messages (4-byte big-endian length header + bytes, zero-length terminator).

const maxChunk = 1 << 20

// ChunkWriter writes length-prefixed chunks to W.
type ChunkWriter struct{ W io.Writer }

func (c ChunkWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		part := p[:min(len(p), maxChunk)]
		if err := c.chunk(part); err != nil {
			return n, err
		}
		n += len(part)
		p = p[len(part):]
	}
	return n, nil
}

// Close writes the zero-length terminating chunk, leaving W open.
func (c ChunkWriter) Close() error { return c.chunk(nil) }

func (c ChunkWriter) chunk(p []byte) error {
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(p)))
	if _, err := c.W.Write(head[:]); err != nil {
		return err
	}
	_, err := c.W.Write(p)
	return err
}

// ErrCut indicates EOF before the zero-length terminating chunk.
var ErrCut = errors.New("the connection closed before the whole database had arrived")

// ChunkReader reads length-prefixed chunks from R until the terminating 0-byte chunk.
type ChunkReader struct {
	R    io.Reader
	left int
	end  error
}

func (c *ChunkReader) Read(p []byte) (int, error) {
	if c.end != nil {
		return 0, c.end
	}
	if c.left == 0 {
		var head [4]byte
		if _, err := io.ReadFull(c.R, head[:]); err != nil {
			return 0, c.fail(err)
		}
		n := binary.BigEndian.Uint32(head[:])
		if n == 0 {
			c.end = io.EOF
			return 0, io.EOF
		}
		if n > maxChunk {
			c.end = fmt.Errorf("a chunk of %d bytes: not a database", n)
			return 0, c.end
		}
		c.left = int(n)
	}
	n, err := c.R.Read(p[:min(len(p), c.left)])
	c.left -= n
	if err != nil {
		if err = c.fail(err); n > 0 {
			err = nil
		}
	}
	return n, err
}

// Ended reports whether the zero-length terminating chunk was read.
func (c *ChunkReader) Ended() bool { return c.end == io.EOF }

func (c *ChunkReader) fail(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = ErrCut
	}
	c.end = err
	return err
}

type chunker struct {
	r    io.Reader
	buf  []byte
	out  []byte
	done error
}

// Chunks wraps r as a length-prefixed chunk stream.
func Chunks(r io.Reader) io.Reader { return &chunker{r: r, buf: make([]byte, 4+64<<10)} }

func (c *chunker) Read(p []byte) (int, error) {
	for len(c.out) == 0 {
		if c.done != nil {
			return 0, c.done
		}
		n, err := c.r.Read(c.buf[4:])
		switch {
		case err == io.EOF && n == 0:
			c.done = io.EOF
		case err != nil && err != io.EOF:
			c.done = err
			if n == 0 {
				continue
			}
		case n == 0:
			continue
		}
		binary.BigEndian.PutUint32(c.buf, uint32(n))
		c.out = c.buf[:4+n]
	}
	n := copy(p, c.out)
	c.out = c.out[n:]
	return n, nil
}
