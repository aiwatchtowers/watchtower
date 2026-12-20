package chatengine

import (
	"context"
	"database/sql"
	"fmt"

	"watchtower/internal/tools"
)

// A helper's browser_request is marked as waiting by the chat's MCP server
// (db.MarkChatHelperStepWaiting), another process, so no turn event says it.
// While a subscribed conversation shows such a step, open and not marked, the
// ticker of edit_rows.go reads it once a second and wakes the conversation
// when the mark is there. The step's end, its helper's and the answer's are
// the engine's own writes and wake by themselves: the step is only left.
//
// Locks as in edit_rows.go: helperWaits is under subMu.

// helperWaitStepsTx is the steps of msgs to watch.
func helperWaitStepsTx(ctx context.Context, tx *sql.Tx, msgs []FeedMessage) (map[int64]struct{}, error) {
	var ids []int64
	for _, m := range msgs {
		for _, h := range m.Helpers {
			if h.Status == "running" {
				ids = append(ids, h.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	in, args := inList(ids)
	//nolint:gosec // G202: in is "?,?,…" placeholders only
	steps, err := scanHelperWaits(tx.QueryContext(ctx, `SELECT id, waiting FROM chat_turn_helper_events
		WHERE helper_id IN (`+in+`) AND kind = 'tool' AND name = ? AND waiting = 0 AND ended_at IS NULL`, append(args, tools.BrowserRequestTool)...))
	out := map[int64]struct{}{}
	for id := range steps {
		out[id] = struct{}{}
	}
	return out, err
}

// scanHelperWaits is step id -> marked as waiting.
func scanHelperWaits(rows *sql.Rows, err error) (map[int64]bool, error) {
	if err != nil {
		return nil, fmt.Errorf("reading the helpers' open steps: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		var waiting bool
		if err := rows.Scan(&id, &waiting); err != nil {
			return nil, fmt.Errorf("reading the helpers' open steps: %w", err)
		}
		out[id] = waiting
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the helpers' open steps: %w", err)
	}
	return out, nil
}

// watchedHelperWaitsLocked is every step a live subscription watches, with
// its conversation.
func (e *Engine) watchedHelperWaitsLocked() map[int64]int64 {
	out := map[int64]int64{}
	for s := range e.subs {
		for id := range s.helperWaits {
			out[id] = s.t.Conversation
		}
	}
	return out
}

// checkHelperWaits is one pass over the watched steps: a conversation with a
// step marked since is woken once; a step that ended, with its helper or
// alone, is left. Nothing watched, nothing read; a failed read keeps the
// steps for the next pass.
func (e *Engine) checkHelperWaits() error {
	e.subMu.Lock()
	watched := e.watchedHelperWaitsLocked()
	e.subMu.Unlock()
	if len(watched) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(watched))
	for id := range watched {
		ids = append(ids, id)
	}
	in, args := inList(ids)
	//nolint:gosec // G202: in is "?,?,…" placeholders only
	open, err := scanHelperWaits(e.c.Read.QueryContext(e.stopCtx, `SELECT e.id, e.waiting
		FROM chat_turn_helper_events e JOIN chat_turn_helpers h ON h.id = e.helper_id
		WHERE e.id IN (`+in+`) AND e.ended_at IS NULL AND h.status = 'running'`, args...))
	if err != nil {
		return err
	}
	wake := map[int64]struct{}{}
	e.subMu.Lock()
	for id, conv := range watched {
		marked, still := open[id]
		if still && !marked {
			continue
		}
		if marked {
			wake[conv] = struct{}{}
		}
		for s := range e.subs {
			delete(s.helperWaits, id)
		}
	}
	e.subMu.Unlock()
	for conv := range wake {
		e.changed(conv)
	}
	return nil
}
