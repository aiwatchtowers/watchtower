package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// WatchmanWaitingClause is the WHERE clause of a watchman item that waits
// for the owner (alias-free columns): parked or handed back with no
// feedback, or an answered handover whose next session failed to start for
// good — and not marked done by the owner. A stall item (the stall watch's
// stopped agent, done/parked with no feedback) waits by the first rule until
// Mark done. A guard item waits by the first rule too, so only when parked: a
// check, answered or open, and a call sent back to rewrite never do. The Desktop's
// `WatchmanItem.waitsForOwner` is the same rule on one item.
const WatchmanWaitingClause = `state = 'done' AND owner_done_at IS NULL AND ((outcome IN ('parked', 'handed') AND feedback = '')` +
	` OR (kind = 'handover' AND outcome = 'answered' AND error != '' AND error NOT IN ('` +
	WatchmanStartPending + `', '` + WatchmanStartClaimed + `')))`

// WatchmanDecidedClause is the WHERE clause of a finished twin decision
// (alias-free columns), as the journal counts them: not a pending, waiting,
// owner-marked-done, owner-first, superseded or check item, nor a guard item
// (a command, not one of the owner's questions) or a permission prompt sent
// back to be rewritten.
const WatchmanDecidedClause = `state = 'done' AND kind NOT IN ('check', 'guard') AND NOT ` + watchmanSentBackSQL + ` AND outcome NOT IN ('owner_first', 'superseded')` +
	` AND NOT (outcome IN ('parked', 'handed') AND owner_done_at IS NOT NULL) AND NOT (` + WatchmanWaitingClause + `)`

// watchmanStartsNightClause is the WHERE clause of an item that moves the
// journal to its night (alias-free columns): any but a command Watchman
// checks or sends back, which alone would open a night with "0 decided" over
// the last one's counts. The Desktop's `WatchmanItem.startsNight` is the same
// rule on one item.
const watchmanStartsNightClause = `(kind != 'guard' AND NOT ` + watchmanSentBackSQL + ` OR outcome = 'parked')`

// WatchmanWaitingForLearning counts the queued items of workbenchID that
// wait for its learning to end (spec 2026-11-21 §3, D5): every kind but
// permission (parked to the owner, or sent back to rewrite, at once), guard (refused at once) and
// stall, on a workbench
// Watchman is on for and still learning (WatchmanLearningSQL), whose wait
// point still waits — an ask-bound item's ask is open, or a handover's ask
// the twin answered as a question (WatchmanAskAnsweredByTwin: the twin
// still decides the handover) — and whose session
// is still armed (the lease's rule, watchmanItemArmedSQL: a handover by its
// arming row or a target). The twin leases none of them until then; the
// journal's busy line shows the count.
func (db *DB) WatchmanWaitingForLearning(workbenchID int64) (int, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM watchman_items
		JOIN watchman_workbenches w ON w.workbench_id = watchman_items.workbench_id
		WHERE watchman_items.workbench_id = ? AND watchman_items.state = 'queued'
		  AND watchman_items.kind NOT IN ('permission', 'guard', 'stall', 'merge', 'relevance', 'drive')
		  AND `+WatchmanLearningSQL("w")+`
		  AND (watchman_items.ref_kind <> 'ask' OR EXISTS (SELECT 1 FROM owner_asks a
		       WHERE a.id = watchman_items.ref_id AND (a.status = 'open'
		         OR (watchman_items.kind = 'handover' AND a.status IN ('answered', 'delivered')
		             AND EXISTS (SELECT 1 FROM watchman_items t WHERE t.ref_kind = 'ask' AND t.ref_id = a.id
		                         AND t.kind != 'handover' AND t.state = 'done' AND t.outcome = 'answered')))))
		  AND `+watchmanItemArmedSQL(), workbenchID).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting the watchman items waiting for learning on workbench %d: %w", workbenchID, err)
	}
	return n, nil
}

// WatchmanJournalSummary is what the Inbox's Watchman entry shows (the
// morning journal, spec 2026-11-16 §10).
type WatchmanJournalSummary struct {
	// UpdatedAt is the time of the newest item that starts a night
	// (watchmanStartsNightClause), else when Watchman was first turned on, or
	// its first item's when it is off by now.
	UpdatedAt time.Time
	// Waiting counts the items waiting for the owner, every night.
	Waiting int
	// NightStart is that item's night (zero before the first);
	// Decided and Unsure are that night's twin decisions and the unsure ones
	// among them.
	NightStart      time.Time
	Decided, Unsure int
}

// WatchmanNightStart is the start of the journal night t falls in: a night
// runs from 12:00 to 12:00 the next day in loc.
func WatchmanNightStart(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	y, m, d := t.Date()
	noon := time.Date(y, m, d, 12, 0, 0, 0, loc)
	if t.Before(noon) {
		return time.Date(y, m, d-1, 12, 0, 0, 0, loc)
	}
	return noon
}

// WatchmanJournalSummaryTx reads the Inbox entry's summary inside tx,
// nights in loc. With no item that starts a night it has only UpdatedAt, and
// is nil when Watchman was never turned on and has no item, or its enable
// time does not read (no card rather than an Inbox that fails). The newest night counts its finished
// twin decisions (WatchmanDecidedClause).
func WatchmanJournalSummaryTx(ctx context.Context, tx *sql.Tx, loc *time.Location) (*WatchmanJournalSummary, error) {
	var newest, enabled sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT MAX(created_at) FROM watchman_items WHERE `+watchmanStartsNightClause).Scan(&newest); err != nil {
		return nil, fmt.Errorf("reading the newest watchman item: %w", err)
	}
	if !newest.Valid {
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT MAX(enabled_at) FROM watchman_workbenches),
			(SELECT MIN(created_at) FROM watchman_items))`).Scan(&enabled); err != nil {
			return nil, fmt.Errorf("reading when watchman was turned on: %w", err)
		}
		if !enabled.Valid {
			return nil, nil
		}
		// An unreadable enable time shows no card, as the Mac did.
		if at, err := watchmanJournalTime("enabled_at", enabled.String); err == nil {
			return &WatchmanJournalSummary{UpdatedAt: at}, nil
		}
		return nil, nil
	}
	at, err := watchmanJournalTime("created_at", newest.String)
	if err != nil {
		return nil, err
	}
	s := &WatchmanJournalSummary{UpdatedAt: at, NightStart: WatchmanNightStart(at, loc)}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM watchman_items WHERE `+WatchmanWaitingClause).
		Scan(&s.Waiting); err != nil {
		return nil, fmt.Errorf("counting the watchman items waiting: %w", err)
	}
	y, m, d := s.NightStart.Date()
	end := time.Date(y, m, d+1, 12, 0, 0, 0, loc)
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(unsure), 0) FROM watchman_items
		WHERE created_at >= ? AND created_at < ? AND `+WatchmanDecidedClause, wmTime(s.NightStart), wmTime(end)).
		Scan(&s.Decided, &s.Unsure); err != nil {
		return nil, fmt.Errorf("reading the newest watchman night: %w", err)
	}
	return s, nil
}

func watchmanJournalTime(column, v string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, errors.Join(fmt.Errorf("watchman %s %q is not a time", column, v), err)
	}
	return t.UTC(), nil
}
