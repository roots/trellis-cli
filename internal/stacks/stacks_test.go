package stacks

import (
	"testing"

	"github.com/roots/trellis-cli/v2/internal/config"
)

func TestEveryTypeHasAStack(t *testing.T) {
	for _, typ := range config.SiteTypes {
		if Get(typ) == nil {
			t.Errorf("site type %s has no stack", typ)
		}
	}
}
