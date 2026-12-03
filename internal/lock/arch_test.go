package lock

import (
	"bytes"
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

// Mailpit is pinned per architecture by the sha256 GitHub publishes for
// each archive: one API request, nothing downloaded.
func TestResolveArchTool(t *testing.T) {
	type asset struct {
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"`
	}
	var assets []asset
	want := map[string]string{}
	for _, arch := range ToolArchs {
		url := ToolArchURL("mailpit", "1.2.3", arch)
		want[arch] = sum([]byte(url))
		assets = append(assets, asset{url, "sha256:" + want[arch]})
	}
	api := "https://api.github.com/repos/axllent/mailpit/releases/latest"
	rel := releases{}
	rel[api], _ = json.Marshal(map[string]any{"tag_name": "v1.2.3", "assets": assets})
	r := HTTPToolResolver{Client: &http.Client{Transport: rel}} // serves only the API: a download would 404

	tool, err := r.Resolve(context.Background(), "mailpit")
	if err != nil {
		t.Fatal(err)
	}
	if tool.Version != "1.2.3" || tool.SHA256 != "" || !tool.Pinned() || tool.Arch["amd64"] != want["amd64"] || tool.Arch["arm64"] != want["arm64"] {
		t.Fatalf("tool = %+v", tool)
	}

	// No digest for an architecture: nothing to pin it by.
	rel[api], _ = json.Marshal(map[string]any{"tag_name": "v1.2.3", "assets": assets[:1]})
	if _, err := r.Resolve(context.Background(), "mailpit"); err == nil || !strings.Contains(err.Error(), "no sha256") {
		t.Errorf("err = %v", err)
	}
}
