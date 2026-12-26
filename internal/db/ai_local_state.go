package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// localFailureLimit is how many failed attempts the local model gets at one
// item before the item is skipped.
const localFailureLimit = 3

// LocalStateRow is one piece of work waiting for the local model
// (ai_local_state, see 00255). Item is "" when the whole tag waits.
type LocalStateRow struct {
	Tag  string
	Item string
	At   time.Time
}

// localStateTime is fixed-width UTC, so SQL compares the times as text.
func localStateTime(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05Z")
}

// MarkLocalWaiting records that an item waits for the local model. A repeat
// keeps the earliest time. A skipped item is left alone: its waiting row would
// never go. Failures are never recorded with an empty item, so the row of a
// whole tag (item "") is not affected.
func (db *DB) MarkLocalWaiting(tag, item string, at time.Time) error {
	if _, err := db.Exec(`INSERT INTO ai_local_state (kind, tag, item, at)
		SELECT 'waiting', ?1, ?2, ?3
		WHERE NOT EXISTS (SELECT 1 FROM ai_local_state WHERE kind = 'skipped' AND tag = ?1 AND item = ?2)
		ON CONFLICT(kind, tag, item) DO UPDATE SET at = MIN(at, excluded.at)`, tag, item, localStateTime(at)); err != nil {
		return fmt.Errorf("marking %s %q as waiting for the local model: %w", tag, item, err)
	}
	return nil
}

// ForgetLocalReason takes reason off the waiting items of every tag that noted
// it at until or before; they wait on. With none, the usual case, it takes no
// write lock.
func (db *DB) ForgetLocalReason(reason string, until time.Time) error {
	const noted = ` WHERE kind = 'waiting' AND reason = ? AND reason_at <= ?`
	at := until.UTC().Format(localReasonTime)
	var found bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM ai_local_state`+noted+`)`, reason, at).Scan(&found); err != nil {
		return fmt.Errorf("looking for work waiting because of %s: %w", reason, err)
	}
	if !found {
		return nil
	}
	if _, err := db.Exec(`UPDATE ai_local_state SET reason = ''`+noted, reason, at); err != nil {
		return fmt.Errorf("forgetting that work waits because of %s: %w", reason, err)
	}
	return nil
}

// LocalWaiting returns the tag's waiting items, the longest waiting first.
func (db *DB) LocalWaiting(tag string) ([]LocalStateRow, error) {
	rows, err := db.Query(`SELECT tag, item, at FROM ai_local_state
		WHERE kind = 'waiting' AND tag = ? ORDER BY at, item`, tag)
	if err != nil {
		return nil, fmt.Errorf("listing work waiting for the local model: %w", err)
	}
	defer rows.Close()
	var out []LocalStateRow
	for rows.Next() {
		var r LocalStateRow
		var at string
		if err := rows.Scan(&r.Tag, &r.Item, &at); err != nil {
			return nil, fmt.Errorf("scanning work waiting for the local model: %w", err)
		}
		if r.At, err = time.Parse(time.RFC3339, at); err != nil {
			return nil, fmt.Errorf("reading the waiting time of %s %q: %w", r.Tag, r.Item, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LocalWaitingTag is what waits under one tag.
type LocalWaitingTag struct {
	// Rows is mostly 1: a whole tag waits in one row, whatever its backlog.
	Rows  int
	Since time.Time // the earliest
	// Reason is the last one noted (NoteLocalWait) and ReasonAt its time, zero
	// when none was.
	Reason   string
	ReasonAt time.Time
}

const localReasonTime = "2006-01-02T15:04:05.000Z" // fixed-width UTC too

// NoteLocalWait records why the last call for a waiting item did not run, as
// the code of a localonly.Reason; "" when it reached the model. An item that
// does not wait is left alone.
func (db *DB) NoteLocalWait(tag, item, reason string, at time.Time) error {
	if _, err := db.Exec(`UPDATE ai_local_state SET reason = ?, reason_at = ?
		WHERE kind = 'waiting' AND tag = ? AND item = ?`, reason, at.UTC().Format(localReasonTime), tag, item); err != nil {
		return fmt.Errorf("noting why %s %q waits for the local model: %w", tag, item, err)
	}
	return nil
}

// LocalWaitingByTag returns the tags that wait for the local model. A tag
// leaves only when its work succeeds, so one that no longer runs stays.
func (db *DB) LocalWaitingByTag() (map[string]LocalWaitingTag, error) {
	rows, err := db.Query(`SELECT tag, COUNT(*), MIN(at), MAX(reason_at),
		(SELECT reason FROM ai_local_state WHERE kind = 'waiting' AND tag = w.tag ORDER BY reason_at DESC LIMIT 1)
		FROM ai_local_state w WHERE kind = 'waiting' GROUP BY tag`)
	if err != nil {
		return nil, fmt.Errorf("counting work waiting for the local model: %w", err)
	}
	defer rows.Close()
	out := map[string]LocalWaitingTag{}
	for rows.Next() {
		var tag, at, reasonAt string
		var w LocalWaitingTag
		if err := rows.Scan(&tag, &w.Rows, &at, &reasonAt, &w.Reason); err != nil {
			return nil, fmt.Errorf("counting work waiting for the local model: %w", err)
		}
		if reasonAt != "" {
			if w.ReasonAt, err = time.Parse(time.RFC3339, reasonAt); err != nil {
				return nil, fmt.Errorf("reading when %s last waited: %w", tag, err)
			}
		}
		if w.Since, err = time.Parse(time.RFC3339, at); err != nil {
			return nil, fmt.Errorf("reading the waiting time of %s: %w", tag, err)
		}
		out[tag] = w
	}
	return out, rows.Err()
}

// RecordLocalFailure counts one failed attempt of the local model at an item.
// The failure that reaches localFailureLimit turns the item's failing row into
// a skipped one and drops its waiting row: nothing waits for work given up on.
// A further call on a skipped item changes nothing.
func (db *DB) RecordLocalFailure(tag, item string, at time.Time) (attempts int, skipped bool, err error) {
	fail := func(err error) (int, bool, error) {
		return 0, false, fmt.Errorf("recording a local model failure of %s %q: %w", tag, item, err)
	}
	tx, err := db.Begin()
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()
	if attempts, skipped, err = recordLocalFailureTx(tx, tag, item, at); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return attempts, skipped, nil
}

func recordLocalFailureTx(tx *sql.Tx, tag, item string, at time.Time) (attempts int, skipped bool, err error) {
	err = tx.QueryRow(`SELECT attempts FROM ai_local_state
		WHERE kind = 'skipped' AND tag = ? AND item = ?`, tag, item).Scan(&attempts)
	if err == nil {
		return attempts, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	if err := tx.QueryRow(`INSERT INTO ai_local_state (kind, tag, item, attempts, at) VALUES ('failing', ?, ?, 1, ?)
		ON CONFLICT(kind, tag, item) DO UPDATE SET attempts = attempts + 1, at = excluded.at
		RETURNING attempts`, tag, item, localStateTime(at)).Scan(&attempts); err != nil {
		return 0, false, err
	}
	if attempts < localFailureLimit {
		return attempts, false, nil
	}
	if _, err := tx.Exec(`UPDATE ai_local_state SET kind = 'skipped'
		WHERE kind = 'failing' AND tag = ? AND item = ?`, tag, item); err != nil {
		return 0, false, err
	}
	_, err = tx.Exec(`DELETE FROM ai_local_state
		WHERE kind = 'waiting' AND tag = ? AND item = ?`, tag, item)
	return attempts, true, err
}

// IsLocalSkipped reports whether the local model gave up on the item.
func (db *DB) IsLocalSkipped(tag, item string) (bool, error) {
	var skipped bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM ai_local_state
		WHERE kind = 'skipped' AND tag = ? AND item = ?)`, tag, item).Scan(&skipped); err != nil {
		return false, fmt.Errorf("checking whether %s %q is skipped: %w", tag, item, err)
	}
	return skipped, nil
}

