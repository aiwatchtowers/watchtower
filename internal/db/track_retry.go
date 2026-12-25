package db

import (
	"database/sql"
	"fmt"
)

// GetTrackRetryDigests returns the channel digests whose track-extraction batch
// failed in an earlier run and that are still owed a retry.
func (db *DB) GetTrackRetryDigests() ([]Digest, error) {
	rows, err := db.Query(`SELECT d.id, d.channel_id, d.period_from, d.period_to, d.type, d.summary, d.topics, d.decisions, d.action_items, d.people_signals, d.situations, d.running_summary, d.message_count, d.model, d.input_tokens, d.output_tokens, d.cost_usd, d.created_at, d.read_at
		FROM track_retry_digests r JOIN digests d ON d.id = r.digest_id
		WHERE d.type = 'channel'
		ORDER BY d.created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("querying track retry digests: %w", err)
	}
	defer rows.Close()
	var digests []Digest
	for rows.Next() {
		var d Digest
		if err := rows.Scan(&d.ID, &d.ChannelID, &d.PeriodFrom, &d.PeriodTo, &d.Type,
			&d.Summary, &d.Topics, &d.Decisions, &d.ActionItems, &d.PeopleSignals, &d.Situations, &d.RunningSummary,
			&d.MessageCount, &d.Model, &d.InputTokens, &d.OutputTokens, &d.CostUSD, &d.CreatedAt, &d.ReadAt); err != nil {
			return nil, fmt.Errorf("scanning track retry digest: %w", err)
		}
		digests = append(digests, d)
	}
	return digests, rows.Err()
}

// OweTrackRetryDigests puts the digests into the retry set without an attempt;
// one already there is left as it is. For failures counted elsewhere.
func (db *DB) OweTrackRetryDigests(ids []int) error {
	for _, id := range ids {
		if _, err := db.Exec(`INSERT INTO track_retry_digests (digest_id) VALUES (?)
			ON CONFLICT(digest_id) DO NOTHING`, id); err != nil {
			return fmt.Errorf("keeping track digest %d for retry: %w", id, err)
		}
	}
	return nil
}

// SettleTrackRetryDigests records one tracks run's outcome in the retry set, in
// one transaction: every id in done leaves the set; every id in failed gains an
// attempt (joining the set if new); every id in failedDaily — owed digests of a
// run in which every batch failed — gains an attempt only if it has not been
// charged yet on the UTC date day. A charged id that reaches maxAttempts leaves
// the set (the run gives up on it). Returns how many digests were given up on.
func (db *DB) SettleTrackRetryDigests(done, failed, failedDaily []int, day string, maxAttempts int) (int, error) {
	if len(done) == 0 && len(failed) == 0 && len(failedDaily) == 0 {
		return 0, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("settling track retry digests: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range done {
		if _, err := tx.Exec(`DELETE FROM track_retry_digests WHERE digest_id = ?`, id); err != nil {
			return 0, fmt.Errorf("clearing track retry digest %d: %w", id, err)
		}
	}
	gaveUp := 0
	charge := func(id int, query string) error {
		var attempts int
		err := tx.QueryRow(query, id, day).Scan(&attempts)
		if err == sql.ErrNoRows {
			return nil // already charged today (daily) — nothing to do
		}
		if err != nil {
			return fmt.Errorf("recording track retry digest %d: %w", id, err)
		}
		if attempts < maxAttempts {
			return nil
		}
		if _, err := tx.Exec(`DELETE FROM track_retry_digests WHERE digest_id = ?`, id); err != nil {
			return fmt.Errorf("dropping track retry digest %d: %w", id, err)
		}
		gaveUp++
		return nil
	}
	for _, id := range failed {
		if err := charge(id, `INSERT INTO track_retry_digests (digest_id, attempts, last_charged_day) VALUES (?1, 1, ?2)
			ON CONFLICT(digest_id) DO UPDATE SET attempts = attempts + 1, last_charged_day = ?2,
				updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
			RETURNING attempts`); err != nil {
			return 0, err
		}
	}
	for _, id := range failedDaily {
		if err := charge(id, `UPDATE track_retry_digests SET attempts = attempts + 1, last_charged_day = ?2,
				updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
			WHERE digest_id = ?1 AND last_charged_day != ?2
			RETURNING attempts`); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("settling track retry digests: %w", err)
	}
	return gaveUp, nil
}
