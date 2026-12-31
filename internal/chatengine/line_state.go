package chatengine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/tools"
)

// agentLineTool is the goal chat's line to an agent (internal/watchmangoal).
// Its card is applied once the line is queued, which says nothing about its
// arrival, so the card shows the state of the message row instead (#3950).
const agentLineTool = "watchman_agent_line"

// The deliverer settles the row in no turn of the chat, so while a subscribed
// conversation shows a line that waits, the ticker of edit_rows.go reads its
// row once a second and wakes the conversation when the state or the hold
// changed. What to watch comes with each read of a subscription.
//
// Locks as in edit_rows.go: lineWaits is under subMu.

// lineWait is a waiting line's row as the last read had it.
type lineWait struct {
	conv        int64
	state, hold string
}

// lineRow is what a card needs of a line's message row.
type lineRow struct{ state, reason, hold, deliveredAt string }

func (r lineRow) waits() bool {
	return r.state == sessionmsg.StateQueued || r.state == sessionmsg.StateDelivering
}

// lineMessageID is the message an applied agent line queued; 0 for any other
// row.
func lineMessageID(tool, surface, status, resultJSON string) int64 {
	if tool != agentLineTool || surface != tools.SurfaceWatchman || status != "applied" {
		return 0
	}
	var r struct {
		MessageID int64 `json:"message_id"`
	}
	if json.Unmarshal([]byte(resultJSON), &r) != nil {
		return 0
	}
	return r.MessageID
}

// readLinesTx are the message rows of messages (by index), by id.
func readLinesTx(ctx context.Context, tx *sql.Tx, messages map[int]int64) (map[int64]lineRow, error) {
	if len(messages) == 0 {
		return nil, nil
	}
	in, args := inList(slices.Collect(maps.Values(messages)))
	return scanLineRows(tx.QueryContext(ctx, lineRowsSQL+in+`)`, args...))
}

// lineStatesTx sets the StateText and StateKind of actions, whose lines are messages (by
// index), and returns the ones that wait. A row that is gone leaves its card
// the status word.
func lineStatesTx(ctx context.Context, tx *sql.Tx, conv int64, actions []FeedAction, messages map[int]int64, now time.Time) (map[int64]lineWait, error) {
	lines, err := readLinesTx(ctx, tx, messages)
	if err != nil {
		return nil, err
	}
	var waits map[int64]lineWait
	for i, id := range messages {
		r, ok := lines[id]
		if !ok {
			continue
		}
		actions[i].StateText, actions[i].StateKind = r.text(now.Location()), r.kind()
		if r.waits() {
			if waits == nil {
				waits = map[int64]lineWait{}
			}
			waits[id] = lineWait{conv: conv, state: r.state, hold: r.hold}
		}
	}
	return waits, nil
}

const lineRowsSQL = `SELECT id, state, reason, hold_reason, COALESCE(delivered_at, '') FROM session_messages WHERE id IN (`

