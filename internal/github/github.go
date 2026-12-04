// Package github talks to GitHub: it downloads releases (trellis new starts
// a site from Bedrock's latest one), and sets up Actions deploys through the
// GitHub CLI (trellis ci github).
package github

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// API is GitHub's REST API.
const API = "https://api.github.com"

// Client talks to GitHub's API without authentication (new makes one or
// two requests, well under the anonymous rate limit).
type Client struct {
	// BaseURL is the API's address (default API; tests use their own).
	BaseURL string
	HTTP    *http.Client
	// UserAgent names the client, as GitHub's API requires one.
	UserAgent string
}

func (c Client) base() string {
	if c.BaseURL != "" {
		return strings.TrimSuffix(c.BaseURL, "/")
	}
	return API
}

func (c Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

// Release is a published release.
type Release struct {
	Tag        string `json:"tag_name"`
	TarballURL string `json:"tarball_url"`
}

// LatestRelease returns repo's (owner/name) latest release.
func (c Client) LatestRelease(ctx context.Context, repo string) (Release, error) {
	var r Release
	resp, err := c.get(ctx, c.base()+"/repos/"+repo+"/releases/latest", "application/vnd.github+json")
	if err != nil {
		return r, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return r, fmt.Errorf("%s's latest release: %w", repo, err)
	}
	if r.Tag == "" || r.TarballURL == "" {
		return r, fmt.Errorf("%s's latest release has no tag or tarball", repo)
	}
	return r, nil
}

// Extract downloads a release's tarball into dest, without the archive's
// top-level directory (GitHub's <owner>-<repo>-<sha>/).
func (c Client) Extract(ctx context.Context, r Release, dest string) error {
	resp, err := c.get(ctx, r.TarballURL, "")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("%s: %w", r.TarballURL, err)
	}
	if err := untar(tar.NewReader(gz), dest); err != nil {
		return fmt.Errorf("%s: %w", r.TarballURL, err)
	}
	return nil
}

func (c Client) get(ctx context.Context, url, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	ua := c.UserAgent
	if ua == "" {
		ua = "trellis-cli"
	}
	req.Header.Set("User-Agent", ua)
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			return nil, fmt.Errorf("GET %s: %s (GitHub's rate limit for anonymous requests; try again later)", url, resp.Status)
		}
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return resp, nil
}

// maxSize bounds what an archive may unpack to.
const maxSize = 256 << 20

// untar unpacks regular files, directories and symlinks that stay inside
// dest, dropping each name's first element.
func untar(tr *tar.Reader, dest string) error {
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("%s: outside the archive", h.Name)
		}
		_, rel, ok := strings.Cut(name, "/")
		if !ok || rel == "" {
			continue // the top-level directory itself, or a global header
		}
		target := filepath.Join(dest, filepath.FromSlash(rel))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > maxSize {
				return fmt.Errorf("archive unpacks to more than %d MB", maxSize>>20)
			}
			if err := writeFile(target, tr, os.FileMode(h.Mode).Perm()|0o600); err != nil {
				return err
			}
		case tar.TypeSymlink:
			link := path.Join(path.Dir(rel), h.Linkname)
			if path.IsAbs(h.Linkname) || link == ".." || strings.HasPrefix(link, "../") {
				return fmt.Errorf("%s: links outside the archive", h.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		}
	}
}

func writeFile(target string, r io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
