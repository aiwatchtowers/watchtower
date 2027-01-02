package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"watchtower/internal/gitdir"
)

// The stall watch (00212, spec 2026-11-21-watchman-tuning §4b): the twin
// worker's count of pings per handed session whose agent stopped. Written
// only by the twin worker; pruned with the arming (PruneWatchmanStalls).

// WatchmanStallRow is one session's stall count.
type WatchmanStallRow struct {
	SessionID int64
	// StoppedAt is when the stopped state last counted began: the turn's
	// end, or the end of its background work when that came later.
	StoppedAt time.Time
	// Pings counts the pings delivered since the last progress (a new ask,
	// a finish, the worktree HEAD moved).
	Pings      int
	LastPingAt *time.Time
	// Head is the session's worktree HEAD at the last ping ("" = unread).
	Head string
	// AsksSeen is the session's ask count at the last ping.
	AsksSeen int
	// ParkedAt is when the stall was journalled (kind 'stall'); nil = not.
	ParkedAt *time.Time
	// LastDelivery is how the last counted ping went: "submitted" or
	// "typed" ("" = none since the last reset).
	LastDelivery string
	// RestartedFrom is the session a stall restart replaced (00216); 0 = none.
	RestartedFrom int64
}

// wmStallTime keeps the stall stamps' nanoseconds, so a stop and the ping
// before it compare exactly.
func wmStallTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func wmStallNullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return wmStallTime(*t)
}

func wmParseStallTime(column string, s sql.NullString) (*time.Time, error) {
	if !s.Valid || s.String == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s.String)
	if err != nil {
		return nil, fmt.Errorf("parsing watchman stall %s %q: %w", column, s.String, err)
	}
	return &t, nil
}

// WatchmanStall is sessionID's stall row; nil when it has none.
func (db *DB) WatchmanStall(sessionID int64) (*WatchmanStallRow, error) {
	r := WatchmanStallRow{SessionID: sessionID}
	var stopped string
	var lastPing, parked sql.NullString
	err := db.QueryRow(`SELECT stopped_at, pings, last_ping_at, head, asks_seen, parked_at, last_delivery, restarted_from
		FROM watchman_stalls WHERE session_id = ?`, sessionID).
		Scan(&stopped, &r.Pings, &lastPing, &r.Head, &r.AsksSeen, &parked, &r.LastDelivery, &r.RestartedFrom)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the watchman stall of session %d: %w", sessionID, err)
	}
	if r.StoppedAt, err = time.Parse(time.RFC3339Nano, stopped); err != nil {
		return nil, fmt.Errorf("parsing watchman stall stopped_at %q: %w", stopped, err)
	}
	if r.LastPingAt, err = wmParseStallTime("last_ping_at", lastPing); err != nil {
		return nil, err
	}
	if r.ParkedAt, err = wmParseStallTime("parked_at", parked); err != nil {
		return nil, err
	}
	return &r, nil
}

// UpsertWatchmanStall writes row as the session's stall row.
func (db *DB) UpsertWatchmanStall(row WatchmanStallRow) error {
	if err := upsertWatchmanStall(db, row); err != nil {
		return fmt.Errorf("writing the watchman stall of session %d: %w", row.SessionID, err)
	}
	return nil
}

func upsertWatchmanStall(ex sqlExecer, row WatchmanStallRow) error {
	_, err := ex.Exec(`INSERT INTO watchman_stalls (session_id, stopped_at, pings, last_ping_at, head, asks_seen, parked_at,
			last_delivery, restarted_from)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET stopped_at = excluded.stopped_at, pings = excluded.pings,
			last_ping_at = excluded.last_ping_at, head = excluded.head, asks_seen = excluded.asks_seen,
			parked_at = excluded.parked_at, last_delivery = excluded.last_delivery,
			restarted_from = excluded.restarted_from`,
		row.SessionID, wmStallTime(row.StoppedAt), row.Pings, wmStallNullTime(row.LastPingAt), row.Head, row.AsksSeen,
		wmStallNullTime(row.ParkedAt), row.LastDelivery, row.RestartedFrom)
	return err //nolint:wrapcheck // the callers name the session
}

// ClearWatchmanStallRestarting takes the owed-restart marker off the stall row
// was read from (the same stop), and writes nothing else: a row that is gone
// (its session taken back or armed again since the read) is not made again,
// and one of a later stop is left alone.
func (db *DB) ClearWatchmanStallRestarting(row WatchmanStallRow) error {
	_, err := db.Exec(`UPDATE watchman_stalls SET last_delivery = ''
		WHERE session_id = ? AND stopped_at = ? AND last_delivery = 'restarting'`, row.SessionID, wmStallTime(row.StoppedAt))
	if err != nil {
		return fmt.Errorf("clearing the owed restart of session %d: %w", row.SessionID, err)
	}
	return nil
}

