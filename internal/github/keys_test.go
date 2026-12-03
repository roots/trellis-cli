package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestHTTPKeyFetcher(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/someone.keys" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, "ssh-ed25519 AAA one\n\nssh-rsa BBB two\n")
	}))
	defer srv.Close()

	keys, err := HTTPKeyFetcher{BaseURL: srv.URL}.GitHubKeys(context.Background(), "someone")
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"ssh-ed25519 AAA one", "ssh-rsa BBB two"}, keys); diff != "" {
		t.Error(diff)
	}
	if _, err := (HTTPKeyFetcher{BaseURL: srv.URL}).GitHubKeys(context.Background(), "nobody"); err == nil {
		t.Error("expected error for 404")
	}
}
