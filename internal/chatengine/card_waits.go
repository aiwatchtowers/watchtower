package chatengine

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// The main agent's browser_request files its browser_grant card from the
// chat's MCP server, another process, and then waits for the owner: no turn
// event follows until the answer or the card's expiry, so the feed would
// never show the card it waits on. While a subscribed conversation's live
// turn has that call open, the ticker of edit_rows.go looks once a second
// for a pending card newer than the ones the last read held and wakes the
// conversation for it. The call's start and end are the turn's own events,
// which set the watch and take it away; the card's end (an answer, the
// expiry, a withdrawal) ends the call. A helper's card is told by its step's
// mark (helper_waits.go); a sign-in card's verb returns at once.
//
// Locks as in edit_rows.go: cardWait is under subMu.

// cardWait is what a subscription watches while the call is open: after is
// the newest browser_grant row of the conversation at the last read.
type cardWait struct{ after int64 }

// asksBrowser: the live turn has a browser_request that has not ended.
func asksBrowser(steps []chatstore.Step) bool {
	return slices.ContainsFunc(steps, func(s chatstore.Step) bool {
		return s.Name == tools.BrowserRequestTool && (s.State == chatstore.StepRunning || s.State == chatstore.StepWaiting)
	})
}

// cardWaitTx is the watch of conv while its call is open; nil with none.
func cardWaitTx(ctx context.Context, tx *sql.Tx, conv int64, asking bool) (*cardWait, error) {
	if !asking {
		return nil, nil
	}
	var w cardWait
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM agent_actions
		WHERE conversation_id = ? AND tool = ?`, conv, db.BrowserGrantCardTool).Scan(&w.after); err != nil {
		return nil, fmt.Errorf("reading the chat's browser cards: %w", err)
	}
	return &w, nil
}

// watchedCardWaitsLocked is every conversation a live subscription watches,
// with the oldest row any of them last read (a wake too many is harmless).
func (e *Engine) watchedCardWaitsLocked() map[int64]int64 {
	out := map[int64]int64{}
	for s := range e.subs {
		if s.cardWait == nil {
			continue
		}
		conv := s.t.Conversation
		if after, ok := out[conv]; !ok || s.cardWait.after < after {
			out[conv] = s.cardWait.after
		}
	}
	return out
}

// checkCardWaits is one pass over the watched conversations: one with a
// pending card filed since its last read is woken once per card. Nothing
// watched, nothing read; a failed read keeps the watch for the next pass.
func (e *Engine) checkCardWaits() error {
	e.subMu.Lock()
	watched := e.watchedCardWaitsLocked()
	e.subMu.Unlock()
	if len(watched) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(watched))
	for conv := range watched {
		ids = append(ids, conv)
	}
	in, args := inList(ids)
	newest, err := scanCardWaits(e.c.Read.QueryContext(e.stopCtx, `SELECT conversation_id, MAX(id) FROM agent_actions
		WHERE conversation_id IN (`+in+`) AND tool = ? AND status = 'pending'
		GROUP BY conversation_id`, append(args, db.BrowserGrantCardTool)...))
	if err != nil {
		return err
	}
	var wake []int64
	e.subMu.Lock()
	for conv, after := range watched {
		id := newest[conv]
		if id <= after {
			continue
		}
		wake = append(wake, conv)
		for s := range e.subs {
			if s.t.Conversation == conv && s.cardWait != nil && s.cardWait.after < id {
				s.cardWait.after = id // woken once; its next read sets it anew
			}
		}
	}
	e.subMu.Unlock()
	for _, conv := range wake {
		e.changed(conv)
	}
	return nil
}

// scanCardWaits is conversation id -> its newest pending card.
func scanCardWaits(rows *sql.Rows, err error) (map[int64]int64, error) {
	if err != nil {
		return nil, fmt.Errorf("reading the chats' browser cards: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]int64{}
	for rows.Next() {
		var conv, id int64
		if err := rows.Scan(&conv, &id); err != nil {
			return nil, fmt.Errorf("reading the chats' browser cards: %w", err)
		}
		out[conv] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the chats' browser cards: %w", err)
	}
	return out, nil
}