// WatchmanStartedByRestart reports whether a stall restart started sessionID
// (a 'restart' claim names it, also one whose outcome was never recorded):
// such a session is never restarted again, whatever its stall row says.
func (db *DB) WatchmanStartedByRestart(sessionID int64) (bool, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE cause = 'restart' AND session_id = ?`,
		sessionID).Scan(&n); err != nil {
		return false, fmt.Errorf("reading whether session %d was started by a restart: %w", sessionID, err)
	}
	return n > 0, nil
}

// WatchmanRestartClaim is the newest 'restart' claim that replaces a stalled
// session: SessionID the session its launch created (0 = none recorded: the
// launch may or may not have happened), OK whether the start was confirmed,
// Failed whether its launch is known to have failed, StartedAt when it was
// claimed (to the second). All of one read.
type WatchmanRestartClaim struct {
	ID, SessionID int64
	OK, Failed    bool
	StartedAt     time.Time
}

// InFlight reports whether the claim has no outcome and is younger than
// WatchmanStartInFlight at now: its start may be under way.
func (c WatchmanRestartClaim) InFlight(now time.Time) bool {
	return !c.OK && !c.Failed && now.Sub(c.StartedAt) < WatchmanStartInFlight
}

// WatchmanRestartClaimFor is the newest restart claim replacing oldSession
// made at or after since (to the second: the stop of the stall episode the
// restart belongs to, so an earlier episode's claim is never reused); nil
// when there is none. Only a claim made for that session counts, never one
// found by what runs on the target.
func (db *DB) WatchmanRestartClaimFor(oldSession int64, since time.Time) (*WatchmanRestartClaim, error) {
	var c WatchmanRestartClaim
	var ok, failed int
	var at string
	err := db.QueryRow(`SELECT id, session_id, ok, failed, started_at FROM watchman_starts
		WHERE cause = 'restart' AND replaces_session_id = ? AND started_at >= ?
		ORDER BY id DESC LIMIT 1`, oldSession, wmTime(since.Truncate(time.Second))).Scan(&c.ID, &c.SessionID, &ok, &failed, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err == nil {
		c.StartedAt, err = time.Parse(time.RFC3339, at)
	}
	if err != nil {
		return nil, fmt.Errorf("reading the restart claim replacing session %d: %w", oldSession, err)
	}
	c.OK, c.Failed = ok != 0, failed != 0
	return &c, nil
}

// WatchmanRestartChainIn lists the other sessions of sessionID's chain of
// Watchman's restarts, by the start claims: what it replaced, what replaced it
// and every other replacement of those. They share one piece of work. Finished
// ones and failed launches included, rows being deleted left out.
func WatchmanRestartChainIn(ctx context.Context, q Querier, sessionID int64) ([]int64, error) {
	return restartSessions(ctx, q, watchmanChainSQL, sessionID)
}

// watchmanChainSQL is the CTE r(id) of session ?1's chain of restarts, itself
// included.
const watchmanChainSQL = `WITH RECURSIVE r(id) AS (
			SELECT ?1
			UNION SELECT CASE WHEN s.session_id = r.id THEN s.replaces_session_id ELSE s.session_id END
				FROM watchman_starts s JOIN r ON s.session_id = r.id OR s.replaces_session_id = r.id
				WHERE s.session_id <> 0 AND s.replaces_session_id <> 0)`

// WatchmanChainStartingIn reports whether a start of any session of sessionID's
// chain of restarts (WatchmanRestartChainIn), or a restart that replaces one,
// sessionID's own included, was claimed within WatchmanStartInFlight before now
// and has no outcome yet: its agent may be about to run, whether or not the
// claim names a session. An older claim is one whose process died. The claims
// that start sessionID itself or session except (0 = none) are left out.
// replaced is the session the start replaces, sessionID before others.
func WatchmanChainStartingIn(ctx context.Context, q Querier, sessionID, except int64, now time.Time) (replaced int64, starting bool, err error) {
	err = q.QueryRowContext(ctx, watchmanChainSQL+` SELECT replaces_session_id FROM watchman_starts
			WHERE ok = 0 AND failed = 0 AND started_at > ?2 AND session_id <> ?1 AND (?3 = 0 OR session_id <> ?3)
				AND (replaces_session_id IN (SELECT id FROM r) OR session_id IN (SELECT id FROM r))
			ORDER BY replaces_session_id = ?1 DESC LIMIT 1`,
		sessionID, wmTime(now.Add(-WatchmanStartInFlight)), except).Scan(&replaced)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("reading the restarts of session %d: %w", sessionID, err)
	}
	return replaced, true, nil
}

// WatchmanRestartOwed reports whether the stall watch still owes session id a
// restart (WatchmanStallRestarting): Watchman has it in its own right.
func (db *DB) WatchmanRestartOwed(ctx context.Context, id int64) (owed bool, err error) {
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM terminal_sessions ts
			WHERE ts.id = ? AND ts.`+NotDeletingSQL+` AND `+watchmanRestartOwedSQL()+`)`, id).Scan(&owed); err != nil {
		return false, fmt.Errorf("reading whether session %d is owed a restart: %w", id, err)
	}
	return owed, nil
}

// WatchmanChainRestartOwedIn reports whether the stall watch owes a restart
// (WatchmanStallRestarting) of another session of sessionID's chain of restarts
// (WatchmanRestartChainIn): it will start one once it can. As the stall watch,
// it counts a session Watchman has in its own right only, and none being deleted.
func WatchmanChainRestartOwedIn(ctx context.Context, q Querier, sessionID int64) (owed bool, err error) {
	if err := q.QueryRowContext(ctx, watchmanChainSQL+` SELECT EXISTS (SELECT 1 FROM terminal_sessions ts
			WHERE ts.id <> ?1 AND ts.`+NotDeletingSQL+` AND ts.id IN (SELECT id FROM r) AND `+watchmanRestartOwedSQL()+`)`, sessionID).Scan(&owed); err != nil {
		return false, fmt.Errorf("reading the owed restarts of session %d: %w", sessionID, err)
	}
	return owed, nil
}

