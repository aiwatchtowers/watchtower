package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"watchtower/internal/agentkind"
)

// The owner's buttons on a blocked task (spec
// 2026-12-25-watchman-fewer-handoffs part 3): a press ends the block and
// leaves one line for the agent, in one transaction. The daemon types the line
// (watchmanact.Twin.DeliverLines), or the task's next session opens with it.

// WatchmanAllowedLine opens the line about a pass. It means something only to
// the session that has the pass, and only while the pass runs.
const WatchmanAllowedLine = "The owner allowed it: "

// WatchmanLine is one line that waits for its agent; SessionID 0 = no session
// was left to take it.
type WatchmanLine struct {
	ID, SessionID, TargetID int64
	Line                    string
	CreatedAt               time.Time
	// MarkedAt is set for a line marked as sending or opening whose end was
	// never stored: it may have been read, and is said once more, after
	// WatchmanLineIfUnseen.
	MarkedAt *time.Time
	mark     string // the delivery it was read with
	taken    string // the time of the mark TakeTargetLines gave it
	// Over: it says nothing any more. Its target was closed after it was
	// stored, or it asks what holds a target that nothing holds now, or it only
	// says to go on (goOnLines) with a target that is held again since.
	Over bool
	// ItemID is set for a line of Watchman's own, about that item: only its
	// session gets it, and only while it is handed over (WATCHMAN-04).
	ItemID int64
}

// WatchmanAskLine opens the question to an agent what holds its task.
const WatchmanAskLine = "What must be done to unblock #"

// ofPass reports a line about a pass, which only the stopped session has.
func (l WatchmanLine) ofPass() bool {
	return l.ItemID == 0 && strings.HasPrefix(l.Line, WatchmanAllowedLine)
}

// PassOver reports a line about a pass that has run out since.
func (l WatchmanLine) PassOver(now time.Time) bool {
	return l.ofPass() && now.After(l.CreatedAt.Add(GuardPassFor))
}

// How a line ended, beside askanswer's deliveries.
const (
	// WatchmanLineSending is a line about to be typed. One whose end is not
	// stored (the process died, a write failed) is typed once more as
	// WatchmanLineAgain, and one that stays so never again.
	WatchmanLineSending = "sending"
	WatchmanLineAgain   = "sending_again"
	WatchmanLineUnsure  = "unsure" // the host failed after the line was sent
	// WatchmanLineOpening is a line taken for the first message of the task's
	// new session. One that stays so for WatchmanOpeningLostAfter lost its
	// start, and is offered again; else it ends as WatchmanLineOpened.
	WatchmanLineOpening = "opening"
	WatchmanLineOpened  = "opened"
	WatchmanLineTooLate = "too_late" // its pass had run out
	WatchmanLineOver    = "over"     // WatchmanLine.Over
)

const (
	// WatchmanOpeningLostAfter is longer than a start needs from its mark to the
	// agent's launch. The start may be any process's, so the daemon's own
	// restart says nothing about it.
	WatchmanOpeningLostAfter = 2 * time.Minute
	// WatchmanLineIfUnseen opens a line that may have been read before.
	WatchmanLineIfUnseen = "If you have not seen this yet: "
)

// Text is the line as its agent reads it.
func (l WatchmanLine) Text() string {
	if l.MarkedAt != nil {
		return WatchmanLineIfUnseen + l.Line
	}
	return l.Line
}

