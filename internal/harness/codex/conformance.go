package codex

import "watchtower/internal/harness"

// The module's side of the harness conformance suite
// (internal/harness/conformance): the recorded-output replays its failure
// and plan-usage cells run, and the cells it declares it cannot pass.

// ReplayFailure is the error a failed exec turn returns for the CLI's
// recorded JSONL output (failedTurn, the exec path's own reader).
func (module) ReplayFailure(recorded []byte) error {
	return failedTurn("", recorded)
}

// ReplayPlanUsage is the buckets ReadPlanUsage returns for a recorded
// account/rateLimits/read answer, read the way ReadUsage reads it.
func (module) ReplayPlanUsage(recorded []byte) ([]harness.UsageBucket, error) {
	snap, err := normalizeUsage(recorded, "conformance", UsageSnapshot{Quotas: []UsageQuota{}})
	if err != nil {
		return nil, err
	}
	return usageBuckets(snap), nil
}

// unsupported are the conformance cells Codex cannot pass, with why.
var unsupported = map[string]string{
	"llm/chat/pdf":                   "the Codex chat takes no PDF attachment (capability pdfs off)",
	"session/session-idle-notice":    "Codex gives no idle signal (no idle_signal capability)",
	"session/session-midturn-line":   "Codex takes no input mid-turn (no midturn_input capability)",
	"session/session-permission":     "Codex sessions have no permission wait (no permission_wait capability)",
	"session/session-phone-refusals": "Codex sessions have no permission wait for the phone to refuse (no permission_wait capability)",
	"feed/format-version":            "the session feed checks no rollout format version; adding one changes the feed (out of D7)",
}