// ClaimWatchmanOwnerRestart claims the owner's restart of session oldID, on
// target, as a start of cause restart: from then on a check-in's or the stall
// watch's claim to restart oldID is WatchmanClaimTaken. No cap and no hold
// refuses the owner. busy, with nothing claimed, while another start of oldID's
// chain of restarts may still get its agent: an unsettled claim within
// WatchmanStartInFlight that names its session already, or whose session
// Watchman acts for. A claim of a session taken back that names none yet does
// not count: the stall watch and a check-in both look at the hand-over once
// their session's row is there, before its agent, and give way. The look and
// the insert are one write transaction: of two claims the first has the restart.
func (db *DB) ClaimWatchmanOwnerRestart(ctx context.Context, oldID, target int64, now time.Time) (id int64, busy bool, err error) {
	fail := func(err error) (int64, bool, error) {
		return 0, false, fmt.Errorf("claiming the owner's restart of session %d: %w", oldID, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, watchmanChainSQL+` SELECT EXISTS (SELECT 1 FROM watchman_starts s
			WHERE s.ok = 0 AND s.failed = 0 AND s.started_at > ?2 AND s.session_id <> ?1
				AND (s.replaces_session_id IN (SELECT id FROM r) OR s.session_id IN (SELECT id FROM r))
				AND (s.session_id <> 0
					OR EXISTS (SELECT 1 FROM (`+armedSessionsFrom()+`) a WHERE a.id = s.replaces_session_id)))`,
		oldID, wmTime(now.Add(-WatchmanStartInFlight))).Scan(&busy); err != nil {
		return fail(err)
	}
	if busy {
		return 0, true, nil
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO watchman_starts (target_id, cause, started_at, replaces_session_id) VALUES (?, ?, ?, ?)`,
		target, WatchmanStartRestart, wmTime(now), oldID)
	if err != nil {
		return fail(err)
	}
	if id, err = res.LastInsertId(); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return id, false, nil
}

// WatchmanReplacementsIn lists the sessions Watchman's restarts put in the
// place of sessionID, and in the place of those: the part of its chain
// (WatchmanRestartChainIn) that came after it.
func WatchmanReplacementsIn(ctx context.Context, q Querier, sessionID int64) ([]int64, error) {
	return restartSessions(ctx, q, `WITH RECURSIVE r(id) AS (
			SELECT session_id FROM watchman_starts WHERE replaces_session_id = ?1 AND session_id <> 0
			UNION SELECT s.session_id FROM watchman_starts s JOIN r ON s.replaces_session_id = r.id WHERE s.session_id <> 0)`, sessionID)
}

// restartSessions lists the sessions but sessionID (?1) of cte, a CTE r(id).
func restartSessions(ctx context.Context, q Querier, cte string, sessionID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, cte+`
		SELECT id FROM terminal_sessions WHERE id IN (SELECT id FROM r) AND id <> ?1 AND `+NotDeletingSQL+` ORDER BY id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading the restarts of session %d: %w", sessionID, err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading the restarts of session %d: %w", sessionID, err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading the restarts of session %d: %w", sessionID, err)
	}
	return out, nil
}

// WatchmanSessionExists reports whether session id still has a row that is
// not being deleted.
func (db *DB) WatchmanSessionExists(id int64) (bool, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, id).Scan(&n); err != nil {
		return false, fmt.Errorf("reading session %d: %w", id, err)
	}
	return n > 0, nil
}