// ClearLocalState forgets an item's waiting time and failures (it succeeded).
// A skipped row stays: it is the record the settings screen counts. With
// nothing to forget, the usual case, it takes no write lock.
func (db *DB) ClearLocalState(tag, item string) error {
	var found bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM ai_local_state
		WHERE kind IN ('waiting', 'failing') AND tag = ? AND item = ?)`, tag, item).Scan(&found); err != nil {
		return fmt.Errorf("reading the local model state of %s %q: %w", tag, item, err)
	}
	if !found {
		return nil
	}
	if _, err := db.Exec(`DELETE FROM ai_local_state
		WHERE kind IN ('waiting', 'failing') AND tag = ? AND item = ?`, tag, item); err != nil {
		return fmt.Errorf("clearing the local model state of %s %q: %w", tag, item, err)
	}
	return nil
}

// LocalFailing returns the tag's items that failed and are not given up on.
func (db *DB) LocalFailing(tag string) ([]string, error) {
	rows, err := db.Query(`SELECT item FROM ai_local_state WHERE kind = 'failing' AND tag = ? ORDER BY item`, tag)
	if err != nil {
		return nil, fmt.Errorf("listing items the local model failed at: %w", err)
	}
	defer rows.Close()
	var items []string
	for rows.Next() {
		var item string
		if err := rows.Scan(&item); err != nil {
			return nil, fmt.Errorf("scanning items the local model failed at: %w", err)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// CountLocalSkipped counts the items skipped at or after since.
func (db *DB) CountLocalSkipped(since time.Time) (int, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ai_local_state WHERE kind = 'skipped' AND at >= ?`,
		localStateTime(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting items the local model skipped: %w", err)
	}
	return n, nil
}

// PruneLocalState deletes the skipped and failing rows older than before. A
// failing row's time is its last failure, so an item that still fails stays.
// Waiting rows are a work queue and have no age limit.
func (db *DB) PruneLocalState(before time.Time) error {
	if _, err := db.Exec(`DELETE FROM ai_local_state WHERE kind IN ('skipped', 'failing') AND at < ?`, localStateTime(before)); err != nil {
		return fmt.Errorf("pruning the local model state: %w", err)
	}
	return nil
}
