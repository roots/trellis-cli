package cli_test

import (
	"encoding/json"
	"testing"

	"github.com/roots/trellis-cli/v2/docs/guide"
)

func TestDocs(t *testing.T) {
	e := newEnv(t, "minimal")
	e.run("docs").want(t, 0, "concepts", "How Trellis works", "customizing", "servers", "agents", "Run `trellis docs <topic>` to read one.")

	page, _ := guide.Page("concepts")
	if r := e.run("docs", "concepts"); r.code != 0 || r.out != page {
		t.Errorf("exit %d, page:\n%s", r.code, r.out)
	}

	var got struct{ Name, Title, Markdown string }
	r := e.run("docs", "servers", "--json")
	if err := json.Unmarshal([]byte(r.out), &got); err != nil || got.Name != "servers" || got.Title != "Servers" || got.Markdown == "" {
		t.Errorf("%v: %s", err, r.out)
	}

	e.run("docs", "ansible").want(t, 1, `there's no "ansible" in the docs`, "topics: concepts, customizing, servers, agents")
}
