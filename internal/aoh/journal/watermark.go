package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
)

// The sticky watermark void (#3122, AOH-04, owner ask #2682). A fence void
// takes a key's unshipped changes, the data rows a sync wrote after the
// cut-off as well as the account's (or the workspace's) watermarks that
// cover them. The host's own watermark is past that window, so the next
// change of the row, shipped under a regained lease, would carry it to the
// peer, whose ProjectCursors takes the larger value: the peer would skip a
// window nobody shipped. So a void of a projection key is sticky
// (handback_watermarks.voided_at): Pack ships nothing of the key while it
// is set, with or without the lease, and the host runner, holding the
// lease again with its gate still shut, rewinds the key's watermarks to
// the furthest value a peer has (safe) and clears it
// (RewindVoidedWatermarks). The host's next sync then processes the window
// itself, and its rows and the watermark covering them ship as any other.
//
// safe is merged in ProjectCursors' order from every projection row this
// host shipped (markShippedWatermarks, in Ship's mark) and every one it
// applied (ProjectCursors). No safe value: the column goes back to its
// empty value, and the host syncs that account from the start.
//
// Writers of handback_watermarks: Pack's and Ship's void (voided_at, only
// on the always-on host without the lease: the first cut-off stays until
// the rewind); Ship's mark and ProjectCursors (safe); the rewind (clears
// voided_at, inside one write transaction with the watermark writes); the
// account purge (an account's rows). Each writes in its own write
// transaction, so they serialise; a void landing after a rewind marks the
// key again and the next rewind takes it. Writers of the watermark columns
// the rewind lowers: the gated phases (the runner rewinds only with its
// gate shut and no phase of the lost hold still open, so none runs), the
// primary's ungated writers (not this host's role) and ProjectCursors in
// an apply (it only raises, to a value a peer has).
//
// Failure: the void, the mark and the rewind are each one transaction, so
// a crash leaves the key marked (the next rewind takes it) or rewound and
// clear. A host that never holds the lease again keeps the key marked and
// ships nothing of it; the peer keeps its own watermark and syncs the
// window itself.
//
// The per-row sync cursors (cursorColumns, #3135) ride the same mark; their
// safe is the peer's copy, kept by Ship's mark and by Apply
// (recordAppliedCursor), and their rewind is rewindCursor. With a seed
// stored, the rewind logs each rewound key whose row still exists once
// more (#3136, relogKey).

// cursorColumns (#3135) are the per-row sync cursors of Journal tables:
// for each, the columns that say how far the host's sync got. The row
// travels whole, so the same hole as a projection's opens: the voided
// data of a window, then the row's next change under a regained lease
// ships a cursor past it, and the peer, which takes the row as shipped,
// skips the window. A void of such a key is sticky too; its safe is the
// peer's copy of these columns (the last row this host shipped or applied:
// the row travels as a whole, so the latest copy is the one the peer
// holds, not the largest); no copy (or '{}' under a mark) when the peer
// holds no row. The rewind puts
// the copy back (rewindCursor), so the host's next sync covers the window
// from where the peer stands.
//
// Left out, each with a test that the hole is absent
// (cursor_void_test.go): jira_changelog_sync, whose writer rewrites the
// issue's whole changelog with the cursor in one transaction, so any later
// shipped cursor ships every changelog row with it; history_backfill_daily,
// insert-once (ON CONFLICT DO NOTHING): a receipt is never logged again.
var cursorColumns = map[string][]string{
	"sync_state":                  {"last_synced_ts", "oldest_synced_ts", "is_initial_sync_complete", "cursor"},
	"jira_sync_state":             {"last_synced_at"},
	"linear_sync_state":           {"watermark"},
	"history_backfill":            {"reached_ts"},
	"history_backfill_considered": {"reached_ts"},
	"ideas_extraction_windows":    {"from_value", "to_value", "reached_value", "complete"},
}

// stickyTable says whether a void of table's keys is sticky: a projection
// or a cursor table.
func stickyTable(table string) bool {
	if _, ok := ProjectionFor(table); ok {
		return true
	}
	_, ok := cursorColumns[table]
	return ok
}

