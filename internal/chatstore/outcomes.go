package chatstore

import (
	"database/sql"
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
		if r.Status == "applied" && r.Result != "" {
			line += " — " + r.Result
		} else if r.Error != "" {
			line += " — " + r.Error
		}
		lines = append(lines, line)
	}
	return outcomesHeader + "\n" + strings.Join(lines, "\n")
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
