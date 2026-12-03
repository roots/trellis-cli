package github

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// KeyFetcher returns a GitHub user's public SSH keys.
type KeyFetcher interface {
	GitHubKeys(ctx context.Context, user string) ([]string, error)
}

// HTTPKeyFetcher fetches https://github.com/<user>.keys.
type HTTPKeyFetcher struct {
	Client  *http.Client
	BaseURL string // default https://github.com
}

func (h HTTPKeyFetcher) GitHubKeys(ctx context.Context, user string) ([]string, error) {
	base := h.BaseURL
	if base == "" {
		base = "https://github.com"
	}
	client := h.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+user+".keys", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", req.URL, resp.Status)
	}
	var keys []string
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			keys = append(keys, line)
		}
	}
	return keys, sc.Err()
}
