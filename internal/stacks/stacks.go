// Package stacks maps site types to their stacks.
package stacks

import (
	"github.com/roots/trellis-cli/v2/internal/config"
	"github.com/roots/trellis-cli/v2/internal/stack"
	"github.com/roots/trellis-cli/v2/internal/stack/wordpress"
)

// Get returns the stack for a site type (one of config.SiteTypes), or nil.
func Get(siteType string) stack.Stack {
	switch siteType {
	case config.TypeWordPress:
		return wordpress.Stack{}
	}
	return nil
}
