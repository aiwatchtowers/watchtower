package agy

import (
	"context"
	"encoding/json"
	"time"

	"watchtower/internal/llmusage"
)

// turnUsage is agy's count of a turn so far.
type turnUsage struct {
	Input      int64 `json:"inputTokens"`
	Output     int64 `json:"outputTokens"`
	CacheRead  int64 `json:"cachedReadTokens"`
	CacheWrite int64 `json:"cachedWriteTokens"`
}

// updateUsage is the count in a usage_update; nil when it has none.
func updateUsage(update json.RawMessage) *turnUsage {
	var u struct {
		Meta struct {
			Antigravity struct {
				Turn *turnUsage `json:"turnUsage"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	if json.Unmarshal(update, &u) != nil {
		return nil
	}
	return u.Meta.Antigravity.Turn
}

// readUsage is the turn's tokens: the usage of the answer or, for a turn that
// has none (cancelled, crashed), that of its last usage_update. Both count the
// turn so far, so they are never added up. thoughtTokens are part of
// outputTokens: input, output and cached reads alone make totalTokens (capture
// acp_prompt_mcp_turn). nil when agy named no usage.
func readUsage(answer, update json.RawMessage) *llmusage.Tokens {
	var u *turnUsage
	if json.Unmarshal(answer, &u) != nil || u == nil {
		if u = updateUsage(update); u == nil {
			return nil
		}
	}
	return &llmusage.Tokens{
		Input:        max(u.Input, 0),
		CacheRead:    max(u.CacheRead, 0),
		CacheWrite5m: max(u.CacheWrite, 0),
		Output:       max(u.Output, 0),
	}
}

// recordTurn writes the one llm_calls row of a turn (LLMUSAGE-01), also of a
// failed, cancelled or crashed one. This is the only writer of an agy row. A
// call that ended before its prompt was sent called no model and has none. A
// turn without reported tokens is estimated; one that agy could not run has
// zero tokens.
func recordTurn(ctx context.Context, start time.Time, r turnResult, prompt, output string, ok bool) llmusage.Tokens {
	if !r.prompted {
		return llmusage.Tokens{}
	}
	c := llmusage.Call{Provider: string(ID), Model: r.model, DurationMS: time.Since(start).Milliseconds(), OK: ok}
	switch {
	case r.tokens != nil:
		c.Tokens = *r.tokens
	case !r.notRun:
		c.Input, c.Output, c.Estimated = llmusage.EstimateTokens(prompt), llmusage.EstimateTokens(output), true
	}
	llmusage.Record(ctx, c)
	return c.Tokens
}
