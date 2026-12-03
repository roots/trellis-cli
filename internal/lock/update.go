package lock

import (
	"context"
)

// UpdateOptions controls Update.
type UpdateOptions struct {
	// Refresh re-resolves entries that are already locked.
	Refresh bool
	// Tools resolves tool versions and checksums (nil: tools unchanged).
	Tools ToolResolver
}

// Update resolves what the lock pins and returns a new lock. Existing
// entries are kept unless opts.Refresh is set.
func Update(ctx context.Context, l *Lock, opts UpdateOptions) (*Lock, error) {
	out := *l
	if opts.Tools != nil {
		if err := updateTools(ctx, l, &out, opts.Tools, opts.Refresh); err != nil {
			return nil, err
		}
	}
	return &out, nil
}