// SettleBlockTx ends what holds targetID, as actor's write, and leaves line
// for session while it is not finished, else for the one that works on the
// target (AddWatchmanLineTx); "" leaves none. A line is typed whether its
// session is handed to Watchman or not, so only the owner's press may leave
// one (WATCHMAN-04). A blocked task goes back to the status it was blocked in:
// in_progress when none is known or the task was closed then. Any other status
// stays, and the step that held it goes. The owner's word stands, whoever held
// the task: the line its plan has for it holds it no more (PlanReleased).
// settled: nothing holds the task any more, or its sub-targets do, and nothing
// is written.
func (db *DB) SettleBlockTx(tx *sql.Tx, targetID int64, actor string, session int64, line string, now time.Time) (settled bool, err error) {
	var status, from string
	var held bool
	err = tx.QueryRow(`SELECT t.status, `+TargetHeldSQL("t")+` AND NOT EXISTS (SELECT 1 FROM targets c WHERE c.parent_id = t.id AND c.status != 'dismissed'),
			COALESCE((SELECT h.from_status FROM target_status_history h WHERE h.target_id = t.id AND h.to_status = 'blocked' ORDER BY h.id DESC LIMIT 1), '')
		FROM targets t WHERE t.id = ?`, targetID).Scan(&status, &held, &from)
	if err != nil {
		return false, fmt.Errorf("reading what holds target %d: %w", targetID, err)
	}
	if !held {
		return true, nil
	}
	if status != "blocked" && actor == ActorOwner {
		if err := releasePlanHoldTx(tx, targetID); err != nil {
			return false, err
		}
	}
	if status == "blocked" {
		if from == "" || from == "done" || from == "dismissed" {
			from = "in_progress"
		}
		if err := db.UpdateTargetStatusAsTx(tx, int(targetID), from, actor); err != nil {
			return false, err
		}
	}
	if err := db.SetTargetBlockTx(tx, targetID, nil); err != nil {
		return false, err
	}
	if line == "" {
		return false, nil
	}
	return false, db.AddWatchmanLineTx(tx, session, targetID, line, now)
}

