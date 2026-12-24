package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// The attempts of a skipped meeting.recap or meeting.chapters row: why no
// model made the result. The local model gets one try. Only the cloud model's
// timeouts are counted, so the third value is their number.
const (
	TranscriptTooLong  = 0 // the recording does not fit the local model
	TranscriptFailed   = 1 // the local model gave no usable answer
	TranscriptNoAnswer = localFailureLimit
)

// transcriptSharable is true while recording ?2 exists and is not private.
// One statement checks it and writes, so a recording deleted or turned private
// meanwhile gets no row (MEETPRIV-01).
const transcriptSharable = `EXISTS (SELECT 1 FROM meeting_transcripts WHERE id = ?2 AND private = 0)`

// MarkTranscriptWaiting is MarkLocalWaiting for a recording's recap or
// chapters (tag). It reports false when the recording is gone, private or was
// given up on: then nothing waits.
func (db *DB) MarkTranscriptWaiting(tag string, id int64, at time.Time) (bool, error) {
	res, err := db.Exec(`INSERT INTO ai_local_state (kind, tag, item, at)
		SELECT 'waiting', ?1, CAST(?2 AS TEXT), ?3
		WHERE `+transcriptSharable+` AND NOT EXISTS (
			SELECT 1 FROM ai_local_state WHERE kind = 'skipped' AND tag = ?1 AND item = CAST(?2 AS TEXT))
		ON CONFLICT(kind, tag, item) DO UPDATE SET at = MIN(at, excluded.at)`, tag, id, localStateTime(at))
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil {
			return n > 0, nil
		}
	}
	return false, fmt.Errorf("marking %s of recording %d as waiting for the local model: %w", tag, id, err)
}

// IsTranscriptWaiting reports whether the recording's recap or chapters wait.
func (db *DB) IsTranscriptWaiting(tag string, id int64) (waits bool, err error) {
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM ai_local_state
		WHERE kind = 'waiting' AND tag = ? AND item = ?)`, tag, strconv.FormatInt(id, 10)).Scan(&waits); err != nil {
		return false, fmt.Errorf("checking whether %s of recording %d waits: %w", tag, id, err)
	}
	return waits, nil
}

// WaitingTranscript is a waiting recap or chapters (Tag) of recording Item.
type WaitingTranscript struct {
	Tag  string
	Item string
	// LocalTry is when the local model was last tried in vain; zero when never,
	// or when the last try was a counted one of the cloud model.
	LocalTry time.Time
}

// WaitingTranscripts returns the waiting recaps and chapters in the order to
// make them. Those not tried yet come first, recaps before chapters and the
// longest waiting before the others; then the one tried longest ago, so that
// one that uses up its pass each time does not hold up the rest.
func (db *DB) WaitingTranscripts() ([]WaitingTranscript, error) {
	fail := func(err error) ([]WaitingTranscript, error) {
		return nil, fmt.Errorf("listing the waiting recaps and chapters: %w", err)
	}
	rows, err := db.Query(`SELECT w.tag, w.item, CASE WHEN tried.attempts = 0 THEN tried.at END FROM ai_local_state w
		LEFT JOIN ai_local_state tried ON tried.kind = 'failing' AND tried.tag = w.tag AND tried.item = w.item
		WHERE w.kind = 'waiting' AND w.tag IN ('meeting.recap', 'meeting.chapters')
		ORDER BY COALESCE(tried.at, ''), w.tag = 'meeting.chapters', w.at, w.item`)
	if err != nil {
		return fail(err)
	}
	defer rows.Close()
	var out []WaitingTranscript
	for rows.Next() {
		var w WaitingTranscript
		var tried sql.NullString
		if err := rows.Scan(&w.Tag, &w.Item, &tried); err != nil {
			return fail(err)
		}
		if tried.Valid {
			if w.LocalTry, err = time.Parse(time.RFC3339, tried.String); err != nil {
				return fail(err)
			}
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	return out, nil
}

// TranscriptTried notes that a waiting recap or chapters used up a call of the
// local model, for WaitingTranscripts: its failing row gets the time and
// attempts 0. Timeouts of the cloud model counted before a source was ticked
// again are forgotten. Without a waiting row it does nothing.
func (db *DB) TranscriptTried(tag string, id int64, at time.Time) error {
	if _, err := db.Exec(`INSERT INTO ai_local_state (kind, tag, item, attempts, at)
		SELECT 'failing', tag, item, 0, ?3 FROM ai_local_state
		WHERE kind = 'waiting' AND tag = ?1 AND item = CAST(?2 AS TEXT)
		ON CONFLICT(kind, tag, item) DO UPDATE SET attempts = 0, at = excluded.at`, tag, id, localStateTime(at)); err != nil {
		return fmt.Errorf("noting a try of %s of recording %d: %w", tag, id, err)
	}
	return nil
}

// TranscriptTimedOut is RecordLocalFailure for a cloud call that gave no
// answer in time. Without a waiting row (never written, or gone with a
// recording closed or deleted during the call) it does nothing.
func (db *DB) TranscriptTimedOut(tag string, id int64, at time.Time) error {
	fail := func(err error) error {
		return fmt.Errorf("counting a timeout of %s of recording %d: %w", tag, id, err)
	}
	tx, err := db.Begin()
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()
	item := strconv.FormatInt(id, 10)
	var waits bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM ai_local_state
		WHERE kind = 'waiting' AND tag = ? AND item = ?)`, tag, item).Scan(&waits); err != nil {
		return fail(err)
	}
	if !waits {
		return nil
	}
	if _, _, err := recordLocalFailureTx(tx, tag, item, at); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return nil
}

