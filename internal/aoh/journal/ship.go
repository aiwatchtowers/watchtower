package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// RecordSaver saves one journal record in the peer zone. It returns nil
// only once the relay confirmed the save, with the zone's change counter at
// the save (the record's relay order, order.go); any error means the record
// may or may not be stored. TransportSaver seals with the peer codec.
//
// SaveRecord keeps a journal record already there (TransportSaver);
// ReplaceRecord overwrites it, for the one case where fencing beats keeping
// the copy (Ship: a fence void of a record already saved). Both return the
// record's merge order: the relay order of the first save under the name
// (a conflict's stored copy, or its orig_seq when that copy is itself a
// replacement), so every host ranks the rows alike (order.go).
type RecordSaver interface {
	SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error)
	ReplaceRecord(ctx context.Context, name string, plain []byte) (uint64, error)
}

// TransportSaver is a RecordSaver over a relay transport: it seals each
// record under the workspace key's current epoch (peer.SealRecord, the
// name bound as AAD) and saves it into the peer zone only when absent.
type TransportSaver struct {
	T    transport.Transport
	Zone string // transport.PeerZone(<workspace link>)
	Key  peer.WorkspaceKey
	// Ring opens a stored copy of this host's own record to read its
	// orig_seq (firstOrder); nil: Key alone.
	Ring peer.KeyRing
}

// oneKey is a KeyRing holding one key.
type oneKey peer.WorkspaceKey

func (k oneKey) Key(epoch uint32) (peer.WorkspaceKey, bool) {
	return peer.WorkspaceKey(k), epoch == k.Epoch
}

// firstOrder is the merge order of a record stored under name: its
// orig_seq when it is a replacement, else its own relay order. A copy
// this host cannot open (its epoch dropped from the ring, damaged) counts
// at its relay order: if it is a replacement, the hosts may rank its rows
// apart (a key rotation between two replaces of one seq; Task 17's reseed
// realigns them).
func (s TransportSaver) firstOrder(name string, st *transport.Stored) uint64 {
	ring := s.Ring
	if ring == nil {
		ring = oneKey(s.Key)
	}
	plain, err := peer.Open(ring, name, st.Envelope)
	if err != nil {
		return st.RecordSeq
	}
	var h struct {
		OrigSeq uint64 `json:"orig_seq"`
	}
	if json.Unmarshal(plain, &h) != nil || h.OrigSeq == 0 {
		return st.RecordSeq
	}
	return h.OrigSeq
}

// SaveRecord seals and saves one record and returns its relay order. The
// save expects the name absent: a record already there (an earlier Ship of
// the same seq that landed before the host closed, before the mark) is
// kept, never overwritten, and its RecordSeq returned, so every host
// orders the seq's rows alike (order.go) and a peer that applied it keeps
// what it read. That holds when the copy there differs too: Ship's
// recheck withheld rows since for privacy or Where (they stay in the
// first copy up to retention; a row that must leave the relay is the
// account purge's job, internal/aoh/purge's delete by tag; a fence void
// replaces the record instead,
// ReplaceRecord), or it is sealed under an older key epoch
// (peers keep old epochs in their key ring). A record gone past the
// relay's 30-day retention saves as new; such a resend is Task 17's
// reseed. A host closing mid-save leaves either no record (the next Ship
// saves it) or the record (the next Ship keeps it).
//
// Keep-first is for journal records (peer.JournalPrefix) only. Any other
// name (RequestResend's applied/<self>) is overwritten unconditionally:
// it carries the host's latest state, one writer per name (the name holds
// the host id), and the last save wins.
func (s TransportSaver) SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	rec, err := peer.SealRecord(s.Key, s.Zone, name, plain)
	if err != nil {
		return 0, fmt.Errorf("aoh journal: sealing %s: %w", name, err)
	}
	expect := transport.Expect{Mode: transport.ExpectAbsent}
	if !strings.HasPrefix(name, peer.JournalPrefix) {
		expect = transport.Expect{Mode: transport.ExpectNone}
	}
	o, err := s.save(ctx, name, transport.SaveItem{Record: rec, Expect: expect})
	if err != nil {
		return 0, err
	}
	if o.Saved {
		return o.RecordSeq, nil
	}
	if o.Conflict == nil {
		return 0, fmt.Errorf("aoh journal: saving %s: not saved", name)
	}
	// The stored copy is kept even when this host cannot read it (sealed
	// under an epoch gone from the ring, damaged): a peer that cannot open
	// it waits, and Task 17's reseed is the way out. A copy that replaced
	// an earlier one (a resend after a fence replace) ranks at its
	// orig_seq (firstOrder).
	return s.firstOrder(name, o.Conflict), nil
}