// watermarkTables is the JSON list of the sticky tables: the projection
// tables and the cursor tables.
var watermarkTables = func() string {
	var names []string
	for _, p := range Projections {
		names = append(names, p.Table)
	}
	names = append(names, slices.Sorted(maps.Keys(cursorColumns))...)
	b, _ := json.Marshal(names)
	return string(b)
}()

// voidedWatermarkKey is a SQL condition: handback_log row l's key is a
// sticky key under a void (Pack leaves its log rows unpacked).
const voidedWatermarkKey = `EXISTS (SELECT 1 FROM handback_watermarks v WHERE v.tbl = l.tbl AND v.nkey = l.nkey AND v.voided_at != '')`

// markWatermarkVoid marks table's key nkey void at cut when it is a
// projection or a cursor key (a first mark's cut stays).
func markWatermarkVoid(ctx context.Context, tx dbtx, table, nkey, cut string, acctID sql.NullInt64, acctSrc string) error {
	if !stickyTable(table) {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO handback_watermarks (tbl, nkey, account_id, account_source, voided_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (tbl, nkey) DO UPDATE SET voided_at = CASE WHEN voided_at = '' THEN excluded.voided_at ELSE voided_at END`,
		table, nkey, acctID, acctSrc, cut)
	return err
}

// markShippedWatermarks merges the projection rows of seq, as they ship,
// into safe, and keeps each cursor row's copy (Ship's mark, in its
// transaction).
func markShippedWatermarks(ctx context.Context, tx dbtx, baselineID string, seq uint64) error {
	all, err := shippedWatermarks(ctx, tx, baselineID, seq)
	if err != nil {
		return err
	}
	for _, s := range all {
		var err error
		if s.op == opProject {
			err = mergeSafe(ctx, tx, s.tbl, s.nkey, s.acct, s.src, s.cols, false)
		} else {
			err = setCursorCopy(ctx, tx, s.tbl, s.nkey, s.acct, s.src, s.cols)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// shippedRow is a projection or cursor row of a seq as it ships.
type shippedRow struct {
	tbl, nkey, src, op string
	acct               sql.NullInt64
	cols               map[string]any
}

func shippedWatermarks(ctx context.Context, tx dbtx, baselineID string, seq uint64) ([]shippedRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT tbl, nkey, account_id, account_source, row FROM handback_batch_rows
		WHERE baseline_id = ? AND seq = ? AND tbl IN (SELECT value FROM json_each(?)) ORDER BY ord`, baselineID, int64(seq), watermarkTables)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []shippedRow
	for rows.Next() {
		var s shippedRow
		var raw string
		if err := rows.Scan(&s.tbl, &s.nkey, &s.acct, &s.src, &raw); err != nil {
			return nil, err
		}
		var r Row
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&r); err != nil {
			return nil, fmt.Errorf("decoding a packed %s row: %w", s.tbl, err)
		}
		_, cursor := cursorColumns[s.tbl]
		switch {
		case r.Op == opProject:
		case cursor && r.Op == "upsert":
		case cursor && r.Op == "delete":
			r.Cols = nil // the peer holds no row
		default:
			continue
		}
		s.op, s.cols = r.Op, r.Cols
		all = append(all, s)
	}
	return all, rows.Err()
}

