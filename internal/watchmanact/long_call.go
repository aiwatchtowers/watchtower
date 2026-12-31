package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/sessionmsg"
	"watchtower/internal/sessionstate"
	"watchtower/internal/tools"
	"watchtower/internal/watchmangoal"
)

// The long-call pass (spec 2026-12-29-watchman-manager-design §5.4, P15): a
// handed-over session whose one tool call runs watchmangoal.LongCallAfter is
// working, not stalled, so the stall watch never parks it; the owner is asked
// once per call, with a pending restart_session card in the goal's chat. The
// pass is part of CheckStalls: no model call, no check-in timer.
//
// Writers: this pass alone files the card (with its watchman_long_calls row,
// in one transaction) and closes it: at the call's end, on a Take back, when
// the session is gone. The owner approves or rejects it. The close moves only
// a pending row, so a yes that came first stands, and restart_session compares
// the call again before it stops anything; a yes it could not check deletes
// the call's row, and the next pass asks again.

// errLongCallCarded is the insert of a call another pass filed first.
var errLongCallCarded = errors.New("the owner is asked about this call already")

// errLongCallReleased is the insert for a session taken back or deleted
// meanwhile.
var errLongCallReleased = errors.New("the session is no longer handed over")

// errLongCallMoved is the insert for a session that moved to another goal (or
// out of one) meanwhile: the next pass asks in that goal's chat.
var errLongCallMoved = errors.New("the session moved to another goal")

// lostLongCallRace is whether err is an insert another writer was ahead of.
func lostLongCallRace(err error) bool {
	return errors.Is(err, errLongCallCarded) || errors.Is(err, errLongCallReleased) || errors.Is(err, errLongCallMoved)
}

// openCall is what one pass read of a session's open call.
type openCall struct {
	// known: the host and the session's log both answered.
	known bool
	// prompt: a permission prompt or a question may be on its screen: the call
	// waits for the owner and does not run.
	prompt bool
	watchmangoal.Activity
}

// checkLongCalls closes the cards whose call ended and files the ones due.
func (t *Twin) checkLongCalls(ctx context.Context, sessions []db.ArmedSession) {
	if t.d.Activity == nil {
		return
	}
	read := map[int64]openCall{}
	call := func(id int64) openCall {
		c, ok := read[id]
		if !ok {
			c = t.openCall(ctx, id)
			read[id] = c
		}
		return c
	}
	cards, err := t.d.DB.PendingLongCallCards()
	if err != nil {
		log.Printf("watchman long call: %v", err)
		return // a new call's card would stand beside an old one
	}
	for _, c := range cards {
		if ctx.Err() != nil {
			return
		}
		if err := t.closeLongCall(ctx, c, call); err != nil {
			log.Printf("watchman long call: session %d: %v", c.SessionID, err)
		}
	}
	for _, s := range sessions {
		if ctx.Err() != nil {
			return
		}
		a, now := call(s.SessionID), t.d.Clock()
		if !a.known || a.prompt || a.Since.IsZero() || now.Sub(a.Since) < watchmangoal.LongCallAfter {
			continue
		}
		if err := t.askLongCall(ctx, s, a.Activity, now); err != nil && !lostLongCallRace(err) {
			log.Printf("watchman long call: session %d: %v", s.SessionID, err)
		}
	}
}

// openCall reads the call session id has open now: none when the host runs no
// agent of it, and unknown when the host or the log cannot be read — then no
// card is filed or closed on it, and the next pass reads again.
func (t *Twin) openCall(ctx context.Context, id int64) openCall {
	run, ok, err := t.d.Live(ctx, id)
	if err != nil {
		return openCall{}
	}
	if !ok || run.Exited {
		return openCall{known: true}
	}
	a := t.d.Activity(ctx, id).OfRun(run.StartedAt)
	if !a.Known || a.Since.IsZero() {
		return openCall{known: a.Known}
	}
	state, row, fresh := askanswer.ReadState(ctx, t.d.DB, id, run, t.d.Clock())
	return openCall{known: fresh, prompt: sessionstate.DialogUp(row, state), Activity: a}
}