// AskTargetBlockTx notes that the agent of targetID is asked at now what holds
// it; false when it was asked less than wait ago.
func (db *DB) AskTargetBlockTx(tx *sql.Tx, targetID int64, wait time.Duration, now time.Time) (bool, error) {
	res, err := tx.Exec(`UPDATE targets SET blocked_asked_at = ? WHERE id = ? AND (blocked_asked_at IS NULL OR datetime(blocked_asked_at) <= datetime(?))`,
		wmTime(now), targetID, wmTime(now.Add(-wait)))
	if err != nil {
		return false, fmt.Errorf("noting the question about target %d: %w", targetID, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// GuardStopOvertakenTx reports that the task stop itemID was made on was
// blocked by its agent when the stop was made or within the hour after it, and
// that the agent, or Watchman, has ended that block since: it went on another
// way. A move the owner made says nothing about the stop, nor does the status
// a target above got from it in the same second. Where blocked is turned off
// NoteStepGoneTx left the task on the stop.
func (db *DB) GuardStopOvertakenTx(tx *sql.Tx, itemID int64) (bool, error) {
	var gone bool
	err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_items WHERE id = ?1 AND pass_by = '' AND guard_task IS NOT NULL)
		OR EXISTS (SELECT 1 FROM watchman_items i
		JOIN target_status_history h ON h.target_id = COALESCE(i.guard_task, i.target_id) AND h.from_status = 'blocked' AND h.actor != 'owner'
			AND datetime(h.changed_at) >= datetime(COALESCE(i.pass_until, i.created_at))
		JOIN target_status_history b ON b.id = (SELECT MAX(id) FROM target_status_history
			WHERE target_id = h.target_id AND to_status = 'blocked' AND id < h.id) AND b.actor != 'owner'
			AND datetime(b.changed_at) <= datetime(COALESCE(i.pass_until, i.created_at), '+1 hour')
		WHERE i.id = ?1 AND NOT (h.actor = 'system' AND EXISTS (SELECT 1 FROM target_status_history o JOIN targets t ON t.id = o.target_id
			WHERE o.from_status = 'blocked' AND o.actor = 'owner' AND o.changed_at = h.changed_at AND t.project_id = i.workbench_id)))`, itemID).Scan(&gone)
	if err != nil {
		return false, fmt.Errorf("reading the task of stop %d: %w", itemID, err)
	}
	return gone, nil
}

// NoteStepGoneTx notes, before the agent of targetID ends its step, that the
// open stops made on the target since then lost the task they held
// (GuardStopOvertakenTx). A blocked target needs no note: its history tells.
func (db *DB) NoteStepGoneTx(tx *sql.Tx, targetID int64, now time.Time) error {
	//nolint:gosec // only constants are joined in; every value is bound
	_, err := tx.Exec(`UPDATE watchman_items SET guard_task = ?1 WHERE target_id = ?1 AND guard_task IS NULL AND pass_by = '' AND `+GuardStopOpenSQL("?2")+`
		AND datetime(created_at) >= (SELECT datetime(blocked_at, '-1 hour') FROM targets WHERE id = ?1 AND blocked_who != '' AND status != 'blocked')`,
		targetID, wmTime(now))
	if err != nil {
		return fmt.Errorf("noting the stops of target %d: %w", targetID, err)
	}
	return nil
}

// SetGuardTaskTx stores the task the owner's yes to stop itemID set free, or
// would have but for another open stop; 0 = none.
func (db *DB) SetGuardTaskTx(tx *sql.Tx, itemID, targetID int64) error {
	if _, err := tx.Exec(`UPDATE watchman_items SET guard_task = NULLIF(?, 0) WHERE id = ?`, targetID, itemID); err != nil {
		return fmt.Errorf("storing the task of stop %d: %w", itemID, err)
	}
	return nil
}

// AddWatchmanLineTx leaves line for session while it is not finished, else for
// the session that works on target. A target or session that is gone counts as
// none; the line of a target waits for its next session then.
func (db *DB) AddWatchmanLineTx(tx *sql.Tx, session, target int64, line string, now time.Time) error {
	if live, err := unfinishedSession(tx, session); err != nil {
		return err
	} else if !live {
		other, err := db.targetReaderTx(tx, target)
		if err != nil {
			return err
		}
		if other != 0 {
			session = other
		}
	}
	if _, err := tx.Exec(`INSERT INTO watchman_lines (session_id, target_id, line, created_at)
		VALUES ((SELECT id FROM terminal_sessions WHERE id = ?), (SELECT id FROM targets WHERE id = ?), ?, ?)`, session, target, line, wmTime(now)); err != nil {
		return fmt.Errorf("storing the line for the agent: %w", err)
	}
	return nil
}

// AddWatchmanOwnLineTx leaves Watchman's own line about item for session, and
// returns its id.
func (db *DB) AddWatchmanOwnLineTx(tx *sql.Tx, session, item int64, line string, now time.Time) (int64, error) {
	res, err := tx.Exec(`INSERT INTO watchman_lines (session_id, line, created_at, item_id) VALUES (?, ?, ?, ?)`, session, line, wmTime(now), item)
	if err != nil {
		return 0, fmt.Errorf("storing the line about item %d: %w", item, err)
	}
	return res.LastInsertId()
}

// NoteWatchmanDenialDelivery notes on the permission item how the line about it
// went; another item, or 0, stays as it is.
func (db *DB) NoteWatchmanDenialDelivery(item int64, delivery string) error {
	if item == 0 {
		return nil
	}
	if _, err := db.Exec(`UPDATE watchman_items SET delivery = ? WHERE id = ? AND kind = 'permission'`, delivery, item); err != nil {
		return fmt.Errorf("noting the delivery of item %d: %w", item, err)
	}
	return nil
}

func unfinishedSession(tx *sql.Tx, session int64) (live bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM terminal_sessions WHERE id = ? AND finished_at IS NULL AND `+NotDeletingSQL+`)`, session).Scan(&live)
	if err != nil {
		return false, fmt.Errorf("reading session %d: %w", session, err)
	}
	return live, nil
}

// targetReaderTx is the session that reads a line about targetID: of those not
// finished the nearest one, as watchmanblock judges it (on the task, else one
// that set its status, else on the targets above), of several there one handed
// to Watchman, then the newest. With none, the task's newest finished one,
// which Work on It opens again; 0 = none at all.
func (db *DB) targetReaderTx(tx *sql.Tx, targetID int64) (session int64, err error) {
	armed, err := armedSessionIDs(tx)
	if err != nil {
		return 0, err
	}
	//nolint:gosec // only constants are joined in; the target is bound
	rows, err := tx.Query(`WITH RECURSIVE up(id, depth) AS (
			SELECT ?1, 0
			UNION ALL
			SELECT t.parent_id, up.depth + 1 FROM up JOIN targets t ON t.id = up.id WHERE t.parent_id IS NOT NULL AND up.depth < 32
		), near(id, tier) AS (
			SELECT s.id, up.depth * 2 FROM up JOIN terminal_sessions s ON s.target_id = up.id
			UNION ALL
			SELECT session_id, 1 FROM terminal_session_targets WHERE target_id = ?1 AND status_at IS NOT NULL
		)
		SELECT s.id, near.tier FROM near JOIN terminal_sessions s ON s.id = near.id
		WHERE s.`+NotDeletingSQL+` AND s.kind IN `+agentkind.SQLKinds()+` AND s.project_id = (SELECT project_id FROM targets WHERE id = ?1)
		  AND (s.finished_at IS NULL OR near.tier = 0)
		ORDER BY s.finished_at IS NOT NULL, near.tier, s.id DESC`, targetID)
	if err != nil {
		return 0, fmt.Errorf("reading the sessions of target %d: %w", targetID, err)
	}
	defer rows.Close()
	first := -1
	for rows.Next() {
		var id int64
		var tier int
		if err := rows.Scan(&id, &tier); err != nil {
			return 0, fmt.Errorf("reading the sessions of target %d: %w", targetID, err)
		}
		if first < 0 {
			first, session = tier, id
		}
		if tier != first {
			break
		}
		if armed[id] { // only an unfinished one is
			return id, nil
		}
	}
	return session, rows.Err()
}

// The lines of a press that frees a task and says nothing more than to go on.
const (
	WatchmanUnblockedLine = "The owner unblocked #%d."
	WatchmanGoOnLine      = "The owner says: go on with #%d."
	WatchmanUnblockedEnd  = "Go on with it."
)

// goOnLines are those two in SQL, for the target t, with no note of the owner.
var goOnLines = `(` + goOnSQL(WatchmanUnblockedLine+" "+WatchmanUnblockedEnd) + `, ` + goOnSQL(WatchmanGoOnLine) + `)`

func goOnSQL(line string) string { return `'` + strings.Replace(line, "%d", `' || t.id || '`, 1) + `'` }

// watchmanLineCols are a line's columns; Over reads its target.
var watchmanLineCols = `id, COALESCE(session_id, 0), COALESCE(target_id, 0), line, created_at, delivered_at, delivery,
	EXISTS (SELECT 1 FROM targets t WHERE t.id = target_id AND (
		t.status IN ('done', 'dismissed') AND EXISTS (SELECT 1 FROM target_status_history h
			WHERE h.target_id = t.id AND h.to_status = t.status AND datetime(h.changed_at) >= datetime(watchman_lines.created_at))
		OR line LIKE '` + WatchmanAskLine + `%' AND NOT ` + TargetHeldSQL("t") + `
		OR line IN ` + goOnLines + ` AND ` + TargetHeldSQL("t") + ` AND datetime(watchman_lines.created_at) < datetime(COALESCE(t.blocked_at,
			(SELECT MAX(h.changed_at) FROM target_status_history h WHERE h.target_id = t.id AND h.to_status = t.status))))), COALESCE(item_id, 0)`

func scanWatchmanLines(rows *sql.Rows) (lines []WatchmanLine, err error) {
	defer rows.Close()
	fail := func(err error) error { return fmt.Errorf("reading the lines for the agents: %w", err) }
	for rows.Next() {
		var l WatchmanLine
		var created string
		var marked sql.NullString
		if err := rows.Scan(&l.ID, &l.SessionID, &l.TargetID, &l.Line, &created, &marked, &l.mark, &l.Over, &l.ItemID); err != nil {
			return nil, fail(err)
		}
		if l.CreatedAt, err = time.Parse(time.RFC3339, created); err != nil {
			return nil, fail(err)
		}
		if marked.Valid {
			at, err := time.Parse(time.RFC3339, marked.String)
			if err != nil {
				return nil, fail(err)
			}
			l.MarkedAt = &at
		}
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fail(err)
	}
	return lines, nil
}

// lostOpening picks the lines whose start died; its value is the newest mark
// that counts as lost.
const lostOpening = `(delivery = '` + WatchmanLineOpening + `' AND datetime(delivered_at) <= datetime(?))`

// WaitingWatchmanLines are the lines to type, oldest first: those that wait,
// those marked as sending no later than lost, whose typing nobody will report
// any more, and those of a start that died by now.
func (db *DB) WaitingWatchmanLines(ctx context.Context, lost, now time.Time) ([]WatchmanLine, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+watchmanLineCols+` FROM watchman_lines
		WHERE delivered_at IS NULL OR delivery = '`+WatchmanLineSending+`' AND datetime(delivered_at) <= datetime(?)
		   OR `+lostOpening+` ORDER BY id`, wmTime(lost), wmTime(now.Add(-WatchmanOpeningLostAfter)))
	if err != nil {
		return nil, fmt.Errorf("reading the lines for the agents: %w", err)
	}
	return scanWatchmanLines(rows)
}