// setCursorCopy stores the peer's copy of a cursor key: its cursor columns
// from cols. The latest copy wins. nil cols (a delete): the peer holds no
// row, which a missing copy says too, so the copy goes (a key under a
// sticky void keeps its mark, with no copy).
func setCursorCopy(ctx context.Context, tx dbtx, table, nkey string, acctID sql.NullInt64, acctSrc string, cols map[string]any) error {
	if cols == nil {
		return dropCursorCopy(ctx, tx, table, nkey)
	}
	copied := map[string]any{}
	for _, c := range cursorColumns[table] {
		if v, ok := cols[c]; ok {
			copied[c] = v
		}
	}
	raw, err := json.Marshal(copied)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO handback_watermarks (tbl, nkey, account_id, account_source, safe) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (tbl, nkey) DO UPDATE SET safe = excluded.safe, account_id = excluded.account_id, account_source = excluded.account_source`,
		table, nkey, acctID, acctSrc, string(raw))
	return err
}

// dropCursorCopy forgets the peer's copy of a cursor key: the row goes,
// or, under a sticky void, its mark stays with no copy.
func dropCursorCopy(ctx context.Context, tx dbtx, table, nkey string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_watermarks WHERE tbl = ? AND nkey = ? AND voided_at = ''`, table, nkey); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE handback_watermarks SET safe = '{}' WHERE tbl = ? AND nkey = ?`, table, nkey)
	return err
}

// recordAppliedCursor keeps the copy of a cursor row this host is applying
// from its peer (Apply, in its transaction): the row as it lands, the
// local key (key, the shipped key in local form) read back through the
// trigger's own key and account expressions so it matches the key the
// host logs. Called after an upsert, and before a delete with deleted set
// (the row is read before it goes). An upsert with no local row (skipped)
// keeps nothing; a delete with none clears a copy still kept.
func recordAppliedCursor(ctx context.Context, tx dbtx, table string, spec TableSpec, key string, cols map[string]any, deleted bool) error {
	if _, ok := cursorColumns[table]; !ok {
		return nil
	}
	q := quoteIdent(table)
	acctID, acctSrc := accountExprs(spec, q)
	var nkey, src string
	var acct sql.NullInt64
	err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT %s, %s, COALESCE(%s, '') FROM %s WHERE %s LIMIT 1",
		nkeyExpr(spec, q), acctID, acctSrc, q, keyMatch(spec)), key).Scan(&nkey, &acct, &src)
	if errors.Is(err, sql.ErrNoRows) {
		if !deleted {
			return nil
		}
		// A delete of a row this host no longer holds: the peer holds
		// none either, so no copy of it stays to be restored. key is the
		// shipped key in local form, the same JSON the trigger logs.
		var norm string
		if err := tx.QueryRowContext(ctx, `SELECT json(?)`, key).Scan(&norm); err != nil {
			return err
		}
		return dropCursorCopy(ctx, tx, table, norm)
	}
	if err != nil {
		return fmt.Errorf("aoh journal: keeping the peer's %s cursor: %w", table, err)
	}
	if deleted {
		cols = nil
	}
	return setCursorCopy(ctx, tx, table, nkey, acct, src, cols)
}

// projectionKey is the logged key of a projection row: json_array(id), or
// '[]' for the workspace row (projectionTriggerSQL, SeedLog).
func projectionKey(table string, id int64) string {
	if table == "workspace" {
		return "[]"
	}
	return fmt.Sprintf("[%d]", id)
}

// mergeSafe merges cols, a projection row's watermarks, into the key's
// safe values, in ProjectCursors' order: an empty value changes nothing,
// first_cycle_at keeps the earlier stamp, email_accounts' last_uid and
// uidvalidity move as a pair (the same uidvalidity takes the larger
// last_uid; another one replaces the pair only when none is safe yet, as
// the peer's ProjectCursors takes another only over its own 0 — except a
// row fromPeer, applied here: it is the pair the peer holds, a reset of its
// mailbox included), every other column keeps the
// larger value (SQLite's order: numbers below text).
func mergeSafe(ctx context.Context, tx dbtx, table, nkey string, acctID sql.NullInt64, acctSrc string, cols map[string]any, fromPeer bool) error {
	p, ok := ProjectionFor(table)
	if !ok {
		return nil
	}
	safe, err := loadSafe(ctx, tx, table, nkey)
	if err != nil {
		return err
	}
	changed := false
	for _, c := range p.Columns {
		if table == "email_accounts" && (c == "last_uid" || c == "uidvalidity") {
			continue
		}
		v, err := sqlArg(cols[c])
		if err != nil {
			return fmt.Errorf("%s.%s: %w", table, c, err)
		}
		if emptyWatermark(v) {
			continue
		}
		old, has := safe[c]
		if !has || (c == "first_cycle_at" && watermarkLess(v, old)) || (c != "first_cycle_at" && watermarkLess(old, v)) {
			safe[c] = v
			changed = true
		}
	}
	if table == "email_accounts" {
		uv, err := sqlArg(cols["uidvalidity"])
		if err != nil {
			return err
		}
		lu, err := sqlArg(cols["last_uid"])
		if err != nil {
			return err
		}
		if !emptyWatermark(uv) && !emptyWatermark(lu) {
			oldUV, hasUV := safe["uidvalidity"]
			oldLU, hasLU := safe["last_uid"]
			switch {
			case !hasUV || !hasLU || emptyWatermark(oldUV) || (fromPeer && !watermarkEqual(oldUV, uv)):
				safe["uidvalidity"], safe["last_uid"] = uv, lu
				changed = true
			case !watermarkEqual(oldUV, uv):
				// The peer keeps its own non-zero uidvalidity.
			case watermarkLess(oldLU, lu):
				safe["last_uid"] = lu
				changed = true
			}
		}
	}
	if !changed {
		return nil
	}
	b, err := json.Marshal(safe)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO handback_watermarks (tbl, nkey, account_id, account_source, safe) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (tbl, nkey) DO UPDATE SET safe = excluded.safe`, table, nkey, acctID, acctSrc, string(b))
	return err
}