// SkipTranscript gives up on a recording's recap or chapters after one try of
// the local model. why (TranscriptTooLong, TranscriptFailed) is kept as the
// row's attempts, for the app to show.
func (db *DB) SkipTranscript(tag string, id int64, why int, at time.Time) error {
	fail := func(err error) error {
		return fmt.Errorf("giving up on %s of recording %d for the local model: %w", tag, id, err)
	}
	tx, err := db.Begin()
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM ai_local_state
		WHERE kind IN ('waiting', 'failing') AND tag = ? AND item = CAST(? AS TEXT)`, tag, id); err != nil {
		return fail(err)
	}
	if _, err := tx.Exec(`INSERT INTO ai_local_state (kind, tag, item, attempts, at)
		SELECT 'skipped', ?1, CAST(?2 AS TEXT), ?3, ?4 WHERE `+transcriptSharable+`
		ON CONFLICT(kind, tag, item) DO UPDATE SET attempts = excluded.attempts, at = excluded.at`,
		tag, id, why, localStateTime(at)); err != nil {
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return nil
}

// dropTranscriptLocalState forgets that the recording's recap or chapters wait
// for the local model or were given up on.
func dropTranscriptLocalState(tx *sql.Tx, id int64) error {
	_, err := tx.Exec(`DELETE FROM ai_local_state
		WHERE tag IN ('meeting.recap', 'meeting.chapters') AND item = CAST(? AS TEXT)`, id)
	return err
}

// WithMeetingTranscriptTx reads recording id and runs write in one
// transaction, so what write checks on it still holds when it stores. now is
// nil when the recording is gone. An error of write rolls everything back.
func (db *DB) WithMeetingTranscriptTx(id int64, write func(tx *sql.Tx, now *MeetingTranscript) error) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var now *MeetingTranscript
	t, err := scanMeetingTranscript(tx.QueryRow(`SELECT `+meetingTranscriptColumns+`
		FROM meeting_transcripts WHERE id = ?`, id))
	switch {
	case err == nil:
		now = &t
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("loading meeting transcript %d: %w", id, err)
	}
	if err := write(tx, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing meeting transcript %d: %w", id, err)
	}
	return nil
}