// CompleteWatchmanRestart settles a restart in one transaction: when the
// replacement newID still exists its stall row names oldID (restarted_from);
// when it starts in oldID's own placed worktree (its folder_path is oldID's)
// it takes over that worktree's ownership (worktree_branch and base); and in
// any case oldID's ledger rows of the git work tree the replacement starts in
// — its root found the way the ledger writer finds it (symlinks resolved,
// gitdir.FindWorkTree: the folder can be a subdirectory of it), matched
// exactly, so an enclosing checkout keeps its provenance with oldID — become
// the replacement's, a row the replacement already recorded dropped from
// oldID, so the cleanup of the ended session leaves the worktree in use alone.
// The restart claim replacing oldID is marked made by newID in the same
// transaction, so the replacement is known as a restart for good. oldID is
// finished with summary at `at` (it leaves the armed list, its handovers
// settled — those held for the finish first moved to an existing
// replacement, moveHeldHandoversTx) and its owed-restart marker cleared. A
// replacement the owner deleted meanwhile is not recreated: the old session
// is only ended. The folder is resolved on disk before the transaction and
// re-read inside it; one that changed in between, a claim that cannot be marked, or any failure
// rolls everything back, the marker staying so the next tick retries.
func (db *DB) CompleteWatchmanRestart(oldID, newID int64, summary string, at time.Time) error {
	dir, exists, err := db.watchmanSessionFolder(newID)
	if err != nil {
		return fmt.Errorf("completing the watchman restart of session %d: %w", oldID, err)
	}
	var here worktreeHere
	if exists {
		// A walk that fails is not "outside any work tree": the hand-over
		// would leave the worktree's ledger row behind. Nothing is written;
		// the restart is completed on a later try.
		if here, err = worktreeAt(dir); err != nil {
			return fmt.Errorf("completing the watchman restart of session %d: %w", oldID, err)
		}
	}
	watchmanRestartAfterResolve()
	err = db.WithTx(func(tx *sql.Tx) error {
		var cur string
		err := tx.QueryRow(`SELECT folder_path FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, newID).Scan(&cur)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if exists {
				return fmt.Errorf("session %d went away while its folder was resolved", newID)
			}
		case err != nil:
			return err //nolint:wrapcheck // wrapped below
		case !exists || cur != dir:
			return fmt.Errorf("session %d's folder changed while it was resolved", newID)
		default:
			if err := handOverToReplacementTx(tx, oldID, newID, dir, here, at); err != nil {
				return err
			}
		}
		res, err := tx.Exec(`UPDATE watchman_starts SET ok = 1, session_id = ?
			WHERE id = (SELECT MAX(id) FROM watchman_starts WHERE cause = 'restart' AND replaces_session_id = ?)
			  AND failed = 0 AND session_id IN (0, ?)`, newID, oldID, newID)
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		if n, err := res.RowsAffected(); err != nil {
			return err //nolint:wrapcheck // wrapped below
		} else if n == 0 {
			return fmt.Errorf("no restart claim replacing session %d can be marked made by %d", oldID, newID)
		}
		if _, err := db.finishTerminalSessionTx(tx, oldID, summary, at, 0); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE watchman_stalls SET last_delivery = '' WHERE session_id = ? AND last_delivery = 'restarting'`, oldID)
		return err //nolint:wrapcheck // wrapped below
	})
	if err != nil {
		return fmt.Errorf("completing the watchman restart of session %d: %w", oldID, err)
	}
	return nil
}

// HandOverSessionWorktree gives newID, a session started in oldID's place
// (the chat's restart_session), what oldID owns of the worktree newID
// runs in (handOverWorktreeTx). Nothing is written when newID is gone or
// its folder changed while it was resolved, or the work tree walk failed:
// oldID keeps it, as before the restart. Writers of the same rows: the
// stall restart's CompleteWatchmanRestart (another oldID/newID pair), the
// ledger writer recording newID's own worktrees (its row wins: UPDATE OR
// IGNORE), and the cleanup reading them; one transaction, so a reader sees
// the worktree owned by one of the two, never neither. newID runs already, so
// whose restart it is (linkRestartTx) is written also when the worktree stays.
func (db *DB) HandOverSessionWorktree(oldID, newID int64) error {
	err := db.handOverSession(oldID, newID, func(*sql.Tx) error { return nil })
	if err == nil {
		return nil
	}
	return errors.Join(err, db.WithTx(func(tx *sql.Tx) error { return linkRestartTx(tx, oldID, newID) }))
}

// linkRestartTx notes that newID was started in the place of oldID. What the
// owner wrote in oldID counts for a merge of newID's work (restartChains).
func linkRestartTx(tx *sql.Tx, oldID, newID int64) error {
	if _, err := tx.Exec(`UPDATE terminal_sessions SET restarted_from = ? WHERE id = ?`, oldID, newID); err != nil {
		return fmt.Errorf("linking session %d to its restart %d: %w", oldID, newID, err)
	}
	return nil
}