func scanLineRows(rows *sql.Rows, err error) (map[int64]lineRow, error) {
	if err != nil {
		return nil, fmt.Errorf("reading the chat's lines to agents: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]lineRow{}
	for rows.Next() {
		var id int64
		var r lineRow
		if err := rows.Scan(&id, &r.state, &r.reason, &r.hold, &r.deliveredAt); err != nil {
			return nil, fmt.Errorf("reading the chat's lines to agents: %w", err)
		}
		out[id] = r
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the chat's lines to agents: %w", err)
	}
	return out, nil
}

// The kinds of a line's state, which pick the card's icon and tone. A line
// typed but not sent waits: the owner's Return sends it.
const (
	lineWaiting = "waiting"
	lineDone    = "done"
	lineFailed  = "failed"
)

func (r lineRow) kind() string {
	switch {
	case r.state == db.SessionMessageDelivered && r.reason != db.SessionMessageTypedNotSubmitted:
		return lineDone
	case r.state == db.SessionMessageFailed:
		return lineFailed
	default:
		return lineWaiting
	}
}

// text is the state in the owner's words. "not delivered" is said only for a
// reason that settles a line nothing was typed for; one that may have gone in
// (a lost Return, a crash mid-way) reads "delivery not confirmed".
//
// Swift says the same for the Mac's goal chat, which reads the row itself
// (WatchtowerCore AgentLineState): a word changed here changes there, with
// both table tests (line_state_test.go, AgentLineStateTests).
func (r lineRow) text(loc *time.Location) string {
	switch r.state {
	case db.SessionMessageDelivered:
		if r.reason == db.SessionMessageTypedNotSubmitted {
			return "typed, not sent"
		}
		at, err := time.Parse(time.RFC3339, r.deliveredAt)
		if err != nil {
			return "delivered"
		}
		return "delivered " + at.In(loc).Format("15:04")
	case db.SessionMessageFailed:
		return failedLineText(r.reason)
	default:
		return waitingLineText(r.hold)
	}
}

func waitingLineText(hold string) string {
	switch hold {
	case sessionline.HoldAgentBusy:
		return "waiting: the agent is busy"
	case sessionline.HoldNeedsApproval, sessionhost.HeldDialog:
		return "waiting: the agent asks for a permission"
	case sessionhost.HeldPromptHasText:
		return "waiting: the session's input holds unsent text"
	default:
		return "waiting"
	}
}

func failedLineText(reason string) string {
	switch reason {
	case sessionmsg.ReasonDeliveryUnknown, sessionmsg.ReasonUnknownAfterRestart:
		return "delivery not confirmed"
	case sessionmsg.ReasonNotRunning:
		return "not delivered: the session is not running"
	case sessionmsg.ReasonNotFound, sessionmsg.ReasonNotAPeer:
		return "not delivered: the session is closed"
	case sessionmsg.ReasonLeftGoal:
		return "not delivered: the session left this goal"
	case sessionmsg.ReasonPromptNotCleared:
		return "not delivered: the session's input held unsent text"
	case sessionmsg.ReasonExpired:
		return "not delivered: the session could not take it in time"
	case sessionmsg.ReasonFolderGone:
		return "not delivered: the session's folder is gone"
	case sessionmsg.ReasonTooLarge:
		return "not delivered: the line is too long"
	default:
		return "not delivered: the session cannot take typed lines"
	}
}

// watchedLineWaitsLocked is every waiting line a live subscription watches.
func (e *Engine) watchedLineWaitsLocked() map[int64]struct{} {
	out := map[int64]struct{}{}
	for s := range e.subs {
		for id := range s.lineWaits {
			out[id] = struct{}{}
		}
	}
	return out
}

// checkLineWaits is one pass over the watched lines: a conversation with one
// whose state or hold changed since its last read, or that is gone, is woken
// once per change. Nothing watched, nothing read; a failed read keeps the
// lines for the next pass.
func (e *Engine) checkLineWaits() error {
	e.subMu.Lock()
	watched := e.watchedLineWaitsLocked()
	e.subMu.Unlock()
	if len(watched) == 0 {
		return nil
	}
	in, args := inList(slices.Collect(maps.Keys(watched)))
	current, err := scanLineRows(e.c.Read.QueryContext(e.stopCtx, lineRowsSQL+in+`)`, args...))
	if err != nil {
		return err
	}
	wake := map[int64]bool{}
	e.subMu.Lock()
	for s := range e.subs {
		for id, w := range s.lineWaits {
			if _, read := watched[id]; !read {
				continue // watched since: the next pass reads it
			}
			r := current[id] // a deleted row has no state
			if r.state == w.state && r.hold == w.hold {
				continue
			}
			wake[w.conv] = true
			if r.waits() {
				s.lineWaits[id] = lineWait{conv: w.conv, state: r.state, hold: r.hold} // woken once; its next read sets it anew
			} else {
				delete(s.lineWaits, id)
			}
		}
	}
	e.subMu.Unlock()
	for conv := range wake {
		e.changed(conv)
	}
	return nil
}
