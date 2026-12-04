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
			// The call's output already went back to the model in its own turn; the block says only what the
			// owner's Allow always did (the row stores the output nested under "result", tools.withRuleOutcome).
			if rule := builtinRuleWords(r.Result); rule != "" {
				line += " — " + rule
			} else if r.Error != "" {
				line += " — " + r.Error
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

// builtinRuleWords is what a builtin_tool_call row's Allow always did, for
// the model: "rule saved", "rule not saved: <error>", or "" when the owner
// pressed no Allow always (or the result is not an object).
func builtinRuleWords(resultJSON string) string {
	var res struct {
		Rule      string `json:"rule"`
		RuleError string `json:"rule_error"`
	}
	if json.Unmarshal([]byte(resultJSON), &res) != nil {
		return ""
	}
	switch {
	case res.RuleError != "":
		return "rule not saved: " + res.RuleError
	case res.Rule == "saved":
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
