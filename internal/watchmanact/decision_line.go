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
	if it.State != "done" || text == "" || it.TargetID == 0 {
		return nil
	}
	if err := d.WithTx(func(tx *sql.Tx) error {
		// The goal is read in the write transaction: a goal taken away
		// (watchmangoal.ClearTx) never gets its chat made again by a late
		// line.
		goal, err := db.WatchmanGoalFor(ctx, tx, it.TargetID)
		if err != nil || goal == 0 {
			return err
		}
		conv, err := watchmangoal.ConversationFor(tx, goal)
		if err != nil {
			return err
		}
		return insertChatNote(tx, conv, text, db.WatchmanItemChatKey(itemID))
	}); err != nil {
		return fmt.Errorf("the decision line of watchman item %d: %w", itemID, err)
	}
	return nil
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
// item was overtaken, or it parked without a choice).
func decisionLine(it db.WatchmanItem) string {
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
	if q := oneLine(it.Question, decisionLineMax); q != "" {
		line += " · " + q
	}
	if choice != "" {
		line += " → " + oneLine(choice, decisionLineMax)
	}
	if why := strings.TrimSpace(watchman.Redact(it.Rationale)); why != "" {
		line += "\n\n" + watchman.Clip(why, decisionLineMax)
	}
	return line
}
