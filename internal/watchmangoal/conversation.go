package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"watchtower/internal/db"
)

// OpenChat is the Watchman chat of targetID, opened from sessionID (the phone).
// targetID is the target of the goal the session shows (ShownGoalTarget):
// ErrStale when that is another target by now; a finished,
// deleted or shell session is refused as a hand-over refuses it.
func OpenChat(ctx context.Context, d *db.DB, sessionID, targetID int64) (convID int64, err error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("opening the Watchman chat: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	s, err := readSession(tx, sessionID)
	if err != nil {
		return 0, err
	}
	if !s.target.Valid {
		return 0, ErrStale
	}
	// The chat of the goal the session's screen shows: its own target's, or
	// an armed ancestor's.
	shown, err := ShownGoalTarget(tx, s.target.Int64)
	if err != nil {
		return 0, err
	}
	if shown != targetID {
		return 0, ErrStale
	}
	if convID, err = ConversationFor(tx, targetID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("opening the Watchman chat: %w", err)
	}
	return convID, nil
}

// SessionTarget is the target sessionID works on (0 = none), or why the
// session cannot be handed over.
func SessionTarget(ctx context.Context, d *db.DB, sessionID int64) (targetID int64, err error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, fmt.Errorf("reading session %d: %w", sessionID, err)
	}
	defer func() { _ = tx.Rollback() }()
	s, err := readSession(tx, sessionID)
	return s.target.Int64, err
}

// ConversationFor is targetID's Watchman chat, created (titled with the
// target's text) when there is none.
func ConversationFor(tx *sql.Tx, targetID int64) (convID int64, err error) {
	ref := strconv.FormatInt(targetID, 10)
	err = tx.QueryRow(`SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = ?
		ORDER BY updated_at DESC, id DESC LIMIT 1`, db.WatchmanGoalContextType, ref).Scan(&convID)
	if errors.Is(err, sql.ErrNoRows) {
		now := float64(time.Now().UnixNano()) / 1e9
		err = tx.QueryRow(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
			SELECT text, ?, ?, ?, ? FROM targets WHERE id = ? RETURNING id`,
			db.WatchmanGoalContextType, ref, now, now, targetID).Scan(&convID)
	}
	if err != nil {
		return 0, fmt.Errorf("opening the Watchman chat of target %d: %w", targetID, err)
	}
	return convID, nil
}

// ShownGoalTarget is the target whose goal the session's Watchman screen
// shows, the Mac's rule (WatchmanGoalQueries.shownGoalTarget): when an armed
// target on the way up from target covers it, the nearest target from target
// up that has a goal; otherwise target itself, where a hand-over writes. The
// walk stops at a target seen before, so a parent cycle ends it. The phone's
// record shows this goal, its progress and its Watchman chat.
func ShownGoalTarget(tx *sql.Tx, target int64) (int64, error) {
	var nearest int64
	covered := false
	seen := map[int64]bool{}
	for id := target; id != 0 && !seen[id]; {
		seen[id] = true
		var hasGoal, armed bool
		var parent sql.NullInt64
		err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE target_id = t.id),
				EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'target' AND ref_id = t.id), t.parent_id
			FROM targets t WHERE t.id = ?`, id).Scan(&hasGoal, &armed, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("reading the goal above target %d: %w", target, err)
		}
		if nearest == 0 && hasGoal {
			nearest = id
		}
		covered = covered || armed
		id = parent.Int64
	}
	if covered && nearest != 0 {
		return nearest, nil
	}
	return target, nil
}
