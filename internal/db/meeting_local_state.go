package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// The attempts of a skipped meeting.recap or meeting.chapters row: why the
// local model did not make the result. Both are final after one try.
const (
	TranscriptTooLong = 0 // the recording does not fit the model
	TranscriptFailed  = 1 // no usable answer, or none in time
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
