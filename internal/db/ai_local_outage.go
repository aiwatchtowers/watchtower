package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// LocalOutage is how long the local model has been missing (ai_local_outage,
// see 00257).
type LocalOutage struct {
	Since time.Time
	Seen  time.Time // the last look that found it missing
	// Server and Model are what was looked for.
	Server, Model string
}

// LocalOutage returns the current outage; ok is false when there is none. A
// time that cannot be read is an error, never an outage.
func (db *DB) LocalOutage() (o LocalOutage, ok bool, err error) {
	var since, seen string
	err = db.QueryRow(`SELECT since, seen, server, model FROM ai_local_outage`).
		Scan(&since, &seen, &o.Server, &o.Model)
	if errors.Is(err, sql.ErrNoRows) {
		return LocalOutage{}, false, nil
	}
	if err != nil {
		return LocalOutage{}, false, fmt.Errorf("reading the local model's outage: %w", err)
	}
	if o.Since, err = time.Parse(time.RFC3339, since); err != nil {
		return LocalOutage{}, false, fmt.Errorf("reading since of the local model's outage: %w", err)
	}
	if o.Seen, err = time.Parse(time.RFC3339, seen); err != nil {
		return LocalOutage{}, false, fmt.Errorf("reading seen of the local model's outage: %w", err)
	}
	return o, true, nil
}

// SaveLocalOutage records the outage in place of the one recorded before.
func (db *DB) SaveLocalOutage(o LocalOutage) error {
	if _, err := db.Exec(`INSERT INTO ai_local_outage (id, since, seen, server, model) VALUES (1, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET since = excluded.since, seen = excluded.seen,
			server = excluded.server, model = excluded.model`,
		localStateTime(o.Since), localStateTime(o.Seen), o.Server, o.Model); err != nil {
		return fmt.Errorf("saving the local model's outage: %w", err)
	}
	return nil
}

// ExtendLocalOutage records that the model was still missing at seen. It is
// false, and nothing is written, when the row is no longer o: someone ended
// the outage since it was saved.
func (db *DB) ExtendLocalOutage(o LocalOutage, seen time.Time) (bool, error) {
	res, err := db.Exec(`UPDATE ai_local_outage SET seen = ?
		WHERE since = ? AND seen = ? AND server = ? AND model = ?`,
		localStateTime(seen), localStateTime(o.Since), localStateTime(o.Seen), o.Server, o.Model)
	if err != nil {
		return false, fmt.Errorf("extending the local model's outage: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("extending the local model's outage: %w", err)
	}
	return n == 1, nil
}

// ClearLocalOutage ends the outage. With none recorded, the usual case, it
// takes no write lock. It waits for another process's write no longer than
// ctx's deadline.
func (db *DB) ClearLocalOutage(ctx context.Context) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("reading the local model's outage: %w", err)
	}
	defer conn.Close() //nolint:errcheck // it only goes back to the pool
	var found bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM ai_local_outage)`).Scan(&found); err != nil {
		return fmt.Errorf("reading the local model's outage: %w", err)
	}
	if !found {
		return nil
	}
	restore, err := busyUntilDeadline(ctx, conn)
	if err != nil {
		return fmt.Errorf("clearing the local model's outage: %w", err)
	}
	defer func() { err = errors.Join(err, restore()) }()
	if _, err := conn.ExecContext(ctx, `DELETE FROM ai_local_outage`); err != nil {
		return fmt.Errorf("clearing the local model's outage: %w", err)
	}
	return nil
}

// busyUntilDeadline shortens conn's busy_timeout to what is left until ctx's
// deadline, because the end of ctx does not interrupt that wait. restore puts
// the old one back; a connection where that fails leaves the pool.
func busyUntilDeadline(ctx context.Context, conn *sql.Conn) (restore func() error, err error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return func() error { return nil }, nil
	}
	var before int64
	if err := conn.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&before); err != nil {
		return nil, fmt.Errorf("reading busy_timeout: %w", err)
	}
	set := func(ctx context.Context, ms int64) error {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout=%d", ms)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			return fmt.Errorf("setting busy_timeout: %w", err)
		}
		return nil
	}
	if err := set(ctx, max(0, min(before, time.Until(deadline).Milliseconds()))); err != nil {
		return nil, err
	}
	return func() error { return set(context.Background(), before) }, nil
}

// LocalSent is one call of ticked data sent to a provider because the local
// model was missing (ai_local_sent, see 00257).
type LocalSent struct {
	ID       int64
	At       time.Time
	Tag      string
	Sources  []string
	Provider string
	Outage   string // LocalOutage.Since as stored: UTC, RFC 3339, whole seconds
	Reason   string // server_down or model_missing
}

// AddLocalSent records a call that is about to be sent. The ID is ignored.
func (db *DB) AddLocalSent(s LocalSent) error {
	if s.Sources == nil {
		s.Sources = []string{} // [] in the column, not null
	}
	sources, err := json.Marshal(s.Sources)
	if err != nil {
		return fmt.Errorf("encoding the sources of a sent %s call: %w", s.Tag, err)
	}
	if _, err := db.Exec(`INSERT INTO ai_local_sent (at, tag, sources, provider, outage, reason)
		VALUES (?, ?, ?, ?, ?, ?)`,
		localStateTime(s.At), s.Tag, string(sources), s.Provider, s.Outage, s.Reason); err != nil {
		return fmt.Errorf("recording a sent %s call: %w", s.Tag, err)
	}
	return nil
}

// ListLocalSent returns the calls sent at or after since, newest first, never
// nil.
func (db *DB) ListLocalSent(since time.Time) ([]LocalSent, error) {
	rows, err := db.Query(`SELECT id, at, tag, sources, provider, outage, reason FROM ai_local_sent
		WHERE at >= ? ORDER BY at DESC, id DESC`, localStateTime(since))
	if err != nil {
		return nil, fmt.Errorf("listing sent calls: %w", err)
	}
	defer rows.Close()
	out := []LocalSent{}
	for rows.Next() {
		var s LocalSent
		var at, sources string
		if err := rows.Scan(&s.ID, &at, &s.Tag, &sources, &s.Provider, &s.Outage, &s.Reason); err != nil {
			return nil, fmt.Errorf("scanning sent calls: %w", err)
		}
		if s.At, err = time.Parse(time.RFC3339, at); err != nil {
			return nil, fmt.Errorf("reading the time of sent call %d: %w", s.ID, err)
		}
		if err := json.Unmarshal([]byte(sources), &s.Sources); err != nil {
			return nil, fmt.Errorf("reading the sources of sent call %d: %w", s.ID, err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing sent calls: %w", err)
	}
	return out, nil
}

// SentInOutage reports whether a call was sent because of the outage.
func (db *DB) SentInOutage(o LocalOutage) (bool, error) {
	var sent bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM ai_local_sent WHERE outage = ?)`,
		localStateTime(o.Since)).Scan(&sent); err != nil {
		return false, fmt.Errorf("looking for calls sent in the outage: %w", err)
	}
	return sent, nil
}

// CountLocalSent counts the calls sent at or after since.
func (db *DB) CountLocalSent(since time.Time) (int, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ai_local_sent WHERE at >= ?`,
		localStateTime(since)).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting sent calls: %w", err)
	}
	return n, nil
}

// PruneLocalSent deletes the calls sent before the given time.
func (db *DB) PruneLocalSent(before time.Time) error {
	if _, err := db.Exec(`DELETE FROM ai_local_sent WHERE at < ?`, localStateTime(before)); err != nil {
		return fmt.Errorf("pruning sent calls: %w", err)
	}
	return nil
}