// loadSafe reads a key's safe values (empty: none yet).
func loadSafe(ctx context.Context, tx dbtx, table, nkey string) (map[string]any, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT safe FROM handback_watermarks WHERE tbl = ? AND nkey = ?`, table, nkey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("decoding the safe watermarks of %s %s: %w", table, nkey, err)
	}
	out := make(map[string]any, len(m))
	for c, v := range m {
		a, err := sqlArg(v)
		if err != nil {
			return nil, err
		}
		out[c] = a
	}
	return out, nil
}

// watermarkLess orders two watermark values as SQLite does: numbers by
// value, below text; text by bytes.
func watermarkLess(a, b any) bool {
	af, aNum := watermarkNumber(a)
	bf, bNum := watermarkNumber(b)
	switch {
	case aNum && bNum:
		return af < bf
	case aNum != bNum:
		return aNum
	}
	as, _ := a.(string)
	bs, _ := b.(string)
	return as < bs
}

func watermarkEqual(a, b any) bool { return !watermarkLess(a, b) && !watermarkLess(b, a) }

func watermarkNumber(v any) (float64, bool) {
	switch t := v.(type) {
	case int64:
		return float64(t), true
	case float64:
		return t, true
	}
	return 0, false
}

// HasVoidedWatermarks says whether a projection or sync-cursor key is
// under a sticky void:
// the host runner owes a rewind before its gate opens.
func HasVoidedWatermarks(ctx context.Context, db *sql.DB) (bool, error) {
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM handback_watermarks WHERE voided_at != '')`).Scan(&ok); err != nil {
		return false, fmt.Errorf("aoh journal: reading the voided watermarks: %w", err)
	}
	return ok, nil
}

// RewindVoidedWatermarks rewinds every key under a sticky void and clears
// the void, in one write transaction, returning the keys rewound. A
// sync-cursor key goes back to the peer's copy of it, raised or lowered,
// or its row goes with no copy (rewindCursor; #3135). A projection key's
// watermarks are lowered to its safe values, never raised: a
// column already at or below its safe value (a reset since) stays; one with
// no safe value goes to its empty value (an empty string, or 0 for a number);
// first_cycle_at goes empty only with no safe value; email last_uid and
// uidvalidity: under the safe uidvalidity last_uid goes to the smaller
// one; under another last_uid goes to 0 and uidvalidity stays (no safe
// UID is known under it; an old uidvalidity is never put back); with no
// safe pair both go to 0. The
// rewind is not journalled (handback_applying): the peer never had the
// voided value, and the lowered one is below what it has.
//
// The host runner calls it holding the lease with its gate shut (after the
// void pass), so no gated phase writes the same columns meanwhile; see the
// Writers note above.
func RewindVoidedWatermarks(ctx context.Context, db *sql.DB) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("aoh journal: rewinding watermarks: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	n, err := rewindVoided(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("aoh journal: rewinding watermarks: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("aoh journal: rewinding watermarks: %w", err)
	}
	if n > 0 {
		log.Printf("aoh journal: rewound %d keys a fence void took (#3122, #3135)", n)
	}
	return n, nil
}