// ReplaceRecord seals and saves one record over whatever the relay holds
// under name and returns its merge order: absent, it is saved as new at
// its own relay order; there, it is overwritten expecting the stored
// RecordSeq (ExpectSeq), so the write lands on the copy just read, and
// carries orig_seq, the first save's relay order (firstOrder: the stored
// copy's own orig_seq when it is a replacement too), which it returns. A
// peer that applied the first copy and one that applies the replacement
// then rank the rows alike (Pull reads orig_seq as the record's order).
// orig_seq adds a few bytes; the record lost at least one row to the void,
// so it stays within the size Pack gave it. Ship uses it only for a record
// that lost rows to a fence void, or a watermark held back, after an
// earlier save (see Ship): the exceptions to keep-first. Failure: an error (the host closed, the stored
// copy changed between the two saves) leaves either copy; Ship does not
// mark the seq, and the next Ship replaces again, reading orig_seq from
// whichever copy is there.
func (s TransportSaver) ReplaceRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	rec, err := peer.SealRecord(s.Key, s.Zone, name, plain)
	if err != nil {
		return 0, fmt.Errorf("aoh journal: sealing %s: %w", name, err)
	}
	o, err := s.save(ctx, name, transport.SaveItem{Record: rec, Expect: transport.Expect{Mode: transport.ExpectAbsent}})
	if err != nil {
		return 0, err
	}
	if o.Saved {
		return o.RecordSeq, nil
	}
	if o.Conflict == nil {
		return 0, fmt.Errorf("aoh journal: replacing %s: not saved", name)
	}
	orig := s.firstOrder(name, o.Conflict)
	var r record
	if err := json.Unmarshal(plain, &r); err != nil {
		return 0, fmt.Errorf("aoh journal: replacing %s: %w", name, err)
	}
	r.OrigSeq = orig
	if plain, err = encodeJSON(r); err != nil {
		return 0, fmt.Errorf("aoh journal: replacing %s: %w", name, err)
	}
	if rec, err = peer.SealRecord(s.Key, s.Zone, name, plain); err != nil {
		return 0, fmt.Errorf("aoh journal: sealing %s: %w", name, err)
	}
	o, err = s.save(ctx, name, transport.SaveItem{Record: rec, Expect: transport.Expect{Mode: transport.ExpectSeq, Seq: o.Conflict.RecordSeq}})
	if err != nil {
		return 0, err
	}
	if !o.Saved {
		return 0, fmt.Errorf("aoh journal: replacing %s: the stored copy changed", name)
	}
	return orig, nil
}

// save sends one item and checks the answer's shape and refusal.
func (s TransportSaver) save(ctx context.Context, name string, it transport.SaveItem) (transport.Outcome, error) {
	outs, err := s.T.Save(ctx, []transport.SaveItem{it})
	if err != nil {
		return transport.Outcome{}, fmt.Errorf("aoh journal: saving %s: %w", name, err)
	}
	if len(outs) != 1 {
		return transport.Outcome{}, fmt.Errorf("aoh journal: saving %s: %d outcomes for one record", name, len(outs))
	}
	if outs[0].Refused != nil {
		return transport.Outcome{}, fmt.Errorf("aoh journal: saving %s: refused: %w", name, outs[0].Refused)
	}
	return outs[0], nil
}

