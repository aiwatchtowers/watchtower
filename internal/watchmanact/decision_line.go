package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// decisionLineMax bounds each part of a decision line; the journal row has
// the whole text.
const decisionLineMax = 600

// InsertDecisionLine adds the twin's decision on journal item itemID to the
// Watchman chat of the goal over its session's target, once. An item that is
// not finished, carries no decision of the twin's, or has no goal over it
// adds nothing. The line points at the journal row (db.WatchmanItemChatKey):
// the owner's OK or correction lands there, never on the message.
func InsertDecisionLine(ctx context.Context, d *db.DB, itemID int64) error {
	it, err := d.WatchmanItemByID(ctx, itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	text := decisionLine(it)
	if it.State != "done" || text == "" {
		return nil
	}
	if it.TargetID == 0 && it.SessionID == 0 {
		return nil // nothing to resolve: no write transaction for it
	}
	if err := d.WithTx(func(tx *sql.Tx) error {
		// The session's binding and the goal are read in the write
		// transaction: a session marked for deletion (PROJ-17) or a goal
		// taken away (watchmangoal.ClearTx) never gets a late line.
		target, err := decisionTarget(ctx, tx, it)
		if err != nil || target == 0 {
			return err
		}
		goal, err := db.WatchmanGoalFor(ctx, tx, target)
		if err != nil || goal == 0 {
			return err
		}
		conv, err := watchmangoal.ConversationFor(tx, goal)
		if err != nil {
			return err
		}
		_, err = db.InsertWatchmanChatNoteTx(tx, conv, text, db.WatchmanItemChatKey(itemID))
		return err
	}); err != nil {
		return fmt.Errorf("the decision line of watchman item %d: %w", itemID, err)
	}
	return nil
}

// decisionTarget is the target whose goal shows the item's decision: the
// item's own, else (an ask filed without target_id) the target its session
// is bound to now; 0 when neither has one. A session being deleted routes
// no note (PROJ-17).
func decisionTarget(ctx context.Context, q db.Querier, it db.WatchmanItem) (int64, error) {
	if it.TargetID != 0 || it.SessionID == 0 {
		return it.TargetID, nil
	}
	var target sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT target_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, it.SessionID).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the target of session %d: %w", it.SessionID, err)
	}
	return target.Int64, nil
}

// decided shows a finished item's decision in the goal's chat. The item is
// finished already: a line that cannot be written is logged and lost, and a
// stopping daemon does not cut it short.
func (t *Twin) decided(ctx context.Context, itemID int64) {
	if err := InsertDecisionLine(context.WithoutCancel(ctx), t.d.DB, itemID); err != nil {
		log.Printf("watchman twin: %v", err)
	}
}

// decisionLine is what the twin decided on it, in one or two lines; "" when
// it decided nothing (the owner was first, it is the owner's own merge, the
// item was overtaken, or it parked without a choice) or the item is a command
// the guard stopped or a prompt sent back: no line in the chat, which never shows a command.
func decisionLine(it db.WatchmanItem) string {
	if it.Kind == "guard" || db.WatchmanSentBack(it) {
		return ""
	}
	choice := strings.TrimSpace(it.Choice)
	var did string
	switch it.Outcome {
	case OutcomeAnswered:
		did = "Answered"
	case OutcomeHanded:
		did = "Handed on"
	case OutcomeApproved:
		did = "Approved"
	case OutcomeChanges:
		did = "Asked for changes"
	case OutcomeMerged:
		if db.WatchmanOwnerMergeRationale(it.Rationale) {
			return ""
		}
		did = "Merged"
	case OutcomeDeferredToEnd:
		did = "Left for the end"
	case OutcomeParked:
		if choice == "" {
			return ""
		}
		did = "Left for you"
	default:
		return ""
	}
	line := "**" + did + "**"
	if q := watchman.OneLine(it.Question, decisionLineMax); q != "" {
		line += " · " + q
	}
	if choice != "" {
		line += " → " + watchman.OneLine(choice, decisionLineMax)
	}
	if why := strings.TrimSpace(watchman.Redact(it.Rationale)); why != "" {
		line += "\n\n" + watchman.Clip(why, decisionLineMax)
	}
	return line
}
