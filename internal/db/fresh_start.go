package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// The writes of the fresh start, the one-time clearing of the Inbox after an
// update (spec 2026-12-31-fresh-start). Each is one statement in the
// transaction of freshstart.Run, which orders them; the fault seam after each
// proves that a failure at any of them leaves nothing behind.

// FreshSeen is one row of inbox_fresh_seen. internal/freshstart makes the
// keys and versions and reads them back.
type FreshSeen struct {
	Source    string
	AccountID int64
	Kind      string
	Ref       string
	Version   string
}

// freshExec runs one statement of the fresh start, then its fault seam.
func freshExec(ctx context.Context, tx *sql.Tx, step, query string, args ...any) error {
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("fresh start (%s): %w", step, err)
	}
	return fault("fresh_start." + step)
}

// FreshStartPending reports whether the old Inbox still waits to be cleared.
// A file with no setup row has nothing to clear.
func FreshStartPending(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (bool, error) {
	var state string
	err := q.QueryRowContext(ctx, `SELECT fresh_start FROM inbox_setup WHERE id = 1`).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the state of the fresh start: %w", err)
	}
	return state == "pending", nil
}

// The marker is the row of inbox_fresh_seen that says when the Inbox was
// cleared: version is the moment in Unix seconds. It belongs to no account, so
// no removal of one takes it. The setup row holds the same moment, but it
// reaches the always-on host in the settings record, apart from the journal
// that brings the deletions and what is remembered.
const freshMarkerKey = `source = 'google' AND account_id = 0 AND kind = 'cleared' AND ref = 'inbox'`

// MarkFreshStartTx writes the marker. It is the clearing's first row, and the
// journal ships rows in the order they were written: a host that has any part
// of the clearing knows the moment. The one exception is the deletion of a row
// with an older change still to ship: it takes that change's place.
func MarkFreshStartTx(ctx context.Context, tx *sql.Tx, at time.Time) error {
	return freshExec(ctx, tx, "marker", insertFreshSeen+`VALUES ('google', 0, 'cleared', 'inbox', ?)`, strconv.FormatInt(at.Unix(), 10))
}

// FreshStartMoment is when the Inbox was cleared, in Unix seconds, 0 for
// never: the setup row's moment, or the marker's while the setup row does not
// know it. Whatever compares a time with the fresh start asks here
// (freshstart.Load for the detectors).
func FreshStartMoment(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (int64, error) {
	var at int64
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(
		(SELECT NULLIF(fresh_start_at, 0) FROM inbox_setup WHERE id = 1),
		(SELECT CAST(version AS INTEGER) FROM inbox_fresh_seen WHERE `+freshMarkerKey+`), 0)`).Scan(&at); err != nil {
		return 0, fmt.Errorf("reading the moment of the fresh start: %w", err)
	}
	return at, nil
}

// FreshSeenTable is a synced table whose rows are remembered by one INSERT …
// SELECT: the ref and the version are its own columns.
type FreshSeenTable int

const (
	FreshSeenGmail FreshSeenTable = iota
	FreshSeenJiraComments
	FreshSeenJiraIssues
	FreshSeenLinearComments
	FreshSeenLinearIssues
)

// freshSeenSelects read (account_id, ref, version) of every stored row in
// key order: rows written in the order of the primary key append to it,
// which is about five times faster on a large table.
var freshSeenSelects = map[FreshSeenTable]struct{ step, query string }{
	FreshSeenGmail:          {"seen_gmail", `SELECT ?, account_id, ?, id, '' FROM gmail_messages ORDER BY account_id, id`},
	FreshSeenJiraComments:   {"seen_jira_comments", `SELECT ?, account_id, ?, id, '' FROM jira_comments ORDER BY account_id, id`},
	FreshSeenJiraIssues:     {"seen_jira_issues", `SELECT ?, account_id, ?, key, updated_at FROM jira_issues ORDER BY account_id, key`},
	FreshSeenLinearComments: {"seen_linear_comments", `SELECT ?, account_id, ?, id, '' FROM linear_comments ORDER BY account_id, id`},
	FreshSeenLinearIssues:   {"seen_linear_issues", `SELECT ?, account_id, ?, id, updated_at FROM linear_issues ORDER BY account_id, id`},
}

const insertFreshSeen = `INSERT INTO inbox_fresh_seen (source, account_id, kind, ref, version) `

// RememberTableTx remembers every row of table t under source and kind.
func RememberTableTx(ctx context.Context, tx *sql.Tx, t FreshSeenTable, source, kind string) error {
	s := freshSeenSelects[t]
	return freshExec(ctx, tx, s.step, insertFreshSeen+s.query, source, kind)
}

// RememberRowsTx remembers rows, which the caller has read to the end and
// sorted by key. step names them for the fault seam.
func RememberRowsTx(ctx context.Context, tx *sql.Tx, step string, rows []FreshSeen) error {
	stmt, err := tx.PrepareContext(ctx, insertFreshSeen+`VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("fresh start (%s): %w", step, err)
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.ExecContext(ctx, r.Source, r.AccountID, r.Kind, r.Ref, r.Version); err != nil {
			return fmt.Errorf("fresh start (%s): %w", step, err)
		}
	}
	return fault("fresh_start." + step)
}