// closeLongCall closes card c when its session is gone, its call is no longer
// open or the owner took the session back. The closed card waits on nobody and
// stays readable in the chat. The call's row stays with it, except where the
// pass may ask again: after a Take back, should the session be handed over
// again during the same call, and for a parallel call of the same start.
func (t *Twin) closeLongCall(ctx context.Context, c db.LongCallCard, call func(int64) openCall) error {
	_, there, err := sessionmsg.LoadSession(ctx, t.d.DB, c.SessionID)
	if err != nil {
		return err //nolint:wrapcheck // LoadSession names the session
	}
	why, askAgain := watchmangoal.CallSessionGone(c.SessionID), false
	if there {
		if a := call(c.SessionID); a.known && !a.HasOpen(c.CallID, c.Started) {
			why, askAgain = watchmangoal.CallEnded(t.d.Clock()), a.OpenedAt(c.Started)
		} else {
			armed, err := t.d.DB.WatchmanItemArmed(c.SessionID, 0)
			if err != nil || armed {
				return err //nolint:wrapcheck // names the session
			}
			why, askAgain = watchmangoal.CallTakenBack(c.SessionID), true
		}
	}
	notify := func() {}
	err = t.d.DB.WithTx(func(tx *sql.Tx) error {
		closed, n, err := t.d.DB.SettleAgentActionsTx(tx, []int64{c.ActionID}, []string{"pending"}, why)
		if err != nil {
			return err //nolint:wrapcheck // names the action
		}
		notify = n
		if !askAgain || len(closed) == 0 { // the owner's answer came first
			return nil
		}
		return db.DeleteWatchmanLongCallTx(tx, c.SessionID, c.Started) //nolint:wrapcheck // names the session
	})
	if err != nil {
		return err //nolint:wrapcheck // names the action
	}
	notify()
	return nil
}

// askLongCall asks the owner once about the open call a of s: the card and the
// call's row in one transaction, or neither. A goal with no chat waits for
// one: the pass opens none. errLongCallCarded = another pass asked first.
func (t *Twin) askLongCall(ctx context.Context, s db.ArmedSession, a watchmangoal.Activity, now time.Time) error {
	carded, err := t.d.DB.WatchmanLongCallCarded(s.SessionID)
	if err != nil {
		return err //nolint:wrapcheck // names the session
	}
	if carded.Equal(a.Since) {
		return nil
	}
	goal, conv, err := t.goalChatOf(ctx, s.TargetID)
	if err != nil || conv == 0 {
		return err
	}
	started := db.WatchmanLongCallTime(a.Since)
	question := watchmangoal.LongCallQuestion(s.SessionID, a, now)
	card := map[string]any{"session_id": s.SessionID, "reason": question, db.WatchmanLongCallArg: started}
	if a.CallID != "" {
		card[db.WatchmanLongCallIDArg] = a.CallID
	}
	args, err := json.Marshal(card)
	if err != nil {
		return fmt.Errorf("writing the card: %w", err)
	}
	_, err = t.d.DB.InsertAgentAction(db.AgentAction{
		Tool: "restart_session", ArgsJSON: string(args), Reason: question,
		Surface: tools.SurfaceWatchman, ConversationID: conv,
		ContextType: db.WatchmanGoalContextType, ContextID: strconv.FormatInt(goal, 10),
		// No turn made it. An id of its own: the Mac hangs a card of an
		// unknown turn under the newest reply, but one of the empty turn is
		// taken for a decision line's (they have none) and never drawn.
		TurnID: fmt.Sprintf("long-call:%d:%s", s.SessionID, started),
		Status: "pending", TrustAtCreate: string(tools.TrustAsk),
	}, func(tx *sql.Tx, _ int64) error {
		// WATCHMAN-04: a session taken back meanwhile is the owner's own.
		armed, err := db.WatchmanItemArmedTx(tx, s.SessionID, 0)
		if err != nil {
			return err //nolint:wrapcheck // names the session
		}
		if !armed {
			return errLongCallReleased
		}
		// The card stands in the chat of the goal read above: the session, or
		// its target, may have moved since.
		var target int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(target_id, 0) FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL,
			s.SessionID).Scan(&target); errors.Is(err, sql.ErrNoRows) {
			return errLongCallReleased
		} else if err != nil {
			return fmt.Errorf("reading the target of session %d: %w", s.SessionID, err)
		}
		if now, err := db.WatchmanGoalFor(ctx, tx, target); err != nil {
			return err //nolint:wrapcheck // names the target
		} else if now != goal {
			return errLongCallMoved
		}
		put, err := db.PutWatchmanLongCallTx(tx, s.SessionID, a.Since, now)
		if err == nil && !put {
			err = errLongCallCarded
		}
		return err //nolint:wrapcheck // names the session
	})
	return err //nolint:wrapcheck // InsertAgentAction names itself
}

// goalChatOf is the goal over target and its Watchman chat; conv 0 = none.
func (t *Twin) goalChatOf(ctx context.Context, target int64) (goal, conv int64, err error) {
	if target == 0 {
		return 0, 0, nil
	}
	tx, err := t.d.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, 0, fmt.Errorf("reading the goal's chat: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if goal, err = db.WatchmanGoalFor(ctx, tx, target); err != nil || goal == 0 {
		return 0, 0, err //nolint:wrapcheck // names the target
	}
	conv, _, err = watchmangoal.ConversationOf(tx, goal)
	return goal, conv, err //nolint:wrapcheck // names the target
}
