package state

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// relay_processed phases (the exactly-once ledger, Swift RelayPhase).
const (
	PhaseBegun = "begun"
	PhaseDone  = "done"
)

// ErrClaimed is Begin's answer for a record the ledger already holds: only
// the caller whose insert created the row may apply it.
var ErrClaimed = errors.New("hub: relay record already in the ledger")

// Begin claims record as begun, committed with the caller's transaction
// before a non-idempotent kind writes anything. A record already begun or
// done returns ErrClaimed, so two passes never both apply it; a begun row
// with no done at a later pass means the hub stopped mid-apply.
func Begin(tx *sql.Tx, record string, at time.Time) error {
	res, err := tx.Exec(`INSERT INTO relay_processed (record_name, phase, outcome, updated_at)
		VALUES (?, 'begun', NULL, ?) ON CONFLICT(record_name) DO NOTHING`, record, toReal(at))
	if err != nil {
		return fmt.Errorf("claiming a relay record: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("claiming a relay record: %w", err)
	} else if n == 0 {
		return ErrClaimed
	}
	return nil
}

// KeepBegunEcho stores echo as the answer a begun record gets when the hub
// stops before it is done. A record already done, or not in the ledger,
// stays as it is.
func KeepBegunEcho(tx *sql.Tx, record string, echo []byte) error {
	if _, err := tx.Exec(`UPDATE relay_processed SET echo = ? WHERE record_name = ? AND phase = 'begun'`, echo, record); err != nil {
		return fmt.Errorf("keeping a begun relay record's answer: %w", err)
	}
	return nil
}

// MarkDone records record as done with its outcome, the echo it was
// answered with (nil for none) and, when the echo went out, the mailbox seq
// it was written at. It applies with or without a begun row (idempotent
// kinds are marked done directly).
func MarkDone(tx *sql.Tx, record, outcome string, echo []byte, doneSeq *uint64, at time.Time) error {
	var seq any
	if doneSeq != nil {
		v, err := u64(*doneSeq)
		if err != nil {
			return err
		}
		seq = v
	}
	if _, err := tx.Exec(`INSERT INTO relay_processed (record_name, phase, outcome, updated_at, echo, done_seq)
		VALUES (?, 'done', ?, ?, ?, ?)
		ON CONFLICT(record_name) DO UPDATE SET phase = 'done', outcome = excluded.outcome,
			updated_at = excluded.updated_at, echo = excluded.echo, done_seq = excluded.done_seq`,
		record, outcome, toReal(at), echo, seq); err != nil {
		return fmt.Errorf("marking a relay record done: %w", err)
	}
	return nil
}

// MarkSkippedIfAbsent records a passed-over record as done with outcome and
// its stored echo, leaving a row that already exists as it is: a record the
// hub began or decided keeps its own answer. PruneLedger clears it with the
// rest.
func MarkSkippedIfAbsent(tx *sql.Tx, record, outcome string, echo []byte, at time.Time) error {
	if _, err := tx.Exec(`INSERT OR IGNORE INTO relay_processed (record_name, phase, outcome, updated_at, echo)
		VALUES (?, 'done', ?, ?, ?)`, record, outcome, toReal(at), echo); err != nil {
		return fmt.Errorf("marking a skipped relay record: %w", err)
	}
	return nil
}

// PruneLedger removes done rows last updated before cutoff and reports how
// many went (relay hygiene). Begun rows stay: they answer outcome_unknown.
func (s *Store) PruneLedger(cutoff time.Time) (int64, error) {
	var n int64
	err := s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM relay_processed WHERE phase = 'done' AND updated_at < ?`, toReal(cutoff))
		if err != nil {
			return fmt.Errorf("pruning the relay ledger: %w", err)
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

// Phase is where record stands: "" (unknown), PhaseBegun or PhaseDone, with
// a done record's outcome and stored echo, or a begun one's kept answer
// (KeepBegunEcho).
func (s *Store) Phase(record string) (phase, outcome string, echo []byte, err error) {
	return phaseOf(s.db.QueryRow, record)
}

// PhaseTx is Phase inside the caller's transaction (a decision that must
// see the ledger it writes over).
func PhaseTx(tx *sql.Tx, record string) (phase, outcome string, echo []byte, err error) {
	return phaseOf(tx.QueryRow, record)
}

func phaseOf(queryRow func(string, ...any) *sql.Row, record string) (phase, outcome string, echo []byte, err error) {
	var o sql.NullString
	err = queryRow(`SELECT phase, outcome, echo FROM relay_processed WHERE record_name = ?`, record).
		Scan(&phase, &o, &echo)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, nil
	}
	if err != nil {
		return "", "", nil, fmt.Errorf("reading the relay ledger: %w", err)
	}
	return phase, o.String, echo, nil
}

// RecordSeen writes the rollback mark for a record (relay_seen: the newest
// epoch/seq seen under its wire name from sender) inside the caller's
// transaction, the one that commits the first decision about the record.
// It never lowers a stored mark (the Swift hub's recordRelaySeen). sender is
// stored uppercase.
func RecordSeen(tx *sql.Tx, wire, sender string, epoch uint32, seq uint64) error {
	v, err := u64(seq)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO relay_seen (wire_name, sender_id, epoch, seq, at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(wire_name, sender_id) DO UPDATE SET epoch = excluded.epoch, seq = excluded.seq, at = excluded.at
		WHERE excluded.epoch > relay_seen.epoch OR (excluded.epoch = relay_seen.epoch AND excluded.seq > relay_seen.seq)`,
		wire, deviceKey(sender), int64(epoch), v, toReal(time.Now())); err != nil {
		return fmt.Errorf("writing the rollback mark: %w", err)
	}
	return nil
}

// RelaySeen reads the rollback mark for (wire, sender); ok is false when none
// was recorded.
func (s *Store) RelaySeen(wire, sender string) (epoch uint32, seq uint64, ok bool, err error) {
	return relaySeen(s.db.QueryRow(`SELECT epoch, seq FROM relay_seen WHERE wire_name = ? AND sender_id = ? COLLATE NOCASE`,
		wire, sender))
}

// RelaySeenTx is RelaySeen in the caller's transaction.
func RelaySeenTx(tx *sql.Tx, wire, sender string) (epoch uint32, seq uint64, ok bool, err error) {
	return relaySeen(tx.QueryRow(`SELECT epoch, seq FROM relay_seen WHERE wire_name = ? AND sender_id = ? COLLATE NOCASE`,
		wire, sender))
}

func relaySeen(row *sql.Row) (epoch uint32, seq uint64, ok bool, err error) {
	var e, q int64
	err = row.Scan(&e, &q)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, fmt.Errorf("reading the rollback mark: %w", err)
	}
	if e < 0 || e > math.MaxUint32 || q < 0 {
		return 0, 0, false, errors.New("rollback mark out of range")
	}
	return uint32(e), uint64(q), true, nil
}
