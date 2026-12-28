package localonly

import (
	"context"
	"errors"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
)

// ReasonOf is why work waits after an answer that is not AnswerReady.
func ReasonOf(a localserver.Answer) Reason {
	switch a {
	case localserver.AnswerNoModel:
		return ModelMissing
	case localserver.AnswerLate:
		return ServerSlow
	case localserver.AnswerInvalid:
		return ServerInvalid
	case localserver.AnswerElsewhere:
		return NotThisMac
	case localserver.AnswerRefused, localserver.AnswerUnknown, localserver.AnswerReady:
	}
	return ServerDown
}

// Check says why a call that must stay on this Mac would wait now: a Waiting,
// or nil when it would run. It asks what the guard asks, in the same order, but
// never loads the model. Of a model that is not loaded the context size is not
// known, and that is not held against it. A lock file that cannot be opened
// goes before a missing model: a call sent to the cloud needs the lock too.
func Check(ctx context.Context, ai config.AIConfig, d Deps) error {
	g := guard{d: d.withDefaults()}
	if err := g.available(ctx, ai.LocalOnly); err != nil {
		return err
	}
	c := &localCall{guard: g, run: ctx}
	st, err := g.d.CheckLoaded(ctx, localserver.Registered().ServerAddress(ai), ai.LocalOnly.Model)
	notReady := c.ready(st, err)
	var wait *Waiting
	if notReady != nil && (!errors.As(notReady, &wait) || !wait.Missing) {
		return notReady
	}
	if notReady == nil && st.ContextTokens > 0 {
		if err := c.roomy(st); err != nil {
			return err
		}
	}
	if err := lockable(); err != nil {
		return g.waiting(ctx, LockFileTrouble, err)
	}
	return notReady
}

// FailureReason is the word a screen tells Test's failures apart by: a Reason,
// "timed_out", or "" for one that has only its text.
func FailureReason(err error) string {
	var wait *Waiting
	var item *ItemError
	switch {
	case errors.As(err, &wait):
		return string(wait.Reason)
	case errors.As(err, &item) && item.Kind == TimedOut:
		return string(TimedOut)
	}
	return ""
}

// Test runs one made-up prompt the way a guarded call runs: the same checks,
// the model loaded, one call at a time. It returns the context the model runs
// with, also next to an error, 0 when that was not found out. When ctx is
// cancelled while the test waits for another call, that is a Busy: the model
// was not asked, so it is not to blame.
func Test(ctx context.Context, _ *config.Config, ai config.AIConfig, d Deps) (contextTokens int, err error) {
	g := guard{d: d.withDefaults()}
	// Before the model is loaded and again until the prompt's own check, the
	// guard waits for nothing but its locks.
	queued := true
	load, check := g.d.CheckLocal, g.d.CheckOnThisMac
	g.d.CheckLocal = func(ctx context.Context, baseURL, model string) (localserver.State, error) {
		queued = false
		st, err := load(ctx, baseURL, model)
		contextTokens, queued = st.ContextTokens, ctx.Err() == nil
		return st, err
	}
	g.d.CheckOnThisMac = func(ctx context.Context, baseURL, model string) (localserver.State, error) {
		queued = false
		return check(ctx, baseURL, model)
	}
	_, _, _, err = g.generateLocal(digest.WithSource(ctx, "probe"), ai, "", probePrompt, "")
	if queued && errors.Is(err, context.Canceled) {
		err = g.waiting(ctx, Busy, err)
	}
	return contextTokens, err
}
