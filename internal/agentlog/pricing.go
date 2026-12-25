// Package agentlog turns coding-agent session transcripts into the
// normalized analytics rows of agent_log_* (spec
// docs/superpowers/specs/2026-10-15-agent-analytics-core-design.md).
package agentlog

import "watchtower/internal/pricing"

// PriceVersion is stamped on every priced row (see pricing.Version).
const PriceVersion = pricing.Version

// Cost prices one Claude API call (see pricing.Cost); a row of any agent is
// priced through CostFor.
func Cost(model, speed string, in, out, cacheRead, cw5m, cw1h int64) (float64, bool) {
	return pricing.Cost(model, speed, in, out, cacheRead, cw5m, cw1h)
}

// CostFor prices one API call of agent: a Codex call by the OpenAI table
// (pricing.CodexCost; both cache-write columns are its cache write), a
// SessionLogs agent's call by none (it bills in its own units: cost 0, "no
// price"), anything else by the Anthropic one (pricing.Cost).
func CostFor(agent, model, speed string, in, out, cacheRead, cw5m, cw1h int64) (float64, bool) {
	if agent == AgentCodex {
		return pricing.CodexCost(model, in, out, cacheRead, cw5m+cw1h)
	}
	if _, ok := sessionLogsOf(agent); ok {
		return 0, false
	}
	return pricing.Cost(model, speed, in, out, cacheRead, cw5m, cw1h)
}

// ModelTiers lists the priced models by output price, highest first (see
// pricing.ModelTiers).
func ModelTiers() []string { return pricing.ModelTiers() }
