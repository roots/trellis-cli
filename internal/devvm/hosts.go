package devvm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/roots/trellis-cli/v2/internal/remote"
)

// Hosts keeps the VM's block in /etc/hosts:
//
//	## trellis-start-<vm>
//	192.168.105.2 example.test www.example.test
//	## trellis-end-<vm>
type Hosts struct {
	Path string // /etc/hosts
	Exec remote.Exec
	// In and Out are for sudo's password prompt.
	In  io.Reader
	Out io.Writer
}

// Block returns content with vm's block set to ip and names, replacing
// any earlier one; an empty ip removes it.
func Block(content []byte, vm, ip string, names []string) []byte {
	start, end := "## trellis-start-"+vm, "## trellis-end-"+vm
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(start) + `\n[\s\S]*?^` + regexp.QuoteMeta(end) + `\n?`)
	out := re.ReplaceAll(content, nil)
	if ip == "" {
		return out
	}
	if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
		out = append(out, '\n')
	}
	return append(out, fmt.Sprintf("%s\n%s %s\n%s\n", start, ip, strings.Join(names, " "), end)...)
}

// Set points names at ip, unless they already are. It returns whether it
// changed the file (which takes sudo).
func (h Hosts) Set(ctx context.Context, vm, ip string, names []string) (bool, error) {
	return h.update(ctx, vm, ip, names)
}

// Remove removes vm's block.
func (h Hosts) Remove(ctx context.Context, vm string) (bool, error) {
	return h.update(ctx, vm, "", nil)
}

func (h Hosts) update(ctx context.Context, vm, ip string, names []string) (bool, error) {
	cur, err := os.ReadFile(h.Path)
	if err != nil {
		return false, err
	}
	next := Block(cur, vm, ip, names)
	if bytes.Equal(cur, next) {
		return false, nil
	}
	tmp, err := os.CreateTemp("", "trellis-hosts-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(next); err != nil {
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	// cp keeps /etc/hosts's owner and mode.
	if err := h.Exec.Run(ctx, []string{"sudo", "cp", tmp.Name(), h.Path}, h.In, h.Out, h.Out); err != nil {
		return false, fmt.Errorf("updating %s: %w", h.Path, err)
	}
	return true, nil
}
