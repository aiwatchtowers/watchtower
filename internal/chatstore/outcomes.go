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
// then the applied result or the error. "" for no rows.
func OutcomesText(rows []ActionOutcome, said func(ActionOutcome) string) string {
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
	var parts []string
	if life := builtinLifecycleWords(r.Status, r.Error); life != "" {
		parts = append(parts, life)
	}
	if rule := builtinRuleWords(r.Result); rule != "" {
		parts = append(parts, rule)
	}
	return strings.Join(parts, "; ")
}

// builtinLifecycleWords maps the gate's own fixed reasons (internal/chat
// gate.go, tools.registry_session.go) to fixed words. Any other error text is
// never copied: it can carry the tool's output.
func builtinLifecycleWords(status, errText string) string {
	switch {
	case errText == "stopped":
		return "stopped before it ran"
	case errText == "session ended before approval":
		return "expired: the chat ended first"
	case strings.HasPrefix(errText, "not approved within "):
		return "expired: not answered in time"
	case errText == "interrupted", errText == "session ended while the call ran; outcome unknown":
		return "interrupted: it may have run in part"
	case status == "rejected":
		return "denied"
	}
	return ""
}

// builtinRuleWords is what a builtin_tool_call row's Allow always did:
// "rule saved", "rule not saved: <error>", or "" when the owner pressed no
// Allow always. Each key is read on its own and only as a string (as the
// Swift reader does), so a malformed value is skipped, never the whole row.
func builtinRuleWords(resultJSON string) string {
	var res map[string]any
	if json.Unmarshal([]byte(resultJSON), &res) != nil {
		return ""
	}
	if e, ok := res["rule_error"].(string); ok && e != "" {
		return "rule not saved: " + e
	}
	if s, ok := res["rule"].(string); ok && s == "saved" {
		return "rule saved"
	}
	return ""
}

// outcomesBlockTx is AgentActionFeed.outcomesBlock(after:): the conversation's
// proposals decided or applied at or after the previous owner message
// (after, Unix seconds, truncated to the second as the Mac's formatter
// writes it), rendered for the model; "" when nothing changed. The shared
// fixture testdata/outcomes_block_cases.json pins it against
// AgentActionQueries.fetchDecidedAfter + AgentToolsContract.actionsSinceLastTurnBlock.
func outcomesBlockTx(tx *sql.Tx, conv int64, after float64) (string, error) {
	floor := OutcomesFloor(after)
	rows, err := tx.Query(`SELECT id, tool, status, result_json, error FROM agent_actions
		WHERE conversation_id = ? AND (decided_at >= ? OR applied_at >= ?)
		ORDER BY created_at ASC, id ASC`, conv, floor, floor)
	if err != nil {
		return "", fmt.Errorf("reading action outcomes: %w", err)
	}
	defer rows.Close()
	var out []ActionOutcome
	for rows.Next() {
		var r ActionOutcome
		if err := rows.Scan(&r.ID, &r.Tool, &r.Status, &r.Result, &r.Error); err != nil {
			return "", fmt.Errorf("reading action outcomes: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("reading action outcomes: %w", err)
	}
	return OutcomesText(out, nil), nil
}

// OutcomesFloor is AgentActionFeed.timestampString: UTC, whole seconds.
func OutcomesFloor(after float64) string {
	sec := int64(after)
	if float64(sec) > after { // floor, not toward zero, for a pre-1970 value
		sec--
	}
	return time.Unix(sec, 0).UTC().Format("2006-01-02T15:04:05Z")
}