// Ship saves stored seq seq, one record per tag of its Tags, each carrying
// the header and that tag's rows exactly as packed, then marks the seq
// shipped (handback_batches.shipped, handback_ship_state.shipped_seq).
//
// Each tag's rows are read from handback_batch_rows just before that tag's
// save, so a purge committed between two saves leaves the later records
// without the purged rows. Before the save Ship checks the rows again; a
// row taken out is only ever taken out, so a seq never gains a row, and a
// tag whose rows are all withheld still ships, empty, because the receiver
// waits for every tag. For a seq not shipped yet it withholds (deletes from
// the seq):
//   - a fenced row (see fenced) with the lease not held: on the always-on
//     host, when it or any unshipped change of its key was written after
//     Fence.VoidAfter, the key is void as Pack voids it (its rows in every
//     unshipped seq and all its unshipped log rows are deleted, the key is
//     counted once as 'fenced_void'), so a later Pack cannot ship its
//     post-loss state; otherwise its log rows return to the unpacked pool
//     and wait for the lease;
//   - a row whose account has no key now, or another tag (the account was
//     removed or re-keyed): its log rows return to the pool and wait;
//   - an upsert the table's Where or db.RecapNotPrivate no longer allows
//     (the row was deleted, a recording made private): its log rows stay
//     consumed; a deletion is logged on its own.
//
// A seq already shipped (a resend the receiver asked for) is final: the
// receiver may hold part of it, so the fence and the account keys do not
// apply and nothing is written. Only a purge (its rows are gone from
// handback_batch_rows) and privacy (an upsert no longer allowed is left out
// of the record, not deleted) take rows out of the resend.
//
// Row order: each saved record's JournalOwner rows record their relay order
// (the save's RecordSeq, the row's Order) in handback_row_order, so a peer
// change of the same row is taken only when later in relay order (order.go;
// Apply is the table's other writer). The meeting rows a private recording
// withdraws (withdrawable) record theirs too, only as the sign that the
// peer may hold them (privacyTriggerSQL); nothing applies them here. The first ship records it in the
// write transaction that marks the seq; a resend records it on its own
// (orders only rise). A re-save of a record already on the relay returns
// the first save's RecordSeq (TransportSaver), so the order recorded here
// is the one every peer reads. A crash before that write leaves the seq
// unmarked, and its handback_ship_saving row (written before the first
// save) makes Apply wait (WaitShipPending) until the next Ship saves the
// seq again (keeping the first relay order) and marks it. Ship holds
// shipApplyMu from its first save to the mark, so no Apply in this process
// runs in between either (order.go).
//
// Keep-first and what it leaves on the relay: a record that did land
// before a crash is kept as it is on a retry, so rows the retry's recheck
// now withholds for privacy or the table's Where (a row deleted since, a
// recording made private) stay in that first copy on the relay up to its
// retention. The peer may already have read them; that copy is what it
// had. Only the account purge (internal/aoh/purge, by the account's tag)
// removes relay records.
//
// The exceptions are a fence void and a held watermark (recheck's wait,
// holdProjections), which replace alike. When a void takes rows of a record
// that may already be on the relay (Ship's recheck on a retry, or Pack's
// void of an unshipped seq Ship has started saving), the void records it
// in handback_ship_replace, in its own write transaction, and Ship
// overwrites that record (ReplaceRecord: ExpectSeq on the stored copy)
// with the rows left. The replacement carries orig_seq, the first save's
// relay order, and that is the order recorded for those rows here and
// read by every peer (Pull), so a peer that applied the first copy and one
// that applies the replacement merge later changes alike. Fencing beats
// keeping the copy here: post-loss state must not stay on the relay for a
// peer that has not read it yet. A peer that already
// applied the voided copy keeps it; that is the inherent race the lease
// cut accepts (spec §6.1). A void landing between a save and the mark
// makes the mark refuse (voidedSinceSave), so the next Ship replaces.
//
// Failure: an error from any save or write (the host closed, the relay
// dropped the connection mid-save, a refusal) returns before the seq is
// marked, so the next Pack returns the same seq and Ship saves its records
// again under the same names; a record that did land is kept as it is,
// with its first relay order (TransportSaver), unless a void, or a
// watermark withheld waiting for the lease or a key, asked to replace it.
// A void or a held watermark taking rows out of a record this Ship saved
// stops it before its next save (staleSaved). A crash between the last save and the mark is the same
// case; so is a crash after a recheck that voided rows and before the
// save (the handback_ship_replace row stays). The receiver applies a seq
// only once every record of Tags is there.
//
// Writers: see Pack. Ship withholds only rows of its own unshipped seq and
// unpins only log rows still pinned to it, except the watermarks covering
// a row it withholds, which it takes out of every unshipped seq
// (holdProjections); a void (a fenced key changed
// after the cut-off) deletes the key's batch and log rows in every unshipped
// seq of the baseline and its unpacked log rows, never a shipped seq's. A
// purge in between wins: a batch row it took is skipped, not voided or
// counted. Prune deletes only seqs the peer applied, which Ship is not asked
// to send again.
func (w *Writer) Ship(ctx context.Context, saver RecordSaver, seq uint64) error {
	shipApplyMu.Lock()
	defer shipApplyMu.Unlock()
	b, shipped, err := w.loadHeader(ctx, seq)
	if err != nil {
		return err
	}
	dir, err := w.loadDirectory(ctx, seq)
	if err != nil {
		return err
	}
	if !shipped {
		// Before the first save: a crash from here to the mark leaves
		// the fact, and Apply merges no owner-state row until the mark.
		if _, err := w.DB.ExecContext(ctx, `INSERT OR IGNORE INTO handback_ship_saving (baseline_id, seq) VALUES (?, ?)`, w.BaselineID, int64(seq)); err != nil {
			return fmt.Errorf("aoh journal: shipping seq %d: %w", seq, err)
		}
	}
	hasProj := false
	if !shipped {
		if err := w.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM handback_batch_rows
			WHERE baseline_id = ? AND seq = ? AND tbl IN (SELECT value FROM json_each(?)))`, w.BaselineID, int64(seq), projectionTables).Scan(&hasProj); err != nil {
			return fmt.Errorf("aoh journal: shipping seq %d: %w", seq, err)
		}
	}
	if hasProj {
		// Every record of the seq is rechecked before the first save: a
		// row withheld in one record takes out the watermarks it covered
		// in every record (holdProjections), so none is saved ahead. Each
		// record is rechecked again just before its own save (privacy and
		// the lease can move while an earlier record uploads); a watermark
		// (or a voided key) that late recheck takes out of a record
		// already saved stops this Ship before its next save
		// (voidedSinceSave): the seq stays incomplete on the relay unless
		// every record already landed (a retry), so no peer applies the
		// stale record ahead of the rest, and the next Ship overwrites it
		// (its replace mark). A seq with no watermark skips this pass:
		// nothing in it can be saved ahead.
		for _, tag := range b.Tags {
			mine, err := w.loadRows(ctx, seq, tag)
			if err != nil {
				return err
			}
			if _, err := w.recheck(ctx, seq, mine); err != nil {
				return err
			}
		}
	}
	var orders []rowOrder
	savedOrds := map[string][]int{}
	for _, tag := range b.Tags {
		mine, err := w.loadRows(ctx, seq, tag)
		if err != nil {
			return err
		}
		var keep []storedRow
		if shipped {
			keep, err = w.stillAllowed(ctx, mine)
		} else {
			keep, err = w.recheck(ctx, seq, mine)
			// Not only after a recheck that withheld a row: a Pack void
			// (voidKeys) can take a saved row between two saves too.
			if err == nil && len(savedOrds) > 0 {
				err = w.staleSaved(ctx, seq, savedOrds)
			}
		}
		if err != nil {
			return err
		}
		rec := w.header(seq, b.Tags)
		rec.Epoch, rec.Host = b.Epoch, b.Host
		for _, r := range keep {
			rec.Rows = append(rec.Rows, json.RawMessage(r.raw))
		}
		if rec.Accounts, err = directory(dir, keep); err != nil {
			return fmt.Errorf("aoh journal: shipping seq %d: %w", seq, err)
		}
		plain, err := encodeJSON(rec)
		if err != nil {
			return fmt.Errorf("aoh journal: encoding seq %d: %w", seq, err)
		}
		if len(plain) > maxRecordBytes {
			return fmt.Errorf("aoh journal: seq %d: its %s record (%d bytes) does not seal (limit %d)", seq, tag, len(plain), maxRecordBytes)
		}
		replace := false
		if !shipped {
			if replace, err = w.replacePending(ctx, seq, tag); err != nil {
				return err
			}
		}
		save := saver.SaveRecord
		if replace {
			save = saver.ReplaceRecord
		}
		recSeq, err := save(ctx, peer.JournalName(w.BaselineID, b.Host, seq, tag), plain)
		if err != nil {
			return err
		}
		for _, r := range keep {
			savedOrds[tag] = append(savedOrds[tag], r.ord)
		}
		for _, r := range keep {
			if s, ok := Spec(r.table); ok && (s.Class == JournalOwner || withdrawable(r.table)) {
				orders = append(orders, rowOrder{r.table, r.nkey, recSeq, r.row.Order})
			}
		}
	}
	stage(stageShipMark)
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh journal: marking seq %d shipped: %w", seq, err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, o := range orders {
		if err := recordOrder(ctx, tx, o.table, o.key, o.seq, o.pos); err != nil {
			return fmt.Errorf("aoh journal: marking seq %d shipped: %w", seq, err)
		}
	}
	if shipped {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("aoh journal: recording the row order of seq %d: %w", seq, err)
		}
		return nil
	}
	if stale, err := w.voidedSinceSave(ctx, tx, seq, savedOrds); err != nil || stale {
		if err != nil {
			return fmt.Errorf("aoh journal: marking seq %d shipped: %w", seq, err)
		}
		return fmt.Errorf("aoh journal: seq %d: a fence void took saved rows before the mark; the next Ship replaces the record", seq)
	}
	for _, q := range []string{
		`UPDATE handback_batches SET shipped = 1 WHERE baseline_id = ? AND seq = ?`,
		`DELETE FROM handback_ship_saving WHERE baseline_id = ? AND seq = ?`,
		`DELETE FROM handback_ship_replace WHERE baseline_id = ? AND seq = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, w.BaselineID, int64(seq)); err != nil {
			return fmt.Errorf("aoh journal: marking seq %d shipped: %w", seq, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_ship_state (baseline_id, reserved_seq, shipped_seq) VALUES (?1, ?2, ?2)
		ON CONFLICT (baseline_id) DO UPDATE SET shipped_seq = MAX(shipped_seq, ?2)`, w.BaselineID, int64(seq)); err != nil {
		return fmt.Errorf("aoh journal: marking seq %d shipped: %w", seq, err)
	}
	// The watermarks it carried are now a peer's: the floor of a rewind
	// after a void (watermark.go).
	if err := markShippedWatermarks(ctx, tx, w.BaselineID, seq); err != nil {
		return fmt.Errorf("aoh journal: marking seq %d shipped: %w", seq, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh journal: marking seq %d shipped: %w", seq, err)
	}
	return nil
}

// replacePending says whether a fence void or a held watermark took rows
// of seq's tag record since a save may have put it on the relay
// (handback_ship_replace).
func (w *Writer) replacePending(ctx context.Context, seq uint64, tag string) (bool, error) {
	var n int
	if err := w.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM handback_ship_replace WHERE baseline_id = ? AND seq = ? AND tag = ?`,
		w.BaselineID, int64(seq), tag).Scan(&n); err != nil {
		return false, fmt.Errorf("aoh journal: shipping seq %d: %w", seq, err)
	}
	return n > 0, nil
}

