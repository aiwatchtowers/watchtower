package localonly

import (
	"context"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
)

// Check says why a call that must stay on this Mac would wait now: a Waiting,
// or nil when it would run. It asks what the guard asks, in the same order, but
// never loads the model. Of a model that is not loaded the context size is not
// known, and that is not held against it.
func Check(ctx context.Context, ai config.AIConfig, d Deps) error {
	g := guard{d: d.withDefaults()}
	if err := g.available(ctx, ai.LocalOnly); err != nil {
		return err
	}
	c := &localCall{guard: g, run: ctx}
	st, err := g.d.CheckLoaded(ctx, localserver.Registered().ServerAddress(ai), ai.LocalOnly.Model)
	if err := c.ready(st, err); err != nil {
		return err
	}
	if st.ContextTokens > 0 {
		if err := c.roomy(st); err != nil {
			return err
		}
	}
	if err := lockable(); err != nil {
		return g.waiting(ctx, LockFileTrouble, err)
	}
	return nil
}

// Test runs one made-up prompt the way a guarded call runs: the same checks,
// the model loaded, one call at a time. It returns the context the model runs
// with, also next to an error, 0 when that was not found out.
func Test(ctx context.Context, _ *config.Config, ai config.AIConfig, d Deps) (contextTokens int, err error) {
	g := guard{d: d.withDefaults()}
	check := g.d.CheckLocal
	g.d.CheckLocal = func(ctx context.Context, baseURL, model string) (localserver.State, error) {
		st, err := check(ctx, baseURL, model)
		contextTokens = st.ContextTokens
		return st, err
	}
	_, _, err = g.generateLocal(digest.WithSource(ctx, "probe"), ai, "", probePrompt)
	return contextTokens, err
}
