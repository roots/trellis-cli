package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct {
	name, body, link string
	dir              bool
	mode             int64
}

func tarball(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tar.TypeReg}
		if e.mode != 0 {
			h.Mode = e.mode
		}
		switch {
		case e.dir:
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		case e.link != "":
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, e.link, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// server is a fake GitHub with one release of roots/bedrock.
func server(t *testing.T, tgz []byte) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			http.Error(w, "no user agent", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/repos/roots/bedrock/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "1.29.0", "tarball_url": srv.URL + "/tarball/1.29.0"})
		case "/tarball/1.29.0":
			_, _ = w.Write(tgz)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLatestReleaseAndExtract(t *testing.T) {
	srv := server(t, tarball(t,
		entry{name: "roots-bedrock-abc123/", dir: true},
		entry{name: "roots-bedrock-abc123/composer.json", body: "{}"},
		entry{name: "roots-bedrock-abc123/web/wp-config.php", body: "<?php"},
		entry{name: "roots-bedrock-abc123/bin/run", body: "#!/bin/sh", mode: 0o755},
		entry{name: "roots-bedrock-abc123/web/index-link.php", link: "wp-config.php"},
	))
	c := Client{BaseURL: srv.URL, UserAgent: "trellis-cli/test"}
	r, err := c.LatestRelease(context.Background(), "roots/bedrock")
	if err != nil {
		t.Fatal(err)
	}
	if r.Tag != "1.29.0" {
		t.Errorf("tag = %q", r.Tag)
	}
	dest := t.TempDir()
	if err := c.Extract(context.Background(), r, dest); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "web", "wp-config.php")); string(b) != "<?php" {
		t.Errorf("wp-config.php = %q", b)
	}
	if fi, err := os.Stat(filepath.Join(dest, "bin", "run")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("bin/run: %v %v", fi, err)
	}
	if l, err := os.Readlink(filepath.Join(dest, "web", "index-link.php")); err != nil || l != "wp-config.php" {
		t.Errorf("link = %q, %v", l, err)
	}
}

func TestExtractRefusesPathsOutside(t *testing.T) {
	for name, e := range map[string]entry{
		"dot-dot":  {name: "top/../../evil", body: "x"},
		"link":     {name: "top/evil", link: "../../etc/passwd"},
		"abs link": {name: "top/evil", link: "/etc/passwd"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := server(t, tarball(t, e))
			c := Client{BaseURL: srv.URL}
			r := Release{Tag: "x", TarballURL: srv.URL + "/tarball/1.29.0"}
			err := c.Extract(context.Background(), r, t.TempDir())
			if err == nil || !strings.Contains(err.Error(), "outside the archive") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestRateLimitSaysSo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rate limited", http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := Client{BaseURL: srv.URL}.LatestRelease(context.Background(), "roots/bedrock")
	if err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("err = %v", err)
	}
}