// voidedSinceSave says, inside the mark transaction, whether a fence void
// (Pack's, between this Ship's save of a tag and the mark) took a row this
// Ship already saved: a tag with a handback_ship_replace row and a saved
// ord gone from handback_batch_rows. The mark then waits, so the fact is
// not lost with the replace row and the next Ship overwrites the record.
// A purge that took a saved row (no replace row) does not hold the mark.
func (w *Writer) voidedSinceSave(ctx context.Context, tx *sql.Tx, seq uint64, saved map[string][]int) (bool, error) {
	for tag, ords := range saved {
		oj, err := json.Marshal(ords)
		if err != nil {
			return false, err
		}
		var stale int
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM handback_ship_replace WHERE baseline_id = ?1 AND seq = ?2 AND tag = ?3)
			AND (SELECT COUNT(*) FROM handback_batch_rows WHERE baseline_id = ?1 AND seq = ?2 AND ord IN (SELECT value FROM json_each(?4))) < json_array_length(?4)`,
			w.BaselineID, int64(seq), tag, string(oj)).Scan(&stale); err != nil {
			return false, err
		}
		if stale != 0 {
			return true, nil
		}
	}
	return false, nil
}

type rowOrder struct {
	table, key string
	seq        uint64
	pos        int
}

// directory is a record's account directory: every account its rows
// reference (mapRowAccounts, a row's Owner included), as Pack stored it
// with the seq (handback_batch_directory: the key read in Pack's snapshot,
// or Gone). Ship never reads a key again: a key moved, re-verified or
// unmapped since Pack cannot wedge Ship, and rows packed under one key
// never go out under another (keep-first, like the rest of a stored seq).
// Rows only ever leave a stored seq, so every account they name is in it;
// one missing is an error (a seq stored without its directory), and Ship
// fails rather than save a record its receiver could never apply.
func directory(stored []BatchAccount, rows []storedRow) ([]BatchAccount, error) {
	byRef := make(map[BatchAccount]BatchAccount, len(stored))
	for _, a := range stored {
		byRef[BatchAccount{Source: a.Source, ID: a.ID}] = a
	}
	var out []BatchAccount
	for _, r := range rows {
		refs, err := rowAccountRefs(r.row)
		if err != nil {
			return nil, fmt.Errorf("a %s row's accounts: %w", r.table, err)
		}
		out = mergeAccounts(out, refs)
	}
	for i, a := range out {
		e, ok := byRef[a]
		if !ok || (e.Key == "" && !e.Gone) {
			return nil, fmt.Errorf("account %s/%d of its rows is not in the seq's stored directory", a.Source, a.ID)
		}
		out[i] = e
	}
	return out, nil
}

// stillAllowed returns the rows of a shipped seq's record that privacy
// still lets go out; it writes nothing.
func (w *Writer) stillAllowed(ctx context.Context, rows []storedRow) ([]storedRow, error) {
	var keep []storedRow
	for _, r := range rows {
		if r.row.Op == "upsert" {
			ok, err := w.allowed(ctx, r)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
		}
		keep = append(keep, r)
	}
	return keep, nil
}

// recheck returns the rows of one record of an unshipped seq that may still
// go out and takes the others out of the seq (see Ship), in one short write
// transaction.
func (w *Writer) recheck(ctx context.Context, seq uint64, rows []storedRow) ([]storedRow, error) {
	held := w.Fence.HeldNow()
	cut := w.voidAfter(held)
	type out struct {
		r    storedRow
		logs string // "void", "wait" or "" (consumed)
	}
	var keep []storedRow
	var gone []out
	for _, r := range rows {
		switch {
		case r.fenced && !held:
			if cut != "" && r.writtenAt > cut {
				gone = append(gone, out{r, "void"})
			} else {
				gone = append(gone, out{r, "wait"})
			}
			continue
		case r.acctID.Valid && r.acctSrc != "":
			t, ok, err := w.Keys.Tag(ctx, w.DB, r.acctSrc, r.acctID.Int64)
			if errors.Is(err, ErrAccountKeyGone) {
				// The row's account went here since Pack: withheld; the
				// next Pack drops its log rows (tagGroup).
				gone = append(gone, out{r, "wait"})
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("aoh journal: rechecking seq %d: %w", seq, err)
			}
			if !ok || t != r.tag {
				gone = append(gone, out{r, "wait"})
				continue
			}
		}
		if r.row.Op == "upsert" {
			ok, err := w.allowed(ctx, r)
			if err != nil {
				return nil, err
			}
			if !ok {
				gone = append(gone, out{r, ""})
				continue
			}
		}
		keep = append(keep, r)
	}
	if len(gone) == 0 {
		return keep, nil
	}
	stage(stageRecheckWrite)
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: withholding rows of seq %d: %w", seq, err)
	}
	defer func() { _ = tx.Rollback() }()
	// A later change of a waiting fenced key, unpacked or in another
	// unshipped seq, voids it: unpinned to wait, it would ship post-loss.
	// One query for the record's keys, inside the write transaction.
	var waiting [][2]string
	for _, g := range gone {
		if g.logs == "wait" && g.r.fenced && cut != "" {
			waiting = append(waiting, [2]string{g.r.table, g.r.nkey})
		}
	}
	late, err := lateKeys(ctx, tx, w.BaselineID, cut, waiting)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: withholding rows of seq %d: %w", seq, err)
	}
	counts := map[string]int{}
	var first int64 // the first log row withheld to wait, of a row a watermark waits on
	for _, g := range gone {
		if g.logs == "wait" && g.r.fenced && late[[2]string{g.r.table, g.r.nkey}] {
			g.logs = "void"
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM handback_batch_rows WHERE baseline_id = ? AND seq = ? AND ord = ?`,
			w.BaselineID, int64(seq), g.r.ord)
		if err != nil {
			return nil, fmt.Errorf("aoh journal: withholding rows of seq %d: %w", seq, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // a purge took the row and its log rows since the read
		}
		pinned := `baseline_id = ?2 AND shipped_seq = ?3 AND id IN (SELECT value FROM json_each(?1))`
		switch g.logs {
		case "void":
			// This record may be on the relay already (an earlier Ship
			// saved it and crashed before the mark): it is overwritten,
			// not kept (handback_ship_replace, in this transaction, so a
			// crash before the save keeps the need).
			if _, err = tx.ExecContext(ctx, markReplace+` AND s.seq = ?2`, w.BaselineID, int64(seq), g.r.tag); err != nil {
				break
			}
			err = voidKey(ctx, tx, w.BaselineID, g.r.table, g.r.nkey, cut, g.r.acctID, g.r.acctSrc)
		case "wait":
			_, err = tx.ExecContext(ctx, `UPDATE handback_log SET shipped_seq = NULL, baseline_id = '' WHERE `+pinned, g.r.logIDs, w.BaselineID, int64(seq))
			if _, proj := ProjectionFor(g.r.table); err == nil && proj {
				// A watermark held back may already sit on the relay in
				// a record an earlier attempt saved; keep-first would keep
				// it there, and the seq would then carry the cursor
				// without the rows withheld with it. Overwrite that copy,
				// as a void does.
				_, err = tx.ExecContext(ctx, markReplace+` AND s.seq = ?2`, w.BaselineID, int64(seq), g.r.tag)
			} else if m := minLogID(g.r.logIDs); err == nil && m > 0 && (first == 0 || m < first) {
				first = m
			}
		}
		if err != nil {
			return nil, fmt.Errorf("aoh journal: withholding rows of seq %d: %w", seq, err)
		}
		counts[g.logs]++
	}
	if first > 0 {
		heldOrds, err := holdProjections(ctx, tx, w.BaselineID, first)
		if err != nil {
			return nil, fmt.Errorf("aoh journal: withholding rows of seq %d: %w", seq, err)
		}
		if n := len(heldOrds); n > 0 {
			log.Printf("aoh journal: seq %d withheld watermarks of %d seqs with the rows they cover", seq, n)
		}
		// A watermark of this very record leaves the record it would
		// have gone out in, not only the stored seq.
		if mine := heldOrds[int64(seq)]; len(mine) > 0 {
			keep = slices.DeleteFunc(keep, func(r storedRow) bool { return slices.Contains(mine, r.ord) })
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("aoh journal: withholding rows of seq %d: %w", seq, err)
	}
	log.Printf("aoh journal: seq %d withheld %d rows (void after a lost lease), %d (waiting for the lease or an account key), %d (no longer allowed)",
		seq, counts["void"], counts["wait"], counts[""])
	return keep, nil
}