// handOverSession is HandOverSessionWorktree with also run in its transaction.
func (db *DB) handOverSession(oldID, newID int64, also func(tx *sql.Tx) error) error {
	dir, exists, err := db.watchmanSessionFolder(newID)
	if err != nil || !exists {
		if err == nil {
			err = fmt.Errorf("session %d is gone", newID)
		}
		return fmt.Errorf("handing session %d's worktree to %d: %w", oldID, newID, err)
	}
	here, err := worktreeAt(dir)
	if err != nil {
		return fmt.Errorf("handing session %d's worktree to %d: %w", oldID, newID, err)
	}
	err = db.WithTx(func(tx *sql.Tx) error {
		var cur string
		if err := tx.QueryRow(`SELECT folder_path FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, newID).Scan(&cur); err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		if cur != dir {
			return fmt.Errorf("session %d's folder changed while it was resolved", newID)
		}
		if err := handOverWorktreeTx(tx, oldID, newID, dir, here); err != nil {
			return err
		}
		return also(tx)
	})
	if err != nil {
		return fmt.Errorf("handing session %d's worktree to %d: %w", oldID, newID, err)
	}
	return nil
}

// ErrWatchmanTakenBack is HandOverCheckinRestart's answer for a session
// Watchman no longer acts for.
var ErrWatchmanTakenBack = errors.New("the session is no longer handed to Watchman")

// HandOverCheckinRestart is HandOverSessionWorktree for a restart Watchman
// made. A take-back committed before it wins: Watchman no longer acts for
// oldID, so nothing is written (ErrWatchmanTakenBack) and its asks stay where
// the owner took them back; a later one is of newID. The answer is the same
// when Watchman would not act for newID (its target left the armed one that
// covered oldID). In the same transaction newID also gets what a hand-over is made of:
//   - oldID's held handovers, as at a stall restart (moveHeldHandoversTx);
//   - oldID's own arming, as it was made, when it is handed over by itself and
//     not by a target. An arming newID has already is kept;
//   - oldID's own instruction, when Watchman acts for newID and newID has none.
//
// The restart the stall watch still owed oldID ends with it: newID is that
// restart, also when oldID keeps its arming.
//
// The twin acts on an item only under the arming of the item's own session
// (watchmanItemArmed), and an approved round's merge names the round's
// session. So while oldID has an open item or a handover start still owed, or
// a live sub-session is covered through it, or an approved branch waits under
// its name, its arming stays with it as well (kept), and that work goes on.
// The copy names newID, so one Take back of newID releases both
// (ReleaseReplacedSessionsTx).
//
// A session covered only through its parent is not restarted, so it reads as
// taken back here.
func (db *DB) HandOverCheckinRestart(oldID, newID int64) (kept bool, err error) {
	err = db.handOverSession(oldID, newID, func(tx *sql.Tx) error {
		armed, err := watchmanSessionOwnArmed(context.Background(), tx, oldID)
		if err != nil {
			return err
		}
		if !armed {
			return ErrWatchmanTakenBack
		}
		if err := moveHeldHandoversTx(tx, oldID, newID); err != nil {
			return err
		}
		kept, err = moveSessionArmingTx(tx, oldID, newID)
		if err != nil {
			return err
		}
		covered, err := WatchmanItemArmedTx(tx, newID, 0)
		if err != nil {
			return err
		}
		if !covered {
			return ErrWatchmanTakenBack
		}
		if _, err := tx.Exec(`UPDATE watchman_stalls SET last_delivery = '' WHERE session_id = ? AND last_delivery = ?`,
			oldID, WatchmanStallRestarting); err != nil {
			return fmt.Errorf("ending the owed restart of session %d: %w", oldID, err)
		}
		return copySessionInstructionTx(tx, oldID, newID)
	})
	return kept && err == nil, err
}

// moveSessionArmingTx gives newID oldID's own arming; kept is true when oldID
// keeps it too, for its open work, for a sub-session it covers that is live or
// has work left (coversWorkSQL), or for a branch whose mark names it
// (heldThroughMarkSQL), as the prune does: without the row the next pass would
// read a deleted parent as a Take back. The sessions oldID had replaced point
// to newID from here on, also when oldID has no row of its own. No row is
// nothing to move.
func moveSessionArmingTx(tx *sql.Tx, oldID, newID int64) (kept bool, err error) {
	// Read before the row goes: it is what covers the sub-session.
	var covers bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM (`+coversWorkSQL()+` AND covered.via = ? AND covered.id <> ?)) OR `+heldThroughMarkSQL(helperMergeNotedSQL, "?"),
		oldID, newID, oldID).Scan(&covers); err != nil {
		return false, fmt.Errorf("reading the sub-sessions of session %d: %w", oldID, err)
	}
	if err := linkReplacedSessionsTx(tx, oldID, newID); err != nil {
		return false, err
	}
	a, err := DeleteWatchmanArmingTx(tx, "session", oldID)
	if err != nil || a == nil {
		return false, err
	}
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_items
		WHERE watchman_items.session_id = ?1 AND ((`+watchmanItemOpenSQL+`) OR (`+watchmanStartOwedSQL+`)))`,
		oldID, WatchmanStartPending, WatchmanStartClaimed).Scan(&kept); err != nil {
		return false, fmt.Errorf("reading the open work of session %d: %w", oldID, err)
	}
	kept = kept || covers
	if kept {
		a.ReplacedBy = newID
		if _, err := armWatchman(tx, *a); err != nil {
			return false, err
		}
	}
	a.RefID, a.ReplacedBy = newID, 0
	_, err = armWatchman(tx, *a)
	return kept, err
}

// copySessionInstructionTx gives newID oldID's own instruction when Watchman
// acts for newID; a text newID has already wins. oldID keeps its copy, as a
// finished session does: its open work is decided under it.
func copySessionInstructionTx(tx *sql.Tx, oldID, newID int64) error {
	armed, err := WatchmanItemArmedTx(tx, newID, 0)
	if err != nil || !armed {
		return err
	}
	text, err := WatchmanInstructionText(tx, "session", oldID)
	if err != nil || text == "" {
		return err
	}
	have, err := WatchmanInstructionText(tx, "session", newID)
	if err != nil {
		return err
	}
	if have != "" {
		return nil
	}
	return SetWatchmanInstructionTx(tx, "session", newID, text)
}

// watchmanRestartAfterResolve runs between CompleteWatchmanRestart's
// resolution of the folder and its transaction; tests change the world there.
var watchmanRestartAfterResolve = func() {}

// watchmanSessionFolder is session id's folder_path; exists is false for a
// session gone or being deleted.
func (db *DB) watchmanSessionFolder(id int64) (dir string, exists bool, err error) {
	err = db.QueryRow(`SELECT folder_path FROM terminal_sessions WHERE id = ? AND `+NotDeletingSQL, id).Scan(&dir)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading session %d's folder: %w", id, err)
	}
	return dir, true, nil
}

// worktreeHere is the git work tree holding a folder, read on disk before
// a hand-over's transaction.
type worktreeHere struct {
	root   string // the work tree root; "" = outside any work tree
	branch string // the branch checked out there now; "" = detached or unknown
}

// worktreeAt reads the work tree holding dir, found as the ledger writer
// finds it (symlinks resolved, then gitdir.FindWorkTree). A walk that fails
// is an error, never "outside".
func worktreeAt(dir string) (worktreeHere, error) {
	resolved := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		resolved = r
	}
	root, gitDir, found, err := gitdir.FindWorkTree(resolved)
	if err != nil {
		return worktreeHere{}, fmt.Errorf("finding the work tree of %s: %w", dir, err)
	}
	if !found {
		return worktreeHere{}, nil
	}
	return worktreeHere{root: root, branch: gitdir.HeadBranch(gitDir)}, nil
}

// handOverToReplacementTx is CompleteWatchmanRestart's part for a replacement
// that exists, in its folder dir inside the work tree root ("" = none). It
// runs before oldID's finish settles its handovers.
func handOverToReplacementTx(tx *sql.Tx, oldID, newID int64, dir string, here worktreeHere, at time.Time) error {
	if err := moveHeldHandoversTx(tx, oldID, newID); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO watchman_stalls (session_id, stopped_at, pings, head, asks_seen, last_delivery, restarted_from)
		VALUES (?, ?, 0, '', 0, '', ?)
		ON CONFLICT(session_id) DO UPDATE SET restarted_from = excluded.restarted_from`,
		newID, wmStallTime(at), oldID); err != nil {
		return err //nolint:wrapcheck // wrapped by the caller
	}
	return handOverWorktreeTx(tx, oldID, newID, dir, here)
}

