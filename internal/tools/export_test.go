package tools

import (
	"context"
	"maps"

	"watchtower/internal/db"
)

// UnmarkedReadToolsForTest is a copy of unmarkedReadTools for the external
// guard test's stale-entry check.
func UnmarkedReadToolsForTest() map[string]string { return maps.Clone(unmarkedReadTools) }

// ApplyWithBindingForTest is Apply with a live binding, as an inline apply
// (applyTrusted) passes it: Binding.Fence, BeforeEffect.
func (r *Registry) ApplyWithBindingForTest(ctx context.Context, id int64, live Binding) (*db.AgentAction, error) {
	return r.apply(ctx, id, live)
}
