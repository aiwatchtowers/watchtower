package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
)

// The merge rule for a JournalOwner row (spec §6.3, plan P17 (a)): both
// hosts edit its owner state, and the change later in relay order wins. Relay
// order is the zone's change counter at the record's save (RecordSeq: one
// counter per zone, every writer's saves on it), then the row's place in its
// record; no host clock enters it, so a skewed clock never decides. A
// record replaced after a fence void keeps its first save's counter
// (orig_seq, TransportSaver.ReplaceRecord) on both hosts.
//
// handback_row_order keeps, per (table, local key), the relay order of the
// change the row last took. Its writers, each in its own write transaction
// (BEGIN IMMEDIATE, so they never interleave):
//   - Ship records this host's own change once its record is saved
//     (recordShipped), with the save's RecordSeq;
//   - Apply records each peer change it takes (laterThanKept, recordOrder).
//
// Both only ever raise the stored order (recordOrder), so the two commute: a
// race between a ship and an apply ends with the later order stored, as each
// host applies the same rule.
//
// A local change not shipped yet has no relay order: it will be saved after
// every record already in the zone, so it is later than any change the peer
// ships now, and an incoming change of the same row is skipped
// (unshippedChange); the local change ships and wins on the peer too.
//
// That holds only for a change never saved. Once Ship saved a seq, its
// changes have a relay order the peer reads, and a re-save keeps it
// (TransportSaver), yet they count as unshipped until the mark. In this
// process shipApplyMu keeps Apply out of that window; across a crash
// between the save and the mark, handback_ship_saving (written before the
// first save, deleted with the mark) makes Apply wait (shipPending,
// WaitShipPending) until the next Ship marks the seq and records its
// order, so a peer change saved after it is compared, not skipped.

// shipApplyMu keeps Ship and Apply apart: Ship holds it from its first
// save to its mark, Apply for its whole transaction. Between a save and
// the mark a local change already has a relay order the peer reads, yet
// unshippedChange still calls it unshipped; an Apply in that window would
// skip a peer change saved later and the hosts would part. One process
// (the daemon) runs both, so a process-wide lock is enough. A crash in the
// window drops the lock with the process; handback_ship_saving then keeps
// Apply waiting until the next Ship marks the seq (shipPending).
var shipApplyMu sync.Mutex

// laterThanKept reports whether an incoming change at relay order (seq,
// pos) from writer wins over the change the row last took. An equal order
// means the same record (one record per writer, seq and tag): the change
// goes to the primary (P17 (a)), so a record of the primary's own change
// echoed back never undoes a later local one on the always-on host, and the
// primary keeps its own.
func laterThanKept(ctx context.Context, tx dbtx, table, key string, seq uint64, pos int, writer, primary string) (bool, error) {
	var keptSeq int64
	var keptPos int
	err := tx.QueryRowContext(ctx, `SELECT zone_seq, pos FROM handback_row_order WHERE tbl = ? AND nkey = ?`, table, key).Scan(&keptSeq, &keptPos)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("reading the row order of %s: %w", table, err)
	}
	in, kept := [2]int64{int64(seq), int64(pos)}, [2]int64{keptSeq, int64(keptPos)}
	switch {
	case in[0] != kept[0]:
		return in[0] > kept[0], nil
	case in[1] != kept[1]:
		return in[1] > kept[1], nil
	}
	return writer == primary, nil
}

// unshippedChange reports whether this host changed the row and that change
// has not shipped yet: logged and not packed, or packed into a seq not
// marked shipped.
func unshippedChange(ctx context.Context, tx dbtx, table, key string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM handback_log l WHERE l.tbl = ?1 AND l.nkey = ?2
		AND (l.shipped_seq IS NULL OR NOT EXISTS (SELECT 1 FROM handback_batches b
			WHERE b.baseline_id = l.baseline_id AND b.seq = l.shipped_seq AND b.shipped = 1))`, table, key).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("reading the log of %s: %w", table, err)
	}
	return n > 0, nil
}

// recordOrder stores (seq, pos) as the row's relay order when it is later
// than the one kept.
func recordOrder(ctx context.Context, tx dbtx, table, key string, seq uint64, pos int) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_row_order (tbl, nkey, zone_seq, pos) VALUES (?1, ?2, ?3, ?4)
		ON CONFLICT (tbl, nkey) DO UPDATE SET zone_seq = excluded.zone_seq, pos = excluded.pos
		WHERE excluded.zone_seq > zone_seq OR (excluded.zone_seq = zone_seq AND excluded.pos > pos)`,
		table, key, int64(seq), pos); err != nil {
		return fmt.Errorf("recording the row order of %s: %w", table, err)
	}
	return nil
}

// shipPending returns the lowest of this host's own seqs that was saved
// (or its save tried) and not marked shipped, when rows hold an
// owner-state row: handback_ship_saving names it and handback_batches
// still has it unshipped (a seq Prune, a purge or a void took is not
// waited for). Zero means no wait.
func shipPending(ctx context.Context, tx dbtx, rows []Row) (uint64, error) {
	owner := false
	for _, r := range rows {
		if s, ok := Spec(r.Table); ok && s.Class == JournalOwner {
			owner = true
			break
		}
	}
	if !owner {
		return 0, nil
	}
	var seq sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MIN(s.seq) FROM handback_ship_saving s
		JOIN handback_batches b ON b.baseline_id = s.baseline_id AND b.seq = s.seq WHERE b.shipped = 0`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("reading the seqs being shipped: %w", err)
	}
	return uint64(seq.Int64), nil
}