// handOverWorktreeTx gives newID, in its folder dir inside the work tree
// here, what oldID owns there, so the cleanup follows newID, not the stopped
// oldID:
//   - oldID's placement (worktree_branch/base: Watchtower created the
//     worktree for it) when dir is still that worktree — oldID's folder and
//     the branch checked out there now is the one it placed. A checkout
//     recreated at the same path on another branch is not oldID's, so it is
//     handed to no one;
//   - oldID's ledger rows for the root (the ones newID recorded itself win).
//     They stay ledger-only: a placement is never made from a ledger row or
//     the worktree's age, neither of which proves the branch Watchtower's, so
//     the cleanup refuses that worktree for newID (born before newID) and,
//     with the row gone, for oldID too.
//
// Every restart comes through here, so it also links the two (linkRestartTx).
func handOverWorktreeTx(tx *sql.Tx, oldID, newID int64, dir string, here worktreeHere) error {
	if err := linkRestartTx(tx, oldID, newID); err != nil {
		return err
	}
	var oldBranch, oldFolder sql.NullString
	if err := tx.QueryRow(`SELECT worktree_branch, folder_path FROM terminal_sessions WHERE id = ?`, oldID).
		Scan(&oldBranch, &oldFolder); err != nil {
		return err //nolint:wrapcheck // wrapped by the caller
	}
	if oldBranch.Valid && oldFolder.String == dir && here.root != "" && here.branch == oldBranch.String {
		res, err := tx.Exec(`UPDATE terminal_sessions SET
				worktree_branch = (SELECT worktree_branch FROM terminal_sessions WHERE id = ?),
				worktree_base = (SELECT worktree_base FROM terminal_sessions WHERE id = ?)
			WHERE id = ? AND worktree_branch IS NULL`, oldID, oldID, newID)
		if err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}
		if n, err := res.RowsAffected(); err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		} else if n > 0 {
			if _, err := tx.Exec(`UPDATE terminal_sessions SET worktree_branch = NULL, worktree_base = NULL WHERE id = ?`, oldID); err != nil {
				return err //nolint:wrapcheck // wrapped by the caller
			}
		}
	}
	if here.root == "" {
		return nil
	}
	if _, err := tx.Exec(`UPDATE OR IGNORE terminal_session_worktrees SET session_id = ? WHERE session_id = ? AND root = ?`,
		newID, oldID, here.root); err != nil {
		return err //nolint:wrapcheck // wrapped by the caller
	}
	// What is left of oldID under that root the replacement already recorded.
	_, err := tx.Exec(`DELETE FROM terminal_session_worktrees WHERE session_id = ? AND root = ?`, oldID, here.root)
	return err //nolint:wrapcheck // wrapped by the caller
}

// watchmanCarriedAsksSQL selects the ids of session ?'s asks that wait, held,
// for its finish: a handover item queued with WatchmanHandoverHeld, its ask
// the session's own and still waiting (watchmanAskWaitsSQL). They are what a
// stall restart carries to the replacement (moveHeldHandoversTx).
var watchmanCarriedAsksSQL = `SELECT DISTINCT i.ref_id FROM watchman_items i JOIN owner_asks a ON a.id = i.ref_id
	WHERE i.session_id = ? AND i.ref_kind = 'ask' AND i.kind = 'handover' AND i.state = 'queued'
	  AND i.error = ` + watchmanHeldSQL + ` AND a.session_id = i.session_id AND ` + watchmanAskWaitsSQL + `
	ORDER BY i.ref_id`

// askIDsQuerier is the handle or a transaction.
type askIDsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// watchmanCarriedAsks runs watchmanCarriedAsksSQL for sessionID on q.
func watchmanCarriedAsks(ctx context.Context, q askIDsQuerier, sessionID int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, watchmanCarriedAsksSQL, sessionID)
	if err != nil {
		return nil, err //nolint:wrapcheck // wrapped by the caller
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err //nolint:wrapcheck // wrapped by the caller
		}
		ids = append(ids, id)
	}
	return ids, rows.Err() //nolint:wrapcheck // wrapped by the caller
}