func rewindVoided(ctx context.Context, tx *sql.Tx) (int, error) {
	keys, err := voidedKeys(ctx, tx)
	if err != nil {
		return 0, err
	}
	if len(keys) == 0 {
		return 0, nil
	}
	seeding, err := seedStored(ctx, tx)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO handback_applying (id) VALUES (1)`); err != nil {
		return 0, err
	}
	for _, k := range keys {
		if err := rewindKey(ctx, tx, k[0], k[1]); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE handback_watermarks SET voided_at = '' WHERE tbl = ? AND nkey = ?`, k[0], k[1]); err != nil {
			return 0, err
		}
		// Its log rows left unpacked under the mark carry the state before
		// the rewind: they would ship the rewound watermark at their old
		// place in the log, ahead of the rows the host's recovery sync
		// writes. The recovery's own change logs the key again.
		if _, err := tx.ExecContext(ctx, `DELETE FROM handback_log WHERE tbl = ? AND nkey = ? AND shipped_seq IS NULL`, k[0], k[1]); err != nil {
			return 0, err
		}
		// A stored seed (#3136) lost the key's seed row: the void or the
		// line above deleted it, and the asker would get the key only
		// when the recovery sync moves it. One new log row ships the
		// rewound row after the seed's rows, as an ordinary change (past
		// the seed's End when it is logged after FinishSeed; the asker
		// applies it in its seq like any later change). A key whose row
		// is gone after the rewind is not logged: its delete is this
		// host's own (a voided delete, or the reset of a cursor with no
		// copy) and must not reach the peer.
		if seeding {
			has, err := rowExists(ctx, tx, k[0], k[1])
			if err != nil {
				return 0, err
			}
			if has {
				if err := relogKey(ctx, tx, k[0], k[1]); err != nil {
					return 0, err
				}
			}
		}
		// A cursor key with no copy keeps no row once its mark is gone.
		if cursorColumns[k[0]] != nil {
			if _, err := tx.ExecContext(ctx, `DELETE FROM handback_watermarks WHERE tbl = ? AND nkey = ? AND safe = '{}'`, k[0], k[1]); err != nil {
				return 0, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_applying`); err != nil {
		return 0, err
	}
	return len(keys), nil
}

// voidedKeys lists the (table, key) pairs under a sticky void.
func voidedKeys(ctx context.Context, tx *sql.Tx) ([][2]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT tbl, nkey FROM handback_watermarks WHERE voided_at != '' ORDER BY tbl, nkey`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys [][2]string
	for rows.Next() {
		var k [2]string
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// seedStored says whether this host holds a stored seed for an asker
// (SeedLog's marker, until ClearSeed).
func seedStored(ctx context.Context, tx *sql.Tx) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM handback_applied WHERE writer_host = ?)`, markSeed).Scan(&ok)
	return ok, err
}

// relogKey logs table's key nkey once more, under its account as the
// watermark row holds it: Pack reads the row as it then stands. Called
// only for a row that exists.
func relogKey(ctx context.Context, tx *sql.Tx, table, nkey string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO handback_log (tbl, op, nkey, account_id, account_source)
		SELECT tbl, 'upsert', nkey, account_id, account_source FROM handback_watermarks WHERE tbl = ? AND nkey = ?`, table, nkey)
	return err
}

// rowExists says whether table holds the row of logged key nkey.
// A projection row is matched as rewindKey matches it (by id, the
// workspace row whole), a cursor row by its natural key.
func rowExists(ctx context.Context, tx *sql.Tx, table, nkey string) (bool, error) {
	where := "id = json_extract(?1, '$[0]')"
	switch {
	case table == "workspace":
		where = "?1 IS NOT NULL"
	case cursorColumns[table] != nil:
		where = keyMatch(Tables[table])
	}
	var has bool
	err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %s WHERE %s)", quoteIdent(table), where), nkey).Scan(&has)
	return has, err
}