// allowed says whether a stored upsert's row still exists and may ship.
func (w *Writer) allowed(ctx context.Context, r storedRow) (bool, error) {
	spec, ok := Spec(r.table)
	if !ok {
		return false, nil
	}
	cond := allowedExpr(r.table, spec)
	if cond == "1" {
		return true, nil // the upsert carries the row; a deletion since ships on its own
	}
	var ok2 bool
	err := w.DB.QueryRowContext(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s LIMIT 1", cond, quoteIdent(r.table), keyMatch(spec)), r.nkey).Scan(&ok2)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("aoh journal: checking a %s row: %w", r.table, err)
	}
	return ok2, nil
}

// minLogID is the smallest id of a stored row's log_ids JSON list; 0 if
// none can be read.
func minLogID(logIDs string) int64 {
	var ids []int64
	if json.Unmarshal([]byte(logIDs), &ids) != nil || len(ids) == 0 {
		return 0
	}
	return slices.Min(ids)
}

// holdProjections withholds, in recheck's write transaction, every
// watermark stored in an unshipped seq of the baseline whose latest log
// row comes after first, the first log row recheck just withheld to wait
// (#3121: Pack placed the watermark once the row was packed; the row is
// unpacked again, so the watermark must not ship ahead of it). Its batch
// row goes, its log rows are unpinned for a later Pack, which places it
// again once the row is packed (placeProjections), and a record of it
// that may be on the relay already (an earlier Ship saved it and crashed
// before the mark) is overwritten (markReplace), as a void does.
//
// Writers: Ship (this, under shipApplyMu, in one transaction with the
// withholding, so a crash keeps both or neither), Pack (adds seqs, never
// rows to a stored one; its void deletes rows of unshipped seqs: a batch
// row gone is skipped here), a purge (deletes rows; it wins: a row it
// took is not found). It returns the ords it withheld by seq.
func holdProjections(ctx context.Context, tx *sql.Tx, baselineID string, first int64) (map[int64][]int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq, ord, acct_tag, log_ids FROM handback_batch_rows
		WHERE `+unshippedSeq+` AND tbl IN (SELECT value FROM json_each(?1))
		  AND (SELECT MAX(value) FROM json_each(log_ids)) > ?2`, projectionTables, first, baselineID)
	if err != nil {
		return nil, err
	}
	// Read to the end before the writes below; Next's last call closes
	// rows, the defer covers the error path.
	defer rows.Close()
	type held struct {
		seq       int64
		ord       int
		tag, logs string
	}
	var hs []held
	for rows.Next() {
		var h held
		if err := rows.Scan(&h.seq, &h.ord, &h.tag, &h.logs); err != nil {
			return nil, err
		}
		hs = append(hs, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := map[int64][]int{}
	for _, h := range hs {
		out[h.seq] = append(out[h.seq], h.ord)
		if _, err := tx.ExecContext(ctx, markReplace+` AND s.seq = ?2`, baselineID, h.seq, h.tag); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM handback_batch_rows WHERE baseline_id = ? AND seq = ? AND ord = ?`, baselineID, h.seq, h.ord); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE handback_log SET shipped_seq = NULL, baseline_id = ''
			WHERE baseline_id = ?2 AND shipped_seq = ?3 AND id IN (SELECT value FROM json_each(?1))`, h.logs, baselineID, h.seq); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// staleSaved fails when a record this Ship already saved lost rows since
// (a late recheck withheld a watermark it held: holdProjections, or voided
// a key one of its rows carried: voidKey), before another record of the
// seq is saved: a seq left incomplete on the relay is not applied, and the
// next Ship replaces the stale record first.
func (w *Writer) staleSaved(ctx context.Context, seq uint64, saved map[string][]int) error {
	tx, err := w.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("aoh journal: shipping seq %d: %w", seq, err)
	}
	defer func() { _ = tx.Rollback() }()
	stale, err := w.voidedSinceSave(ctx, tx, seq, saved)
	if err != nil {
		return fmt.Errorf("aoh journal: shipping seq %d: %w", seq, err)
	}
	if stale {
		return fmt.Errorf("aoh journal: seq %d: a saved record lost a watermark to a late recheck; the next Ship replaces it", seq)
	}
	return nil
}
