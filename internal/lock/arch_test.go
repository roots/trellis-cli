package lock

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// releases serves GitHub's API and downloads from memory.
type releases map[string][]byte

func (r releases) RoundTrip(req *http.Request) (*http.Response, error) {
	b, ok := r[req.URL.String()]
	if !ok {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func archive(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{{"LICENSE", "MIT"}, {name, body}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(f.body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

// Mailpit is pinned per architecture: each archive is checked against the
// digest GitHub publishes, and the binary inside is what's pinned.
func TestResolveArchTool(t *testing.T) {
	rel := releases{}
	type asset struct {
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"`
	}
	var assets []asset
	for _, arch := range ToolArchs {
		tgz := archive(t, "mailpit", "mailpit for "+arch)
		url := ToolArchURL("mailpit", "1.2.3", arch)
		rel[url] = tgz
		assets = append(assets, asset{url, "sha256:" + sum(tgz)})
	}
	api := "https://api.github.com/repos/axllent/mailpit/releases/latest"
	rel[api], _ = json.Marshal(map[string]any{"tag_name": "v1.2.3", "assets": assets})
	r := HTTPToolResolver{Client: &http.Client{Transport: rel}}

	tool, err := r.Resolve(context.Background(), "mailpit")
	if err != nil {
		t.Fatal(err)
	}
	if tool.Version != "1.2.3" || tool.SHA256 != "" || !tool.Pinned() {
		t.Fatalf("tool = %+v", tool)
	}
	for _, arch := range ToolArchs {
		if tool.Arch[arch] != sum([]byte("mailpit for "+arch)) {
			t.Errorf("%s: pinned %s, not the binary's sha256", arch, tool.Arch[arch])
		}
	}

	// An archive that isn't what GitHub says it is.
	rel[ToolArchURL("mailpit", "1.2.3", "arm64")] = archive(t, "mailpit", "tampered")
	if _, err := r.Resolve(context.Background(), "mailpit"); err == nil || !strings.Contains(err.Error(), "doesn't match GitHub's") {
		t.Errorf("err = %v", err)
	}
}
