package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// pressTimeLayout is the UTC text form of owner_presses.at: fixed-width
// fractional seconds, so the text sorts as the time does and the prune's
// `at < cutoff` compares correctly.
const pressTimeLayout = "2006-01-02T15:04:05.000Z"

// ErrPressRecorded is returned by BeginPressTx and RecordDonePressTx when
// this host already holds a row of the press that is not void: another
// delivery of the same press got there first.
var ErrPressRecorded = errors.New("db: the press is already recorded on this host")

// PressKey names one phone Inbox press: the id the phone mints once per tap
// and the command, target and verb it acts with.
type PressKey struct{ PressID, Command, Target, Verb string }

// PressRecord is one owner_presses row. Host is empty on this host's own
// row and the peer's host id on a row applied from the peer.
type PressRecord struct {
	Host, PressID, Command, Target, Verb, State, ResultJSON, RequestID string
	At                                                                 time.Time
}

// PressRecords returns every row of pressID, this host's and the peer's,
// this host's own row first.
func (db *DB) PressRecords(ctx context.Context, pressID string) ([]PressRecord, error) {
	return pressRecords(db.QueryContext(ctx, pressRecordsQuery, pressID))
}

// PressRecordsTx is PressRecords inside the caller's transaction: under its
// write lock, so no row of the press, this host's or the peer's (a journal
// apply), lands between the read and the caller's write.
func PressRecordsTx(tx *sql.Tx, pressID string) ([]PressRecord, error) {
	return pressRecords(tx.Query(pressRecordsQuery, pressID))
}

const pressRecordsQuery = `SELECT host, press_id, command, target, verb, state, result_json, request_id, at
FROM owner_presses WHERE press_id = ? ORDER BY host <> '', host`

func pressRecords(rows *sql.Rows, err error) ([]PressRecord, error) {
	if err != nil {
		return nil, fmt.Errorf("press records: %w", err)
	}
	defer rows.Close()
	var out []PressRecord
	for rows.Next() {
		var r PressRecord
		var at string
		if err := rows.Scan(&r.Host, &r.PressID, &r.Command, &r.Target, &r.Verb, &r.State, &r.ResultJSON, &r.RequestID, &at); err != nil {
			return nil, fmt.Errorf("press records: %w", err)
		}
		if r.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("press records: at of %q on host %q: %w", r.PressID, r.Host, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("press records: %w", err)
	}
	return out, nil
}

// BeginPressTx records a non-idempotent press as this host's begun row
// inside the caller's transaction: it inserts the row, or takes over a void
// own row. Any other own row fails with ErrPressRecorded.
func BeginPressTx(tx *sql.Tx, k PressKey, requestID string, at time.Time) error {
	return upsertOwnPressTx(tx, k, "begun", requestID, "", at, "begin press")
}

// RecordDonePressTx records a guarded press as this host's done row with
// its result inside the caller's transaction: it inserts the row, or takes
// over a void own row. Any other own row fails with ErrPressRecorded.
func RecordDonePressTx(tx *sql.Tx, k PressKey, requestID, resultJSON string, at time.Time) error {
	return upsertOwnPressTx(tx, k, "done", requestID, resultJSON, at, "record done press")
}

func upsertOwnPressTx(tx *sql.Tx, k PressKey, state, requestID, resultJSON string, at time.Time, what string) error {
	res, err := tx.Exec(`INSERT INTO owner_presses (host, press_id, command, target, verb, state, result_json, request_id, at)
VALUES ('', ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(host, press_id) DO UPDATE SET
  command = excluded.command, target = excluded.target, verb = excluded.verb, state = excluded.state,
  result_json = excluded.result_json, request_id = excluded.request_id, at = excluded.at
WHERE owner_presses.state = 'void'`,
		k.PressID, k.Command, k.Target, k.Verb, state, resultJSON, requestID, at.UTC().Format(pressTimeLayout))
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := requireOneRow(res, what); err != nil {
		if errors.Is(err, ErrTowerRequestExists) {
			return ErrPressRecorded
		}
		return err
	}
	return nil
}

// FinishPressTx moves this host's begun row of pressID to done with the
// result, inside the caller's transaction. No begun own row is an error.
func FinishPressTx(tx *sql.Tx, pressID, resultJSON string, at time.Time) error {
	return settleOwnPressTx(tx, pressID, "done", resultJSON, at, "finish press")
}

// VoidPressTx moves this host's begun row of pressID to void (the press
// wrote nothing), inside the caller's transaction, so a later delivery of
// it runs afresh. No begun own row is an error.
func VoidPressTx(tx *sql.Tx, pressID string, at time.Time) error {
	return settleOwnPressTx(tx, pressID, "void", "", at, "void press")
}

func settleOwnPressTx(tx *sql.Tx, pressID, state, resultJSON string, at time.Time, what string) error {
	res, err := tx.Exec(`UPDATE owner_presses SET state = ?, result_json = ?, at = ?
WHERE host = '' AND press_id = ? AND state = 'begun'`,
		state, resultJSON, at.UTC().Format(pressTimeLayout), pressID)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := requireOneRow(res, what); err != nil {
		if errors.Is(err, ErrTowerRequestExists) {
			return fmt.Errorf("%s: no begun row of press %q on this host", what, pressID)
		}
		return err
	}
	return nil
}

// PrunePressRecords deletes the rows of both hosts last written earlier
// than cutoff and returns how many it deleted. It runs under the journal's
// no-echo marker (handback_applying), set and cleared in the same write
// transaction, so the deletes are neither logged nor shipped: each host
// prunes its own copy by the same age.
func (db *DB) PrunePressRecords(ctx context.Context, cutoff time.Time) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("prune press records: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO handback_applying (id) VALUES (1)`); err != nil {
		return 0, fmt.Errorf("prune press records: set marker: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM owner_presses WHERE at < ?`, cutoff.UTC().Format(pressTimeLayout))
	if err != nil {
		return 0, fmt.Errorf("prune press records: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("prune press records: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_applying`); err != nil {
		return 0, fmt.Errorf("prune press records: clear marker: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("prune press records: %w", err)
	}
	return n, nil
}
