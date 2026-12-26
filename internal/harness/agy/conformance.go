package agy

import "watchtower/internal/harness"

// ReplayPlanUsage is the buckets ReadPlanUsage returns for a recorded
// `agy usage --json` answer (the conformance suite's plan-usage cell).
func (module) ReplayPlanUsage(recorded []byte) ([]harness.UsageBucket, error) {
	return parsePlanUsage(recorded)
}

const noSessionRow = "the module has no session row in the transport suite until its launch, hooks and feed land"

// unsupported are the conformance cells agy cannot pass, with why.
var unsupported = map[string]string{
	"setup/auth/signed_out":                 "the sign-in state is the exit of `agy login --status`, not a home folder: the suite's binary exits 0, which reads as signed in (TestAgyAuthStatus covers the other exits)",
	"setup/auth/unknown":                    "the sign-in state is the exit of `agy login --status`, not a home folder: the suite's binary exits 0, which reads as signed in (TestAgyAuthStatus covers the other exits)",
	"session/session-analytics":             noSessionRow,
	"session/session-compressed-transcript": noSessionRow,
	"session/session-failure":               noSessionRow,
	"session/session-foreign-id":            noSessionRow,
	"session/session-idle-notice":           noSessionRow,
	"session/session-interrupt":             noSessionRow,
	"session/session-midturn-line":          noSessionRow,
	"session/session-not-watched":           noSessionRow,
	"session/session-older-event":           noSessionRow,
	"session/session-permission":            noSessionRow,
	"session/session-phone-refusals":        noSessionRow,
	"session/session-prompt":                noSessionRow,
	"session/session-start-sources":         noSessionRow,
	"session/session-stop":                  noSessionRow,
	"session/session-subagent-feed":         noSessionRow,
	"session/session-subagents":             noSessionRow,
	"session/session-tool":                  noSessionRow,
	"session/session-transcript":            noSessionRow,
	"session/session-unreadable-rollout":    noSessionRow,
}