// rewindKey lowers one key's watermark columns to its safe values,
// except the hostLocalFloors; a cursor key goes back to the peer's copy.
func rewindKey(ctx context.Context, tx *sql.Tx, table, nkey string) error {
	if _, ok := cursorColumns[table]; ok {
		return rewindCursor(ctx, tx, table, nkey)
	}
	p, ok := ProjectionFor(table)
	if !ok {
		return nil
	}
	safe, err := loadSafe(ctx, tx, table, nkey)
	if err != nil {
		return err
	}
	var assign []string
	var args []any
	for _, c := range p.Columns {
		q := quoteIdent(c)
		v, has := safe[c]
		switch {
		case table == "email_accounts" && (c == "last_uid" || c == "uidvalidity"):
			continue // as a pair, below
		case table == "workspace" && slices.Contains(hostLocalFloors, c):
			continue // this host's own ids: no peer value bounds it
		case c == "first_cycle_at":
			if !has {
				assign = append(assign, q+" = ''")
			}
		case has:
			assign = append(assign, fmt.Sprintf("%[1]s = CASE WHEN %[1]s > ? THEN ? ELSE %[1]s END", q))
			args = append(args, v, v)
		default:
			assign = append(assign, fmt.Sprintf("%[1]s = CASE typeof(%[1]s) WHEN 'text' THEN '' WHEN 'null' THEN NULL ELSE 0 END", q))
		}
	}
	if table == "email_accounts" {
		uv, hasUV := safe["uidvalidity"]
		lu, hasLU := safe["last_uid"]
		if hasUV && hasLU {
			assign = append(assign,
				"last_uid = CASE WHEN uidvalidity = ? THEN MIN(last_uid, ?) ELSE 0 END")
			args = append(args, uv, lu)
		} else {
			assign = append(assign, "last_uid = 0", "uidvalidity = 0")
		}
	}
	if len(assign) == 0 {
		return nil
	}
	q := fmt.Sprintf("UPDATE %s SET %s", quoteIdent(table), strings.Join(assign, ", ")) //nolint:gosec // G201: names from Projections only
	if table != "workspace" {
		q += " WHERE id = json_extract(?, '$[0]')"
		args = append(args, nkey)
	}
	_, err = tx.ExecContext(ctx, q, args...)
	return err
}

// rewindCursor puts a cursor key back to the peer's copy: its cursor
// columns as the peer holds them (raised too, when the host's own were
// reset below them since: the peer holds the window's rows up to there).
// No copy, the peer holds no row: the row goes, and the host's next sync
// starts that cursor afresh, as the peer would; history_backfill instead
// goes back to its start (reached_ts = upper_ts), since deleting it would
// cascade to its receipts. A history_backfill row done by a reached_ts the
// rewind takes back is running again.
func rewindCursor(ctx context.Context, tx *sql.Tx, table, nkey string) error {
	spec := Tables[table]
	safe, err := loadSafe(ctx, tx, table, nkey)
	if err != nil {
		return err
	}
	q := quoteIdent(table)
	reopen := fmt.Sprintf("UPDATE %s SET status = 'running', done_at = NULL WHERE %s AND status = 'done' AND reached_ts > floor_ts", q, keyMatch(spec)) //nolint:gosec // G201: names from Tables only
	args := []any{nkey}
	var stmt string
	switch {
	case len(safe) > 0:
		var assign []string
		for _, c := range cursorColumns[table] {
			v, ok := safe[c]
			if !ok {
				continue
			}
			a, err := sqlArg(v)
			if err != nil {
				return err
			}
			args = append(args, a)
			assign = append(assign, fmt.Sprintf("%s = ?%d", quoteIdent(c), len(args)))
		}
		if table == "history_backfill" {
			// The strikes counted are of the chunk the void took; the
			// writer resets them whenever reached_ts moves too.
			assign = append(assign, "chunk_failures = 0")
		}
		stmt = fmt.Sprintf("UPDATE %s SET %s WHERE %s", q, strings.Join(assign, ", "), keyMatch(spec))
	case table == "history_backfill":
		stmt = fmt.Sprintf("UPDATE %s SET reached_ts = upper_ts, chunk_failures = 0 WHERE %s", q, keyMatch(spec))
	default:
		stmt = fmt.Sprintf("DELETE FROM %s WHERE %s", q, keyMatch(spec))
	}
	if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
		return fmt.Errorf("aoh journal: rewinding %s: %w", table, err)
	}
	if table == "history_backfill" {
		if _, err := tx.ExecContext(ctx, reopen, nkey); err != nil {
			return fmt.Errorf("aoh journal: rewinding %s: %w", table, err)
		}
	}
	return nil
}
