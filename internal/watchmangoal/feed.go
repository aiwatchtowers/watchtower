package watchmangoal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
)

// WriteFeed writes into the chat of each armed goal the lines it lacks: the
// commands Watchman decided, the status changes of the goal's tasks and the
// stops of their sessions (spec 2026-12-29-watchman-live-handover §2.3). It
// costs no model turn and enters a write transaction only for a goal that
// lacks a line. A goal that failed is in err, the others are written; what is
// missing comes with the next pass.
func WriteFeed(ctx context.Context, d *db.DB, now time.Time) (written int, err error) {
	return writeFeed(ctx, d, now, d.WithTx)
}

func writeFeed(ctx context.Context, d *db.DB, now time.Time, inTx func(func(*sql.Tx) error) error) (written int, err error) {
	goals, err := d.WatchmanFeed(ctx, now, noteText)
	errs := []error{err} // the goals that could not be read; Join drops a nil
	for _, g := range goals {
		var n int
		if err := inTx(func(tx *sql.Tx) (err error) {
			n, err = writeGoalLines(ctx, tx, g)
			return err
		}); err != nil {
			errs = append(errs, fmt.Errorf("writing the lines of goal %d: %w", g.Goal, err))
			continue
		}
		written += n
	}
	return written, errors.Join(errs...)
}

// writeGoalLines writes g's lines, read before tx: none when the goal was
// taken back or reached since, and no command line when another one was
// written since, as its count would cover the same commands twice.
func writeGoalLines(ctx context.Context, tx *sql.Tx, g db.WatchmanFeedGoal) (written int, err error) {
	armed, cursorHolds, err := db.WatchmanFeedStillValidTx(ctx, tx, g.Goal, g.GuardCursor)
	if err != nil || !armed {
		return 0, err
	}
	lines := g.Lines
	if !cursorHolds {
		lines = slices.DeleteFunc(slices.Clone(lines), func(l db.WatchmanFeedLine) bool {
			return strings.HasPrefix(l.Key, db.WatchmanGuardChatKeyPrefix)
		})
	}
	if len(lines) == 0 {
		return 0, nil
	}
	conv, err := ConversationFor(tx, g.Goal)
	if err != nil {
		return 0, err
	}
	for _, l := range lines {
		inserted, err := db.InsertWatchmanChatNoteTx(tx, conv, l.Text, l.Key)
		if err != nil {
			return 0, err
		}
		if inserted {
			written++
		}
	}
	return written, nil
}