// WatchmanLineReaders are the sessions l may be typed into, the first that
// runs: its own, then, unless it is about a pass or Watchman's own, the unfinished ones on its
// target and on its session's target, the newest first.
func WatchmanLineReaders(ctx context.Context, q interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}, l WatchmanLine) (readers []int64, err error) {
	if l.SessionID != 0 {
		readers = append(readers, l.SessionID)
	}
	if l.ofPass() || l.ItemID != 0 {
		return readers, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT id FROM terminal_sessions
		WHERE finished_at IS NULL AND `+NotDeletingSQL+` AND kind IN `+agentkind.SQLKinds()+` AND id != ?1
		  AND target_id IN (?2, (SELECT target_id FROM terminal_sessions WHERE id = ?1))
		ORDER BY target_id != ?2, id DESC`, l.SessionID, l.TargetID)
	if err != nil {
		return nil, fmt.Errorf("reading who takes the line %d: %w", l.ID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("reading who takes the line %d: %w", l.ID, err)
		}
		readers = append(readers, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading who takes the line %d: %w", l.ID, err)
	}
	return readers, nil
}

// LastWatchmanLineTx is the line stored last, by this transaction.
func LastWatchmanLineTx(ctx context.Context, tx *sql.Tx) (l WatchmanLine, err error) {
	//nolint:gosec // only constants are joined in
	rows, err := tx.QueryContext(ctx, `SELECT `+watchmanLineCols+` FROM watchman_lines ORDER BY id DESC LIMIT 1`)
	if err != nil {
		return l, fmt.Errorf("reading the stored line: %w", err)
	}
	lines, err := scanWatchmanLines(rows)
	if err != nil {
		return l, err
	}
	if len(lines) == 0 {
		return l, fmt.Errorf("reading the stored line: %w", sql.ErrNoRows)
	}
	return lines[0], nil
}

// MarkWatchmanLine marks l right before it is typed: as sending, or, marked
// before, as sent again. False when somebody took it meanwhile.
func (db *DB) MarkWatchmanLine(l WatchmanLine, now time.Time) (bool, error) {
	from, to, args := `delivered_at IS NULL`, WatchmanLineSending, []any{}
	if l.MarkedAt != nil { // a new start may have taken it since, with a mark of its own
		from, to, args = `delivery = ? AND datetime(delivered_at) = datetime(?)`, WatchmanLineAgain, []any{l.mark, wmTime(*l.MarkedAt)}
	}
	res, err := db.Exec(`UPDATE watchman_lines SET delivered_at = ?, delivery = ? WHERE id = ? AND `+from,
		append([]any{wmTime(now), to, l.ID}, args...)...)
	if err != nil {
		return false, fmt.Errorf("marking the line %d: %w", l.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("marking the line %d: %w", l.ID, err)
	}
	return n > 0, nil
}

// EndWatchmanLine stores how the line id ended, and the session that took it;
// 0 = none did.
func (db *DB) EndWatchmanLine(id, session int64, delivery string, now time.Time) error {
	if _, err := db.Exec(`UPDATE watchman_lines SET delivered_at = ?, delivery = ?,
		session_id = COALESCE((SELECT id FROM terminal_sessions WHERE id = ?), session_id) WHERE id = ?`, wmTime(now), delivery, session, id); err != nil {
		return fmt.Errorf("noting the delivery of line %d: %w", id, err)
	}
	return nil
}

// EndHeldWatchmanLines settles the lines that a launch took (TakeTargetLines)
// for prompt, the first message stored on the row of session: ended while the
// row holds it, or, when a run may have sent it (ran), holds none by now. Else
// nothing says who has them (another launch's prompt, a deleted row, or no
// prompt and no run), so they wait again: said twice, never lost. A line that
// is not in this launch's mark any more is left alone, and one whose mark stays
// on an error is offered again (WatchmanOpeningLostAfter).
func (db *DB) EndHeldWatchmanLines(session int64, prompt string, ran bool, now time.Time, lines ...WatchmanLine) error {
	if len(lines) == 0 {
		return nil
	}
	err := db.WithTx(func(tx *sql.Tx) error {
		var holds bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM terminal_sessions
			WHERE id = ? AND (held_prompt = ? OR held_prompt IS NULL AND ?) AND `+NotDeletingSQL+`)`,
			session, prompt, ran).Scan(&holds); err != nil {
			return err
		}
		for _, l := range lines {
			at, delivery, by := any(nil), l.mark, int64(0)
			if holds {
				at, delivery, by = wmTime(now), WatchmanLineOpened, session
			} else if l.MarkedAt != nil {
				at = wmTime(*l.MarkedAt)
			}
			if _, err := tx.Exec(`UPDATE watchman_lines SET delivered_at = ?, delivery = ?, session_id = COALESCE(NULLIF(?, 0), session_id)
				WHERE id = ? AND delivery = '`+WatchmanLineOpening+`' AND delivered_at = ?`, at, delivery, by, l.ID, l.taken); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("ending the owner's lines of terminal session %d: %w", session, err)
	}
	return nil
}

