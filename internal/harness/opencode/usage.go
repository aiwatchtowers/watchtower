package opencode

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"watchtower/internal/llmusage"
)

// readUsage reads the usage of a prompt's answer, nil when it has none. The
// parts add up to totalTokens (capture L0-1), so inputTokens is fresh input
// and thoughtTokens are beside outputTokens; reasoning is output like any
// other. Reasoning and cached reads were captured with a stub provider (l1live
// A6); cache writes, and a paid provider's own counts, were not.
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

// readCost is the session's cost so far in a usage_update; nil when it names
// none, or one in another currency than USD.
func readCost(raw json.RawMessage) *float64 {
	var u struct {
		Cost *struct {
			Amount   *float64 `json:"amount"`
			Currency string   `json:"currency"`
		} `json:"cost"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil || u.Cost == nil || u.Cost.Amount == nil ||
		u.Cost.Currency != "USD" || *u.Cost.Amount < 0 || math.IsInf(*u.Cost.Amount, 0) {
		return nil
	}
	return u.Cost.Amount
}

// recordTurn writes the one llm_calls row of a turn (LLMUSAGE-01), also of a
// failed, cancelled or crashed one. This is the only writer of an OpenCode
// row. A call that ended before its prompt was sent called no model and has
// none. A turn without reported tokens is estimated.
func recordTurn(ctx context.Context, start time.Time, r turnResult, prompt, output string, ok bool) llmusage.Tokens {
	if !r.prompted {
		return llmusage.Tokens{}
	}
	c := llmusage.Call{Provider: string(ID), Model: r.model, DurationMS: time.Since(start).Milliseconds(), OK: ok}
	if r.tokens != nil {
		c.Tokens = *r.tokens
	} else {
		c.Input, c.Output, c.Estimated = llmusage.EstimateTokens(prompt), llmusage.EstimateTokens(output), true
	}
	c.ReportedCostUSD = r.cost
	llmusage.Record(ctx, c)
	return c.Tokens
}
