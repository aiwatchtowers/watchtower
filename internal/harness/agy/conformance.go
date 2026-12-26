package agy

import (
	"bytes"
	"encoding/json"
	"errors"

	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit"
)

// ReplayPlanUsage is the buckets ReadPlanUsage returns for a recorded
// `agy usage --json` answer (the conformance suite's plan-usage cell).
func (module) ReplayPlanUsage(recorded []byte) ([]harness.UsageBucket, error) {
	return parsePlanUsage(recorded)
}

// ReplayFailure is the error a call returns for agy's recorded JSON-RPC error
// answer (conformance.FailureReplayer). Only auth is a capture
// (testdata/l0/acp_session_new_signed_out.golden.json). The other three
// recordings are synthetic, though the suite fixes their file names: quota has
// a sentence of the program and its changelog, overload and rate-limit have
// Google's status names. None of those was seen in an answer.
func (module) ReplayFailure(recorded []byte) error {
	var line struct {
		Error *struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(recorded), &line); err != nil {
		return err
	}
	if line.Error == nil {
		return errors.New("agy: the recorded answer is no error")
	}
	return typeFailure(&acpkit.RPCError{Code: line.Error.Code, Message: line.Error.Message, Data: line.Error.Data}, "")
}

const noSessionRow = "the module has no session row in the transport suite until its launch, hooks and feed land"

// unsupported are the conformance cells agy cannot pass, with why.
var unsupported = map[string]string{
	"llm/batch/fail-quota":                  "no quota refusal of agy has been captured, so no plan numbers are known (no quota capability)",
	"llm/chat/fail-quota":                   "no quota refusal of agy has been captured, so no plan numbers are known (no quota capability)",
	"llm/chat/pdf":                          "the agy chat takes no PDF attachment (no pdfs capability)",
	"llm/chat/quick-connection-tool":        "the tool guard allows the watchtower server alone, so quick connections are not mounted (no quick_connections capability)",
	"llm/chat/web-search":                   "the agent file leaves agy no web search, and a run that searches all the same is ended (no web_search capability)",
	"llm/stream/fail-quota":                 "no quota refusal of agy has been captured, so no plan numbers are known (no quota capability)",
	"llm/stream/quick-connection-tool":      "the tool guard allows the watchtower server alone, so quick connections are not mounted (no quick_connections capability)",
	"llm/stream/read-folder":                "the read-folder client is not built, as reads cannot yet be bounded to a folder (plan L2 step 1b), so a run that needs it is refused before the start (no read_folder capability)",
	"llm/stream/turn-cap-parallel":          "the module has no turn limit yet (no turn_cap capability)",
	"llm/stream/turn-cap-sequential":        "the module has no turn limit yet (no turn_cap capability)",
	"llm/stream/turn-cap-text":              "the module has no turn limit yet (no turn_cap capability)",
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