// GiveBackWatchmanLines puts marked lines back as they were read: they reached
// nobody. A line that a newer launch has taken since stays that launch's.
func (db *DB) GiveBackWatchmanLines(lines ...WatchmanLine) error {
	var errs []error
	for _, l := range lines {
		var at any
		if l.MarkedAt != nil {
			at = wmTime(*l.MarkedAt)
		}
		if _, err := db.Exec(`UPDATE watchman_lines SET delivered_at = ?, delivery = ? WHERE id = ?
			AND NOT (? <> '' AND delivery = '`+WatchmanLineOpening+`' AND COALESCE(delivered_at, '') <> ?)`, at, l.mark, l.ID, l.taken, l.taken); err != nil {
			errs = append(errs, fmt.Errorf("putting the line %d back: %w", l.ID, err))
		}
	}
	return errors.Join(errs...)
}

// TakeTargetLines marks the waiting lines about targetID, and those of a
// session that worked on it, for the target's new session's first message,
// oldest first; those an earlier start died with are waiting too. The ones of a
// session that runs are left to it, the ones about a pass, which the new
// session does not have, Watchman's own, and the ones that are over.
func (db *DB) TakeTargetLines(ctx context.Context, targetID int64, runs func(session int64) bool, now time.Time) (taken []WatchmanLine, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("taking the lines of target %d: %w", targetID, err)
	}
	defer func() { _ = tx.Rollback() }()
	//nolint:gosec // only constants are joined in; the target is bound
	rows, err := tx.QueryContext(ctx, `SELECT `+watchmanLineCols+` FROM watchman_lines WHERE (delivered_at IS NULL OR `+lostOpening+`)
		AND (target_id = ? OR session_id IN (SELECT id FROM terminal_sessions WHERE target_id = ?)) ORDER BY id`,
		wmTime(now.Add(-WatchmanOpeningLostAfter)), targetID, targetID)
	if err != nil {
		return nil, fmt.Errorf("taking the lines of target %d: %w", targetID, err)
	}
	lines, err := scanWatchmanLines(rows)
	if err != nil {
		return nil, err
	}
	for _, l := range lines {
		if l.SessionID != 0 && runs(l.SessionID) || l.ofPass() || l.ItemID != 0 || l.Over {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE watchman_lines SET delivered_at = ?, delivery = ? WHERE id = ?`, wmTime(now), WatchmanLineOpening, l.ID); err != nil {
			return nil, fmt.Errorf("taking the lines of target %d: %w", targetID, err)
		}
		l.taken = wmTime(now)
		taken = append(taken, l)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("taking the lines of target %d: %w", targetID, err)
	}
	return taken, nil
}
