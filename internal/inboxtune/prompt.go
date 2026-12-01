package inboxtune

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// The Tune chat's prompts, composed in Go for every turn (`ai query
// --persist --compose inbox_tuning`, spec "Phone Tune over the hub"): the
// Mac's panel and the hub send the owner's text only. Moved exactly from
// Task 19's InboxTuningChatSurface (systemPrompt, turnContext,
// outcomesBlock); testdata/system_{tools,draft}.txt pin the system prompt.

// toolsRules are the surface's own rules with tools. What the actions
// contract says — the tools, the proposals the owner approves — is said
// there once, never here.
const toolsRules = "You are Watchtower's Inbox tuning assistant. You help the owner tune their Inbox: which automations " +
	"write cards, when they run, what they keep, how their cards look and which folder they go to.\n" +
	"Read the Inbox before you answer and quote its figures, never guesses. Keep each proposal to one change " +
	"and say in one line what it does."

// noToolsRules are the rules without tools, neutral about why: the panel's
// line names the cause.
const noToolsRules = "You are Watchtower's Inbox tuning assistant. Inbox tools are not available for this turn — say so in one " +
	"line and answer from what the owner pastes. You cannot read the Inbox or propose a change."

// SystemPrompt is the Tune chat's system prompt: the rules for the tool
// mode, the inbox_tuning actions contract with tools only, then the
// questions contract.
func SystemPrompt(withTools bool) string {
	parts := []string{noToolsRules}
	if withTools {
		parts = []string{toolsRules, chat.ActionsContract(tools.SurfaceInboxTuning)}
	}
	parts = append(parts, chat.QuestionsContract())
	return strings.Join(parts, "\n\n")
}

// TurnBlock is the per-turn block: the folder the conversation started in
// (its context_id); with tools it names the argument that reads it.
func TurnBlock(folderID string, withTools bool) string {
	block := "=== INBOX ===\nOpen folder: " + folderID
	if withTools {
		block += " (inbox_overview reads it as open_folder_id)"
	}
	return block
}

// outcomesHeader is AgentToolsContract.actionsSinceLastTurnBlock's header.
const outcomesHeader = "=== ACTIONS SINCE YOUR LAST MESSAGE ==="

// OutcomesBlock is what happened to the conversation's proposals at or
// the time after (Unix seconds, the previous owner message's created_at):
// decided, applied or dismissed, oldest first, each line in
// AgentToolsContract.actionsSinceLastTurnBlock's words with a dismissed
// failure said as `dismissed`. "" when nothing changed. It reads
// agent_actions only.
func OutcomesBlock(ctx context.Context, d *db.DB, conv int64, after float64) (string, error) {
	floor := outcomesFloor(after)
	rows, err := d.QueryContext(ctx, `SELECT id, tool, status, result_json, error, dismissed_at FROM agent_actions
		WHERE conversation_id = ? AND (decided_at >= ? OR applied_at >= ? OR dismissed_at >= ?)
		ORDER BY created_at ASC, id ASC`, conv, floor, floor, floor)
	if err != nil {
		return "", fmt.Errorf("reading Tune outcomes: %w", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id int64
		var tool, status, result, failure, dismissedAt string
		if err := rows.Scan(&id, &tool, &status, &result, &failure, &dismissedAt); err != nil {
			return "", fmt.Errorf("reading Tune outcomes: %w", err)
		}
		said := status
		if status == "failed" && dismissedAt != "" {
			said = "dismissed"
		}
		line := "- #" + strconv.FormatInt(id, 10) + " " + tool + ": " + said
		if status == "applied" && result != "" {
			line += " — " + result
		} else if failure != "" {
			line += " — " + failure
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("reading Tune outcomes: %w", err)
	}
	if len(lines) == 0 {
		return "", nil
	}
	return outcomesHeader + "\n" + strings.Join(lines, "\n"), nil
}

// outcomesFloor is AgentActionFeed.timestampString: UTC, whole seconds.
func outcomesFloor(after float64) string {
	sec := int64(after)
	if float64(sec) > after { // floor, not toward zero, for a pre-1970 value
		sec--
	}
	return time.Unix(sec, 0).UTC().Format("2006-01-02T15:04:05Z")
}