// RememberBriefsTx remembers the dates (YYYY-MM-DD), from first to last, whose
// brief was made. A brief belongs to no account: account 0.
func RememberBriefsTx(ctx context.Context, tx *sql.Tx, source, kind, first, last string) error {
	return freshExec(ctx, tx, "seen_brief", insertFreshSeen+`SELECT DISTINCT ?, 0, ?, date, ''
		FROM briefings WHERE date BETWEEN ? AND ? ORDER BY date`, source, kind, first, last)
}

// KeepTrackLinksTx copies the message link of every Inbox item into the track
// events that came from it, before the items go. source_id is text: only the
// exact decimal id names an item, as the readers parse it.
func KeepTrackLinksTx(ctx context.Context, tx *sql.Tx) error {
	return freshExec(ctx, tx, "track_links", `UPDATE track_events SET source_permalink = i.permalink
		FROM inbox_items i
		WHERE track_events.source_type = 'inbox'
		  AND i.id = CAST(track_events.source_id AS INTEGER) AND CAST(i.id AS TEXT) = track_events.source_id
		  AND i.permalink != ''`)
}

// ClearInboxItemsTx deletes every Inbox item; the situation signals go with
// them by their foreign key.
func ClearInboxItemsTx(ctx context.Context, tx *sql.Tx) error {
	return freshExec(ctx, tx, "items", `DELETE FROM inbox_items`)
}

// ClearInboxCardsTx deletes the automation cards in the Inbox, closed ones
// too. Reports and briefing outputs are not cards and stay.
func ClearInboxCardsTx(ctx context.Context, tx *sql.Tx) error {
	return freshExec(ctx, tx, "cards", `DELETE FROM automation_outputs WHERE kind = 'inbox'`)
}

// ClearBriefingsTx deletes every brief; a day plan made from one stays and
// loses the reference by its foreign key.
func ClearBriefingsTx(ctx context.Context, tx *sql.Tx) error {
	return freshExec(ctx, tx, "briefs", `DELETE FROM briefings`)
}

// ClearInboxRoutesTx deletes every route: the automations post to the root.
func ClearInboxRoutesTx(ctx context.Context, tx *sql.Tx) error {
	return freshExec(ctx, tx, "routes", `DELETE FROM inbox_folder_routes`)
}

// ClearOwnerFoldersTx deletes the owner's folders level by level, children
// before parents: a folder's foreign key refuses a parent that still has a
// child. The root and Needs approval, which is always in the root, stay.
func ClearOwnerFoldersTx(ctx context.Context, tx *sql.Tx) error {
	for {
		res, err := tx.ExecContext(ctx, `DELETE FROM inbox_folders WHERE kind = 'owner'
			AND NOT EXISTS (SELECT 1 FROM inbox_folders c WHERE c.parent_id = inbox_folders.id)`)
		if err != nil {
			return fmt.Errorf("fresh start (folders): %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("fresh start (folders): %w", err)
		}
		if err := fault("fresh_start.folders"); err != nil {
			return err
		}
		if n == 0 {
			break
		}
	}
	// Folders whose parents form a loop have no last child. The clearing runs
	// once, so what stayed now would stay for good.
	var left int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM inbox_folders WHERE kind = 'owner'`).Scan(&left); err != nil {
		return fmt.Errorf("fresh start (folders): %w", err)
	}
	if left > 0 {
		return fmt.Errorf("fresh start (folders): %d folders form a loop", left)
	}
	return nil
}

// BumpInboxFolderRevisionTx raises the folder tree's revision: a folder write
// prepared on the old tree is refused.
func BumpInboxFolderRevisionTx(ctx context.Context, tx *sql.Tx) error {
	return freshExec(ctx, tx, "folder_revision", `UPDATE inbox_folder_state SET revision = revision + 1 WHERE id = 1`)
}

// FinishFreshStartTx marks the Inbox cleared at the moment at. The owner's
// words, state and revision stay.
func FinishFreshStartTx(ctx context.Context, tx *sql.Tx, at time.Time) error {
	return freshExec(ctx, tx, "done", `UPDATE inbox_setup SET fresh_start = 'done', fresh_start_at = ?, fresh_start_error = '',
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = 1`, at.Unix())
}

// StoreFreshStartError keeps why the clearing failed, for the Inbox to say,
// in a transaction of its own and only while it still waits. reason is shown
// on screen and sent to the always-on host: it must hold no private data.
func (db *DB) StoreFreshStartError(ctx context.Context, reason string) error {
	tx, err := db.BeginTx(ctx, nil) // BEGIN IMMEDIATE (_txlock=immediate)
	if err != nil {
		return fmt.Errorf("storing the fresh start's error: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := freshExec(ctx, tx, "error", `UPDATE inbox_setup SET fresh_start_error = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = 1 AND fresh_start = 'pending'`, reason); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storing the fresh start's error: %w", err)
	}
	return nil
}
