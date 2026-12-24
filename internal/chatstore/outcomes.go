package chatstore

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const outcomesHeader = "=== ACTIONS SINCE YOUR LAST MESSAGE ==="

// ActionOutcome is one agent_actions row as an outcomes block says it.
type ActionOutcome struct {
	ID                                       int64
	Tool, Status, Result, Error, DismissedAt string
}

// OutcomesText is AgentToolsContract.actionsSinceLastTurnBlock: one line per
// row, its status word (said; nil = the stored status, the Swift default),
// then the applied result or the error. "" for no rows. statusOnly leaves the
// result and the error out: either may quote raw text of a source kept on this
// Mac (a connector call stores the messages it read), and the block is part of
// the turn, so what filters a replay never sees it.
func OutcomesText(rows []ActionOutcome, said func(ActionOutcome) string, statusOnly bool) string {
	if len(rows) == 0 {
		return ""
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		status := r.Status
		if said != nil {
			status = said(r)
		}
		line := "- #" + strconv.FormatInt(r.ID, 10) + " " + r.Tool + ": " + status
		if statusOnly {
			lines = append(lines, line)
			continue
		}
		if r.Tool == builtinToolCallTool {
			// The call's output already went back to the model in its own turn, and a row's error can carry it:
			// the block says only the gate's fixed lifecycle words and what the owner's Allow always did.
			if words := builtinOutcomeWords(r); words != "" {
				line += " — " + words
			}
		} else if r.Status == "applied" && r.Result != "" {
			line += " — " + r.Result
		} else if r.Error != "" {
			line += " — " + r.Error
		}
		lines = append(lines, line)
	}
	return outcomesHeader + "\n" + strings.Join(lines, "\n")
}

// builtinToolCallTool is tools.BuiltinToolCallTool (chatstore does not import tools).
const builtinToolCallTool = "builtin_tool_call"

// builtinOutcomeWords is a builtin_tool_call row for the model: the gate's
// lifecycle (builtinLifecycleWords), then what Allow always did, joined by
// "; "; "" when neither applies. Mirrored by Swift
// AgentToolsContract.builtinOutcomeWords; the shared fixture pins both.
func builtinOutcomeWords(r ActionOutcome) string {
	keys, isObject := builtinResultKeys(r.Result)
	_, carriesOutput := keys["result"]
	var parts []string
	if life := builtinLifecycleWords(r.Status, r.Error, isObject && !carriesOutput); life != "" {
		parts = append(parts, life)
	}
	if rule := builtinRuleWords(keys); rule != "" {
		parts = append(parts, rule)
	}
	return strings.Join(parts, "; ")
}

// builtinResultKeys reads a builtin_tool_call row's result_json as raw values
// by key, so the tool's own output under "result" (any JSON, 1e400 included)
// is never converted. isObject is false for a result that is not a JSON
// object ("" is an empty one: a row with no result).
func builtinResultKeys(resultJSON string) (keys map[string]json.RawMessage, isObject bool) {
	if resultJSON == "" {
		return nil, true
	}
	if json.Unmarshal([]byte(resultJSON), &keys) != nil || keys == nil {
		return nil, false
	}
	return keys, true
}

// builtinLifecycleWords maps the gate's own fixed reasons (internal/chat
// gate.go, tools.registry_session.go, cmd registrySink.ClaimApproved) to
// fixed words — only when gateReason: the gate writes its reasons with no
// tool output on the row, while a failed call's error is the tool's own
// output (also stored under result_json's "result"), which may say
// "stopped". Any other error text is never copied: it can carry the output.
func builtinLifecycleWords(status, errText string, gateReason bool) string {
	if gateReason {
		switch {
		case errText == "stopped":
			return "stopped before it ran"
		case errText == "session ended before approval":
			return "expired: the chat ended first"
		case strings.HasPrefix(errText, "not approved within "):
			return "expired: not answered in time"
		case errText == "interrupted", errText == "session ended while the call ran; outcome unknown":
			return "interrupted: it may have run in part"
		case errText == "the session ended before the approved call was sent":
			return "not sent: the chat ended first"
		case strings.HasPrefix(errText, "the approved call could not be started: "),
			errText == "the approved call has no input",
			strings.HasPrefix(errText, "reading the approved input: "):
			return "not sent: it could not be started"
		case strings.HasPrefix(errText, "the approved input could not be sent: "):
			return "not sent: the approved input could not be sent"
		case errText == "the connector call failed":
			return "failed with no output"
		}
	}
	if status == "rejected" {
		return "denied"
	}
	return ""
}

// builtinRuleWords is what a builtin_tool_call row's Allow always did:
// "rule saved", "rule not saved: <error>", or "" when the owner pressed no
// Allow always. Each key is read on its own and only as a string (as the
// Swift reader does), so a malformed value is skipped, never the whole row.
func builtinRuleWords(keys map[string]json.RawMessage) string {
	if e := rawString(keys["rule_error"]); e != "" {
		return "rule not saved: " + e
	}
	if rawString(keys["rule"]) == "saved" {
		return "rule saved"
	}
	return ""
}

// rawString is raw as a JSON string; "" when it is absent or not a string.
func rawString(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// outcomesTx is what fills AgentActionFeed.outcomesBlock(after:): the conversation's
// proposals decided or applied at or after the previous owner message
// (after, Unix seconds, truncated to the second as the Mac's formatter
// writes it), for OutcomesText; none when nothing changed. The shared
// fixture testdata/outcomes_block_cases.json pins it against
// AgentActionQueries.fetchDecidedAfter + AgentToolsContract.actionsSinceLastTurnBlock.
func outcomesTx(tx *sql.Tx, conv int64, after float64) ([]ActionOutcome, error) {
	floor := OutcomesFloor(after)
	rows, err := tx.Query(`SELECT id, tool, status, result_json, error FROM agent_actions
		WHERE conversation_id = ? AND (decided_at >= ? OR applied_at >= ?)
		ORDER BY created_at ASC, id ASC`, conv, floor, floor)
	if err != nil {
		return nil, fmt.Errorf("reading action outcomes: %w", err)
	}
	defer rows.Close()
	var out []ActionOutcome
	for rows.Next() {
		var r ActionOutcome
		if err := rows.Scan(&r.ID, &r.Tool, &r.Status, &r.Result, &r.Error); err != nil {
			return nil, fmt.Errorf("reading action outcomes: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading action outcomes: %w", err)
	}
	return out, nil
}

// OutcomesFloor is AgentActionFeed.timestampString: UTC, whole seconds.
func OutcomesFloor(after float64) string {
	sec := int64(after)
	if float64(sec) > after { // floor, not toward zero, for a pre-1970 value
		sec--
	}
	return time.Unix(sec, 0).UTC().Format("2006-01-02T15:04:05Z")
}
