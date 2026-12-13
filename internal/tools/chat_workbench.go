package tools

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"watchtower/internal/db"
)

// The chat context types ResolveChatWorkbench reads a workbench from (spec
// 2026-12-03-chat-workbench-parity-design §1, "Workbench tools in chats").
const (
	chatContextTarget          = "target"
	chatContextAutomation      = "automation"
	chatContextAutomationDraft = "automation_draft"
	chatContextReviewer        = "review_reviewer"
	chatContextAskExplain      = "owner_ask_explain"
)

// ResolveChatWorkbench is the workbench a chat works on, from its context:
// a target chat → the target's workbench; a Watchman goal chat → its
// target's, while it is still the hint the turn was composed with (0 = no
// hint: the target's now); the automation editor → the
// automation's (0 = a personal one); a spec review thread and a "Not clear?"
// chat → their ask's workbench; the Reviewer → the workbench its context
// names; the "New automation" chat (no context, or its draft context) →
// hint, the workbench its prompt names. Every other chat — main, Idea,
// Track, Meeting, Inbox Tune — is 0. A row or workbench that no longer
// exists, or a context id that does not parse, is 0 with no error: such a
// chat simply has no workbench (it keeps the workbench tools through their
// workbench_id argument). Only a failed read is an error.
//
// Called once per tool call by the chat bindings (cmd's chatWorkbenchFunc),
// so a workbench deleted mid-chat stops binding the next call.
func ResolveChatWorkbench(ctx context.Context, d *db.DB, contextType, contextID string, hint int64) (int64, error) {
	id, err := chatContextWorkbench(d, contextType, strings.TrimSpace(contextID), hint)
	if err != nil || id <= 0 {
		return 0, err
	}
	return liveWorkbench(ctx, d, id)
}

// chatContextWorkbench is the workbench id the context names, not yet
// checked to exist.
func chatContextWorkbench(d *db.DB, contextType, contextID string, hint int64) (int64, error) {
	switch contextType {
	case chatContextTarget:
		return targetWorkbench(d, contextID)
	case db.WatchmanGoalContextType:
		// A goal chat works on its target's workbench. The turn pins the
		// one it was composed with (`--chat-workbench`): a target moved to
		// another workbench since leaves this turn with none, so it never
		// acts on a workbench its prompt did not show; the next turn
		// follows the target.
		id, err := targetWorkbench(d, contextID)
		if err != nil || (hint != 0 && id != hint) {
			return 0, err
		}
		return id, nil
	case chatContextAutomation:
		id, ok := parseRowID(contextID)
		if !ok {
			return 0, nil
		}
		a, err := d.GetAutomation(id)
		if errors.Is(err, db.ErrAutomationNotFound) {
			return 0, nil
		}
		if err != nil {
			return 0, fmt.Errorf("reading the chat's automation %d: %w", id, err)
		}
		return a.ProjectID, nil
	case db.SpecReviewThreadContextType, chatContextAskExplain:
		// "<workbench>:<ask>[:<item>]": the ask decides, not the leading id.
		return askWorkbench(d, contextField(contextID, 1))
	case chatContextReviewer:
		// "<workbench>:<branch>" or "<workbench>:f<folder>:<branch>": no ask.
		id, _ := parseRowID(contextField(contextID, 0))
		return id, nil
	case db.OrchestratorContextType:
		// The workbench's own console chat: its context id is the workbench;
		// a deleted one fails the call in workbenchArgOf.
		id, _ := parseRowID(contextID)
		return id, nil
	case "", chatContextAutomationDraft:
		return hint, nil
	}
	return 0, nil
}

// targetWorkbench is the workbench of the target whose id is raw; 0 for an
// id that does not parse, a target that no longer exists or one with none.
func targetWorkbench(d *db.DB, raw string) (int64, error) {
	id, ok := parseRowID(raw)
	if !ok {
		return 0, nil
	}
	t, err := d.GetTargetByID(int(id))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the chat's target %d: %w", id, err)
	}
	return t.WorkbenchID.Int64, nil
}

// askWorkbench is the workbench of the ask whose id is raw; 0 for an id that
// does not parse or an ask that no longer exists.
func askWorkbench(d *db.DB, raw string) (int64, error) {
	id, ok := parseRowID(raw)
	if !ok {
		return 0, nil
	}
	wb, err := d.OwnerAskWorkbenchID(id)
	if errors.Is(err, db.ErrAskNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the chat's ask %d: %w", id, err)
	}
	return wb, nil
}

// liveWorkbench is id while that workbench exists, else 0.
func liveWorkbench(_ context.Context, d *db.DB, id int64) (int64, error) {
	_, err := d.GetWorkbench(id)
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err //nolint:wrapcheck // db's message names the workbench
	}
	return id, nil
}

// contextField is the i-th ':'-separated field of a context id ("" past the end).
func contextField(contextID string, i int) string {
	fields := strings.Split(contextID, ":")
	if i >= len(fields) {
		return ""
	}
	return fields[i]
}
