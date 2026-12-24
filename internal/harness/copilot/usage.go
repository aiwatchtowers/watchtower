package copilot

import (
	"context"
	"encoding/json"
	"time"

	"watchtower/internal/llmusage"
)

// readUsage reads the usage of a prompt's answer; nil when it has none.
// inputTokens is fresh input and thoughtTokens are beside outputTokens (the
// five add up to totalTokens, C0 capture 0.6); reasoning is output like any
// other. ACP carries no credits or price, so the cost stays empty.
func readUsage(raw json.RawMessage) *llmusage.Tokens {
	var u *struct {
		Input      int64 `json:"inputTokens"`
		Output     int64 `json:"outputTokens"`
		Thought    int64 `json:"thoughtTokens"`
		CacheRead  int64 `json:"cachedReadTokens"`
		CacheWrite int64 `json:"cachedWriteTokens"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil || u == nil {
		return nil
	}
	return &llmusage.Tokens{
		Input:        max(u.Input, 0),
		CacheRead:    max(u.CacheRead, 0),
		CacheWrite5m: max(u.CacheWrite, 0),
		Output:       max(u.Output, 0) + max(u.Thought, 0),
	}
}

// recordCall writes the call's one llm_calls row (LLMUSAGE-01). A turn the
// agent got but told no usage of is estimated; a call that never got to its
// prompt spent nothing.
func recordCall(ctx context.Context, model string, start time.Time, r turnResult, prompt, output string, ok bool) llmusage.Tokens {
	c := llmusage.Call{Provider: string(ID), Model: model, DurationMS: time.Since(start).Milliseconds(), OK: ok}
	switch {
	case r.tokens != nil:
		c.Tokens = *r.tokens
	case r.prompted:
		c.Input, c.Output, c.Estimated = llmusage.EstimateTokens(prompt), llmusage.EstimateTokens(output), true
	}
	llmusage.Record(ctx, c)
	return c.Tokens
}