// WatchmanCarriedHandoverAsks is the ids of sessionID's asks a stall restart
// would carry to its replacement (watchmanCarriedAsksSQL), lowest first: the
// restart brief names them, so the replacement's finish_session can pass one
// as handover_ask_id (spec 2026-12-08-watchman-held-handover §1).
func (db *DB) WatchmanCarriedHandoverAsks(ctx context.Context, sessionID int64) ([]int64, error) {
	ids, err := watchmanCarriedAsks(ctx, db, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading the held handover asks of session %d: %w", sessionID, err)
	}
	return ids, nil
}

// moveHeldHandoversTx gives newID oldID's asks that wait, held, for the
// finish (watchmanCarriedAsksSQL): the ask and its item change session, the
// item stays held, so the replacement's finish_session can name the ask and
// the twin decides it as before, instead of the old session's finish closing
// it superseded and leaving the ask on a finished session (spec
// 2026-12-08-watchman-held-handover §1). The asks are selected first and each
// moved by its id with one literal statement (review-rules §8: a write to
// owner_asks is never assembled). A replacement already finished (a restart
// settled after its finish), or being deleted, takes nothing: the old finish
// supersedes the item as before. The caller has already read the replacement
// as not deleting in this transaction; the check here is kept for a direct
// caller. A held item being decided is left to its worker.
func moveHeldHandoversTx(tx *sql.Tx, oldID, newID int64) error {
	var open bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM terminal_sessions WHERE id = ? AND finished_at IS NULL AND `+NotDeletingSQL+`)`,
		newID).Scan(&open); err != nil {
		return err //nolint:wrapcheck // wrapped by the caller
	}
	if !open {
		return nil
	}
	ids, err := watchmanCarriedAsks(context.Background(), tx, oldID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.Exec(`UPDATE owner_asks SET session_id = ? WHERE id = ? AND session_id = ?`, newID, id, oldID); err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}
		// The ask just moved: its held item follows it.
		if _, err := tx.Exec(`UPDATE watchman_items SET session_id = ?
			WHERE session_id = ? AND ref_kind = 'ask' AND ref_id = ? AND kind = 'handover' AND state = 'queued' AND error = ?`,
			newID, oldID, id, WatchmanHandoverHeld); err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}
	}
	return nil
}

// DeleteWatchmanStall removes sessionID's stall row (none is fine).
func (db *DB) DeleteWatchmanStall(sessionID int64) error {
	if _, err := db.Exec(`DELETE FROM watchman_stalls WHERE session_id = ?`, sessionID); err != nil {
		return fmt.Errorf("deleting the watchman stall of session %d: %w", sessionID, err)
	}
	return nil
}

// PruneWatchmanStalls removes the stall rows of sessions the twin no longer
// acts for: taken back, finished, ended or being deleted (the arming rule of
// armedSessionsFrom). n is how many went.
func (db *DB) PruneWatchmanStalls() (n int64, err error) {
	res, err := db.Exec(`DELETE FROM watchman_stalls WHERE session_id NOT IN (SELECT id FROM (` + armedSessionsFrom() + `))`)
	if err != nil {
		return 0, fmt.Errorf("pruning watchman stalls: %w", err)
	}
	return res.RowsAffected()
}

// WatchmanSessionAskCount is how many asks sessionID ever filed, whatever
// became of them: a new ask raises it (the stall watch's progress).
func (db *DB) WatchmanSessionAskCount(sessionID int64) (int, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM owner_asks WHERE session_id = ?`, sessionID).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting the asks of session %d: %w", sessionID, err)
	}
	return n, nil
}

// mergeCheckHolds is how long the check of a merge that waits for CI keeps its
// session off the stall watch.
const mergeCheckHolds = time.Hour

