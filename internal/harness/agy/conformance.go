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

// unsupported are the conformance cells agy cannot pass, with why.
var unsupported = map[string]string{
	"feed/seq-gap":                          "agy has no export to fetch a lost record from: its transcript is the only source",
	"llm/chat/pdf":                          "the agy chat takes no PDF attachment (no pdfs capability)",
	"llm/chat/quick-connection-tool":        "the tool guard allows the watchtower server alone, so quick connections are not mounted (no quick_connections capability)",
	"llm/chat/web-search":                   "the agent file leaves agy no web search, and a run that searches all the same is ended (no web_search capability)",
	"llm/stream/quick-connection-tool":      "the tool guard allows the watchtower server alone, so quick connections are not mounted (no quick_connections capability)",
	"setup/auth/signed_out":                 "the sign-in state is the exit of `agy login --status`, not a home folder: the suite's binary exits 0, which reads as signed in (TestAgyAuthStatus covers the other exits)",
	"setup/auth/unknown":                    "the sign-in state is the exit of `agy login --status`, not a home folder: the suite's binary exits 0, which reads as signed in (TestAgyAuthStatus covers the other exits)",
	"session/session-analytics":             "agent analytics has no reader of agy's transcripts yet (no analytics capability; its importer is a later task)",
	"session/session-compressed-transcript": "agy writes no compressed transcript (no compressed_transcript capability); one found compressed is shown as an unknown format",
	"session/session-idle-notice":           "no agy hook reports an idle prompt (no idle_signal capability)",
	"session/session-midturn-line":          "a line is held while agy works: no hook reports a question it asks mid-turn (no midturn_input and no elicitation capability)",
	"session/session-not-watched":           "the transcript_watch capability means a failed turn read from the transcript, and agy tells it in the Stop hook; the session host still marks a working row whose transcript is missing or unreadable (TestAgyWatch_MarksALostTranscript)",
	"session/session-permission":            "no agy hook reports its permission prompt, so the row stays working (no permission_wait capability)",
	"session/session-phone-refusals":        "agy sessions have no permission wait for the phone to refuse (no permission_wait capability)",
	"session/session-subagents":             "a subagent's start arrives as a SessionStart under its own conversation id, which the row ignores, and no subagent end was captured (no subagent_turns capability)",
	"session/session-unreadable-rollout":    "the transcript_watch capability means a failed turn read from the transcript, and agy tells it in the Stop hook; the session host still marks a working row whose transcript is missing or unreadable (TestAgyWatch_MarksALostTranscript)",
}
