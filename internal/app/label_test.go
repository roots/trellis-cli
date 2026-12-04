package app_test

import (
	"testing"

	"github.com/roots/trellis-cli/v2/internal/app"
	"github.com/roots/trellis-cli/v2/internal/config"
)

func TestServerLabel(t *testing.T) {
	dev := &config.Environment{Name: "development", Sites: []config.Site{{Name: "example.com"}}}
	prod := &config.Environment{Name: "production", Host: "203.0.113.10"}
	for _, c := range []struct {
		conn app.Connection
		e    *config.Environment
		want string
	}{
		{app.Connection{}, dev, "trellis-example.com"},
		{app.Connection{Lima: "other"}, dev, "other"},
		{app.Connection{Host: "192.0.2.7"}, dev, "192.0.2.7"},
		{app.Connection{}, prod, "203.0.113.10"},
		{app.Connection{Host: "192.0.2.7"}, prod, "192.0.2.7"},
		{app.Connection{Lima: "cv-prod"}, prod, "cv-prod"},
	} {
		f := &app.Factory{Conn: c.conn}
		if got := f.ServerLabel(c.e); got != c.want {
			t.Errorf("%s with %+v: %q, want %q", c.e.Name, c.conn, got, c.want)
		}
	}
}
