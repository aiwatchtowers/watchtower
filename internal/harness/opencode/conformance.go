package opencode

import (
	"bytes"
	"encoding/json"
	"errors"

	"watchtower/internal/harness/acpkit"
)

// ReplayFailure is the error a call returns for OpenCode's recorded JSON-RPC
// error answer (conformance.FailureReplayer). auth is a capture; quota has the
// captured type and text of an event (L0-1), overload and rate-limit a
// documented type, all three in the shape of the captured auth answer. The
// real answers for quota and rate limit are in l1live A7 (TestOpenCodeL1Errors).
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
		return errors.New("opencode: the recorded answer is no error")
	}
	return typeFailure(&acpkit.RPCError{Code: line.Error.Code, Message: line.Error.Message, Data: line.Error.Data})
}

// unsupported are the conformance cells OpenCode cannot pass, with why.
var unsupported = map[string]string{
	"llm/batch/fail-quota":                  "a spent limit reaches ACP as a type, a text and at most the time until it ends, without plan numbers (l1live A7), so none is declared; the cell checks the typed failure alone (no quota capability)",
	"llm/chat/fail-quota":                   "a spent limit reaches ACP as a type, a text and at most the time until it ends, without plan numbers (l1live A7), so none is declared; the cell checks the typed failure alone (no quota capability)",
	"llm/chat/pdf":                          "no capture sends a PDF and Watchtower does not implement it yet, though OpenCode advertises embeddedContext, so an attached one is refused before the start (no pdfs capability, #3621)",
	"llm/chat/quick-connection-tool":        "no Quick Connections: an ACP agent takes a server whole, so its tools cannot be narrowed to the owner's list (no quick_connections capability)",
	"llm/chat/web-search":                   "no capture shows how a web search is offered or bounded, so none is (no web_search capability, #3621)",
	"llm/stream/fail-quota":                 "a spent limit reaches ACP as a type, a text and at most the time until it ends, without plan numbers (l1live A7), so none is declared; the cell checks the typed failure alone (no quota capability)",
	"llm/stream/quick-connection-tool":      "no Quick Connections: an ACP agent takes a server whole, so its tools cannot be narrowed to the owner's list (no quick_connections capability)",
	"llm/stream/read-folder":                "no capture shows how file reading is bounded to a folder, so a run that needs it is refused before the start (no read_folder capability, #3621)",
	"planusage/buckets":                     "OpenCode has no plan limits of its own: each provider it is signed in to enforces its own, and OpenCode reports none",
	"setup/auth/signed_in":                  "the sign-in state comes from the CLI's own answer, which the suite's silent stand-in binary does not give (TestOpenCodeAuthStatus covers it)",
	"setup/auth/signed_out":                 "the sign-in state comes from the CLI's own answer, which the suite's silent stand-in binary does not give (TestOpenCodeAuthStatus covers it)",
	"session/session-compressed-transcript": "OpenCode's event log is never compressed (no compressed_transcript capability)",
	"session/session-failure":               "a failed turn runs the Stop guard and ends as any other turn, with no agent_failed_at (no failure_signal capability)",
	"session/session-idle-notice":           "no OpenCode event reports an idle prompt (no idle_signal capability)",
	"session/session-interrupt":             "interrupt_signal is none: the plugin reports session.execution.interrupted as idle, so an interrupted turn ends as any other (the event: l1live B11)",
	"session/session-midturn-line":          "Watchtower's own lines wait until idle: no capture shows that every form OpenCode opens mid-turn reaches the plugin (no elicitation capability)",
	"session/session-not-watched":           "no transcript watch (no transcript_watch capability); a lost event stream is reported by the plugin instead (plugin_test.ts: stream lost while idle; its effect on the row: TestOpenCodeLostStreamHoldsEveryLine)",
	"session/session-permission":            "a permission prompt is a state only: no process holds it for an answer (no permission_wait capability, spec P4)",
	"session/session-phone-refusals":        "no permission_wait capability, so the phone can neither answer a prompt nor interrupt",
	"session/session-start-sources":         "no SessionStart hook: the workbench brief is a file every launch writes and the session's config names as instructions (TestOpenCodeBrief), the app chooses the session id, and a conversation the owner switches to in the TUI is not followed (plugin_test.ts: another top-level session writes nothing)",
	"session/session-subagents":             "no subagent start or stop hook: the plugin itself keeps the session working while a child runs (plugin_test.ts: idle with running child; its effect on the row: TestOpenCodeIdleWithRunningChildStaysWorking)",
	"session/session-tool":                  "the plugin makes no state call after a tool, so the row keeps the prompt's working (plugin_test.ts: the captured turn)",
	"session/session-unreadable-rollout":    "no transcript watch (no transcript_watch capability); a lost event stream is reported by the plugin instead (plugin_test.ts: stream lost while idle; its effect on the row: TestOpenCodeLostStreamHoldsEveryLine)",
}