// WatchmanSessionItemsPending reports whether sessionID has a Watchman item
// still queued or being decided that it waits on: its code review (or any
// item not bound to an ask) always; an ask-bound one (a question, a check,
// a review, a released handover) only while its ask is open — a released
// handover also while its ask was answered by the twin as a question. A
// handover held for the finish never counts, whatever its ask's state: the
// finish review it waits for counts by itself while queued or deciding, and
// once that review is done the session is as stopped as it looks (spec
// 2026-12-08 §3, the deadlock of session 374). A stale item whose ask the
// owner answered or withdrew does not keep the session off the stall watch,
// and neither does a check of a merge older than mergeCheckHolds: it may wait
// a day for CI.
func (db *DB) WatchmanSessionItemsPending(sessionID int64, now time.Time) (bool, error) {
	var yes bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_items i
		WHERE i.session_id = ? AND i.state IN ('queued','deciding')
		  AND NOT (i.kind = 'handover' AND i.error = `+watchmanHeldSQL+`)
		  AND NOT (i.kind = 'guard' AND i.merge_pr != '' AND i.created_at <= ?)
		  AND (i.ref_kind != 'ask'
		       OR EXISTS (SELECT 1 FROM owner_asks a WHERE a.id = i.ref_id
		           AND (a.status = 'open' OR (i.kind = 'handover' AND `+watchmanAskWaitsSQL+`)))))`,
		sessionID, wmTime(now.Add(-mergeCheckHolds))).Scan(&yes); err != nil {
		return false, fmt.Errorf("reading the pending watchman items of session %d: %w", sessionID, err)
	}
	return yes, nil
}

// WatchmanHeldAsks is one read of a session's open asks (the ones
// sessionstate.Load counts: its own, open, outside the spec review's author
// loop) and, among them, those that are the asks of its handover items held
// for the finish (queued or deciding, error WatchmanHandoverHeld).
type WatchmanHeldAsks struct {
	Open, OpenQuestions int
	Held, HeldQuestions int
}

// watchmanAskHeldSQL is true for owner_asks row "a" that is the ask of a
// handover item of its session held for the finish.
var watchmanAskHeldSQL = `EXISTS (SELECT 1 FROM watchman_items i WHERE i.ref_kind = 'ask' AND i.ref_id = a.id
	AND i.session_id = a.session_id AND i.kind = 'handover' AND i.state IN ('queued','deciding')
	AND i.error = ` + watchmanHeldSQL + `)`

// WatchmanHeldHandoverOpenAsks reads sessionID's WatchmanHeldAsks in one
// statement, so the held counts always belong to the open counts beside
// them: the stall watch subtracts them before Resolve only from a row whose
// own counts match (spec 2026-12-08-watchman-held-handover §1).
func (db *DB) WatchmanHeldHandoverOpenAsks(ctx context.Context, sessionID int64) (WatchmanHeldAsks, error) {
	var h WatchmanHeldAsks
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(a.kind = 'question'), 0),
		COALESCE(SUM(`+watchmanAskHeldSQL+`), 0), COALESCE(SUM(a.kind = 'question' AND `+watchmanAskHeldSQL+`), 0)
		FROM owner_asks a WHERE a.session_id = ? AND a.status = 'open' AND NOT `+AskInSpecLoopSQL("a"),
		sessionID).Scan(&h.Open, &h.OpenQuestions, &h.Held, &h.HeldQuestions); err != nil {
		return WatchmanHeldAsks{}, fmt.Errorf("reading the held handover asks of session %d: %w", sessionID, err)
	}
	return h, nil
}

// WatchmanStallItemDone reports whether sessionID's stall item exists and
// the owner marked it done (owner_done_at, the Desktop's Mark done): the
// stall watch then counts its pings again.
func (db *DB) WatchmanStallItemDone(sessionID int64) (bool, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM watchman_items
		WHERE ref_kind = 'session' AND ref_id = ? AND kind = 'stall' AND owner_done_at IS NOT NULL`, sessionID).Scan(&n); err != nil {
		return false, fmt.Errorf("reading the watchman stall item of session %d: %w", sessionID, err)
	}
	return n > 0, nil
}

// InsertWatchmanStallItem journals a stalled session for the owner: kind
// 'stall', ref ('session', sessionID), finished parked with reason (created_at
// = decided_at = at, unsure 1), so it waits under Waiting for you until Mark
// done. One open stall item per session: while one waits it keeps its id and
// created_at and takes the new reason (a re-park says why this time); one
// the owner marked done (shown nowhere since) gives way to the new one in the
// same transaction (the item is UNIQUE by ref and kind).
func (db *DB) InsertWatchmanStallItem(sessionID, targetID, workbenchID int64, reason string, at time.Time) error {
	if err := db.WithTx(func(tx *sql.Tx) error {
		return insertWatchmanStallItem(tx, sessionID, targetID, workbenchID, reason, at)
	}); err != nil {
		return fmt.Errorf("journalling the watchman stall of session %d: %w", sessionID, err)
	}
	return nil
}

func insertWatchmanStallItem(tx *sql.Tx, sessionID, targetID, workbenchID int64, reason string, at time.Time) error {
	if _, err := tx.Exec(`DELETE FROM watchman_items
		WHERE ref_kind = 'session' AND ref_id = ? AND kind = 'stall' AND owner_done_at IS NOT NULL`, sessionID); err != nil {
		return err //nolint:wrapcheck // the callers name the session
	}
	_, err := tx.Exec(`INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state, outcome,
			unsure, park_reason, created_at, decided_at)
		VALUES (?, ?, ?, 'stall', 'session', ?, 'done', 'parked', 1, ?, ?, ?)
		ON CONFLICT(ref_kind, ref_id, kind) DO UPDATE SET park_reason = excluded.park_reason`,
		workbenchID, sessionID, wmNullID(targetID), sessionID, reason, wmTime(at), wmTime(at))
	return err //nolint:wrapcheck // the callers name the session
}

// ParkWatchmanStall parks row's session for the owner in one transaction
// that first re-checks the arming (WATCHMAN-04): still armed → the stall
// item (InsertWatchmanStallItem's rule) and the row with parked_at = at;
// taken back meanwhile → nothing is written and parked is false.
func (db *DB) ParkWatchmanStall(row WatchmanStallRow, targetID, workbenchID int64, reason string, at time.Time) (parked bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM (`+armedSessionsFrom()+` AND ts.id = ?)`, row.SessionID).Scan(&n); err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		if n == 0 {
			return nil
		}
		if err := insertWatchmanStallItem(tx, row.SessionID, targetID, workbenchID, reason, at); err != nil {
			return err
		}
		row.ParkedAt = &at
		if err := upsertWatchmanStall(tx, row); err != nil {
			return err
		}
		parked = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("parking the watchman stall of session %d: %w", row.SessionID, err)
	}
	return parked, nil
}
