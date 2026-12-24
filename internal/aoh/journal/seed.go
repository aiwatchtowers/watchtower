package journal

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Seed and reseed (Task 17, spec §6.3 "Seed"). A host asked for a seed
// (the always-on host at its first link, or either host whose peer's
// journal it can no longer follow) gets the peer's whole state as
// ordinary journal seqs of the peer's own baseline: the peer logs every
// shipped row (SeedLog) into its handback_log, Pack and Ship carry them
// like any change, and the asker skips the seqs packed before the seed
// (SkipTo: their content is in the snapshot) and applies up to the last
// seq holding a seed row (the seed's End).
//
// The state of both sides lives in handback_applied under writer names
// starting with '#', which no host id takes (appliedSeqs leaves them out):
//
//	#seed       producer: baseline_id = the request id, applied_seq = the last seed log id
//	#seed-skip  producer: the seq the asker skips to (reserved_seq at SeedLog)
//	#seed-end   producer: the last seq with a seed row (0: not packed yet)
//	#seed-mem   producer: the vault copy version shipped with it (0: none)
//	#reseed     asker: baseline_id = the request id, applied_seq = its phase
//	#seeded     asker: baseline_id = the peer seeded from (set once done)
//
// Writers: SeedLog, FinishSeed and ClearSeed (the producer's seeder, the
// host runner only); SetAside, SkipTo and Replay (the asker's seeder, the
// same runner); Apply never writes a '#' row and reads only its writer's.
// Each step is one transaction, so a crash leaves the step before it.

// Marker writer names.
const (
	markSeed     = "#seed"
	markSeedSkip = "#seed-skip"
	markSeedEnd  = "#seed-end"
	markSeedMem  = "#seed-mem"
	// markSeedFirst: the log id before the seed's rows (they are ids
	// first+1 .. #seed, logged in one transaction).
	markSeedFirst = "#seed-first"
	markReseed    = "#reseed"
	markSeeded    = "#seeded"
)

// Asker phases (#reseed's applied_seq).
const (
	// PhaseAsked: the set-aside is stored and the request is out.
	PhaseAsked = 1
	// PhaseSkipped: the producer answered; the seqs before the seed are
	// skipped and the snapshot applies up to End.
	PhaseSkipped = 2
)

// SeedWindow bounds the raw tables (TableSpec.Raw30d) a seed carries.
const SeedWindow = 30 * 24 * time.Hour

// SeedOffer is the producer's answer, published in its applied record:
// the request it answers, its baseline, the seq the asker skips to, the last seq with a
// seed row (set once Done: every seed row packed; 0 then means the
// seed shipped no seq) and the vault copy version shipped before it (0:
// none). Wait: the producer does not hold the lease, so its seed rows
// wait for it (an always-on host does not even log them: Pack would void
// them); an asker holding the lease hands it over (host.Seeder.Yield).
// An offer with Wait and no Baseline has nothing logged yet.
type SeedOffer struct {
	ID string `json:"id"`
	// Baseline is the producer's baseline the seed's seqs are in.
	Baseline string `json:"baseline"`
	Skip     uint64 `json:"skip"`
	End      uint64 `json:"end,omitempty"`
	Done     bool   `json:"done,omitempty"`
	Mem      uint64 `json:"mem,omitempty"`
	Wait     bool   `json:"wait,omitempty"`
}

// endPacking is #seed-end's value while the seed still packs.
const endPacking = -1

// ProducerSeed is the producer's stored seed (#seed*), Last its last log id.
type ProducerSeed struct {
	SeedOffer
	Last int64
}

// windowExpr is the SQL predicate keeping a raw row inside the seed's
// window: col (epoch seconds as text or a number, or an ISO date) at or
// after cutoff, or the table's SeedKeep. NULL and ” never are.
func windowExpr(table string, s TableSpec, cutoff time.Time) string {
	if s.Raw30d == "" {
		return ""
	}
	c := quoteIdent(table) + "." + quoteIdent(s.Raw30d)
	w := fmt.Sprintf("(CASE WHEN instr(%[1]s, '-') = 0 THEN CAST(%[1]s AS REAL) >= %[2]d ELSE %[1]s >= '%[3]s' END)",
		c, cutoff.Unix(), cutoff.UTC().Format("2006-01-02"))
	if s.SeedKeep != "" {
		w = "(" + w + " OR (" + s.SeedKeep + "))"
	}
	return w
}

// SeedLog logs, in one transaction, every row this host ships (the
// tables role triggers on, their Where, raw tables within SeedWindow of
// now or kept by SeedKeep) and every account table's and the workspace
// row's watermarks (a projection row each), and stores the seed's
// markers for request id: the last log id, the seq the asker skips to
// (this baseline's reserved_seq now: every seq packed before the seed)
// and mem. A seed of another request stored before is replaced. A table
// the file lacks is skipped (InstallTriggers names it).
//
// The log rows are ordinary: Pack ships them like any change (a row's
// state as packed), so a row changed meanwhile ships once, as it is then.
// A key this host set aside for its own reseed (SetAside) gets no seed
// row: Replay would read it as a newer edit and drop the saved change;
// the key ships after the replay, as the change it is.
// Limit: a delete packed into a skipped seq is not carried (the snapshot
// holds rows, not their absence), so a row the producer deleted before the
// seed and the asker still holds stays on the asker.
func SeedLog(ctx context.Context, d *sql.DB, role Role, baselineID, id string, mem uint64, now time.Time) (ProducerSeed, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return ProducerSeed{}, fmt.Errorf("aoh journal: seed: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	present, err := txTables(ctx, tx)
	if err != nil {
		return ProducerSeed{}, err
	}
	var before int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM handback_log`).Scan(&before); err != nil {
		return ProducerSeed{}, fmt.Errorf("aoh journal: seed: %w", err)
	}
	cutoff := now.Add(-SeedWindow)
	for _, t := range TriggeredTables(role) {
		if !present[t] {
			continue
		}
		s := Tables[t]
		var conds []string
		if w := shipWhere(t, s); w != "" {
			conds = append(conds, "("+w+")")
		}
		if w := windowExpr(t, s, cutoff); w != "" {
			conds = append(conds, w)
		}
		where := ""
		if len(conds) > 0 {
			where = " WHERE " + strings.Join(conds, " AND ")
		}
		q := quoteIdent(t)
		acctID, acctSrc := accountExprs(s, q)
		// Every name comes from Tables, never from data.
		stmt := fmt.Sprintf("INSERT INTO handback_log (tbl, op, nkey, account_id, account_source) SELECT %s, 'upsert', %s, %s, %s FROM %s%s ORDER BY %s.rowid", //nolint:gosec // G201: names from Tables only
			sqlString(t), nkeyExpr(s, q), acctID, acctSrc, q, where, q)
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return ProducerSeed{}, fmt.Errorf("aoh journal: seed: logging %s: %w", t, err)
		}
	}
	for _, p := range Projections {
		if !present[p.Table] {
			continue
		}
		stmt := fmt.Sprintf("INSERT INTO handback_log (tbl, op, nkey, account_id, account_source) SELECT %s, 'upsert', json_array(id), id, %s FROM %s ORDER BY id", //nolint:gosec // G201: names from Projections only
			sqlString(p.Table), sqlString(projectionSource(p.Table)), quoteIdent(p.Table))
		if projectionSource(p.Table) == "" {
			stmt = fmt.Sprintf("INSERT INTO handback_log (tbl, op, nkey, account_id, account_source) SELECT %s, 'upsert', '[]', NULL, '' WHERE EXISTS (SELECT 1 FROM %s)",
				sqlString(p.Table), quoteIdent(p.Table))
		}
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return ProducerSeed{}, fmt.Errorf("aoh journal: seed: logging %s: %w", p.Table, err)
		}
	}
	// A key this host set aside for its own reseed (both hosts reseeding)
	// is not in the snapshot: its seed row would read as an edit made
	// after the set-aside and Replay would drop the saved change. It
	// ships after the replay, as the key's state then.
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_log AS l WHERE l.id > ? AND `+setAsideKey, before); err != nil {
		return ProducerSeed{}, fmt.Errorf("aoh journal: seed: %w", err)
	}
	var last, skip int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM handback_log`).Scan(&last); err != nil {
		return ProducerSeed{}, fmt.Errorf("aoh journal: seed: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT reserved_seq FROM handback_ship_state WHERE baseline_id = ?), 0)`, baselineID).Scan(&skip); err != nil {
		return ProducerSeed{}, fmt.Errorf("aoh journal: seed: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_applied WHERE writer_host IN (?, ?, ?, ?, ?)`, markSeed, markSeedSkip, markSeedEnd, markSeedMem, markSeedFirst); err != nil {
		return ProducerSeed{}, fmt.Errorf("aoh journal: seed: %w", err)
	}
	for _, m := range []struct {
		w string
		v int64
	}{{markSeed, last}, {markSeedSkip, skip}, {markSeedEnd, endPacking}, {markSeedMem, int64(mem)}, {markSeedFirst, before}} {
		if err := putMark(ctx, tx, m.w, id, m.v); err != nil {
			return ProducerSeed{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ProducerSeed{}, fmt.Errorf("aoh journal: seed: %w", err)
	}
	return ProducerSeed{SeedOffer: SeedOffer{ID: id, Skip: uint64(skip), Mem: mem}, Last: last}, nil
}

// ReadSeed reads the producer's stored seed; false: none.
func ReadSeed(ctx context.Context, d *sql.DB) (ProducerSeed, bool, error) {
	rows, err := d.QueryContext(ctx, `SELECT writer_host, baseline_id, applied_seq FROM handback_applied WHERE writer_host IN (?, ?, ?, ?)`,
		markSeed, markSeedSkip, markSeedEnd, markSeedMem)
	if err != nil {
		return ProducerSeed{}, false, fmt.Errorf("aoh journal: reading the seed: %w", err)
	}
	defer rows.Close()
	var s ProducerSeed
	found := false
	for rows.Next() {
		var (
			w, id string
			v     int64
		)
		if err := rows.Scan(&w, &id, &v); err != nil {
			return ProducerSeed{}, false, fmt.Errorf("aoh journal: reading the seed: %w", err)
		}
		switch w {
		case markSeed:
			s.ID, s.Last, found = id, v, true
		case markSeedSkip:
			s.Skip = uint64(v)
		case markSeedEnd:
			if v != endPacking {
				s.End, s.Done = uint64(v), true
			}
		case markSeedMem:
			s.Mem = uint64(v)
		}
	}
	if err := rows.Err(); err != nil {
		return ProducerSeed{}, false, fmt.Errorf("aoh journal: reading the seed: %w", err)
	}
	return s, found, nil
}

// SeedPending counts the seed's log rows (id <= last) still unpacked that
// can pack: a row whose account cannot be read (UnresolvedSource) or has
// no key here waits for a sign-in, not for Pack, and a row whose key is
// set aside (this host's own reseed is open) waits for its Replay; the
// seed's End waits for neither (each ships in a later seq once it can).
// Waiting for a set-aside key would deadlock two hosts each asking the
// other for a seed.
func SeedPending(ctx context.Context, d *sql.DB, last int64) (int, error) {
	var n int
	err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM handback_log l
		WHERE l.id <= ? AND l.shipped_seq IS NULL AND l.account_source != ? AND NOT `+setAsideKey+`
		  AND (l.account_id IS NULL OR l.account_source = ''
		       OR EXISTS (SELECT 1 FROM handback_account_map m WHERE m.account_source = l.account_source AND m.account_id = l.account_id))`,
		last, UnresolvedSource).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("aoh journal: counting the seed: %w", err)
	}
	return n, nil
}

// FinishSeed stores the seed's End: baselineID's reserved_seq now, every
// seed row packed (the caller checked SeedPending), unless request id is
// no longer the stored one. It returns the End stored and whether it was.
func FinishSeed(ctx context.Context, d *sql.DB, baselineID, id string) (uint64, bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, fmt.Errorf("aoh journal: seed end: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var end int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT reserved_seq FROM handback_ship_state WHERE baseline_id = ?), 0)`, baselineID).Scan(&end); err != nil {
		return 0, false, fmt.Errorf("aoh journal: seed end: %w", err)
	}
	res, err := tx.ExecContext(ctx, `UPDATE handback_applied SET applied_seq = ? WHERE writer_host = ? AND baseline_id = ?`, end, markSeedEnd, id)
	if err != nil {
		return 0, false, fmt.Errorf("aoh journal: seed end: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, false, nil
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("aoh journal: seed end: %w", err)
	}
	return uint64(end), true, nil
}

// ClearSeed drops the producer's stored seed (the asker is done or asked
// no more). Its log rows ship on as ordinary changes.
func ClearSeed(ctx context.Context, d *sql.DB) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM handback_applied WHERE writer_host IN (?, ?, ?, ?, ?)`, markSeed, markSeedSkip, markSeedEnd, markSeedMem, markSeedFirst); err != nil {
		return fmt.Errorf("aoh journal: clearing the seed: %w", err)
	}
	return nil
}

// AskerState is the asker's stored request: its id and phase (0: none),
// and the peer it was seeded from once (Seeded, "" if never).
type AskerState struct {
	ID     string
	Phase  int
	Seeded string
}

// ReadAsker reads the asker's markers.
func ReadAsker(ctx context.Context, d *sql.DB) (AskerState, error) {
	rows, err := d.QueryContext(ctx, `SELECT writer_host, baseline_id, applied_seq FROM handback_applied WHERE writer_host IN (?, ?)`, markReseed, markSeeded)
	if err != nil {
		return AskerState{}, fmt.Errorf("aoh journal: reading the reseed: %w", err)
	}
	defer rows.Close()
	var s AskerState
	for rows.Next() {
		var (
			w, id string
			v     int64
		)
		if err := rows.Scan(&w, &id, &v); err != nil {
			return AskerState{}, fmt.Errorf("aoh journal: reading the reseed: %w", err)
		}
		if w == markReseed {
			s.ID, s.Phase = id, int(v)
		} else {
			s.Seeded = id
		}
	}
	return s, rows.Err()
}

// setAsideKey is the SQL predicate (over handback_log l) of a key set
// aside by an open reseed: Pack leaves such keys alone until Replay
// clears the payload, so neither the snapshot's state nor a later edit of
// the key ships before the state saved for it is written back, and Prune
// never drops the saved copy.
const setAsideKey = `EXISTS (SELECT 1 FROM handback_log a WHERE a.tbl = l.tbl AND a.nkey = l.nkey AND a.payload IS NOT NULL AND a.shipped_seq IS NULL)`

// seedRowL (over handback_log l) is true for a log row of the stored
// seed: a copy of the row this host logged for the peer's snapshot, not a
// change of its own, so SetAside never sets it aside (and drops it for a
// key it sets aside). False with no #seed-first marker. Once the seed is
// cleared its rows still unpacked count as ordinary changes.
const seedRowL = "COALESCE(l.id > (SELECT applied_seq FROM handback_applied WHERE writer_host = '" + markSeedFirst + "') AND " +
	"l.id <= (SELECT applied_seq FROM handback_applied WHERE writer_host = '" + markSeed + "'), 0)"

// setAside is a set-aside row: the columns as they stood, or Deleted.
type setAside struct {
	Deleted bool                       `json:"deleted,omitempty"`
	Cols    map[string]json.RawMessage `json:"cols,omitempty"`
}

// SetAside stores, in one transaction with the request's marker (id,
// PhaseAsked), the current state of every row this host changed and has
// not packed yet (its unpacked log rows' keys) as the payload of the
// key's latest log row: the columns as they stand, or a delete. The
// snapshot about to apply may overwrite those rows; Replay writes them
// back after it. A key whose payload is stored already keeps it (a
// request asked again after a restart never overwrites the state saved
// before the snapshot). Rows packed into a seq keep their packed copy and
// need none. A row of the seed this host logged for the peer (seedRowL) is
// no change of its own and is not set aside: a key only in the seed ships
// on as the snapshot's row; a key also changed here is set aside on its
// own last row, its seed rows dropped, and ships after the replay.
func SetAside(ctx context.Context, d *sql.DB, role Role, id string) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh journal: set-aside: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	type key struct {
		tbl, nkey string
		last      int64
	}
	var keys []key
	err = func() error {
		rows, err := tx.QueryContext(ctx, `SELECT tbl, nkey, MAX(id), MAX(payload IS NOT NULL) FROM handback_log l WHERE shipped_seq IS NULL AND NOT `+seedRowL+` GROUP BY tbl, nkey`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				k   key
				has bool
			)
			if err := rows.Scan(&k.tbl, &k.nkey, &k.last, &has); err != nil {
				return err
			}
			if s, ok := Spec(k.tbl); ok && Triggered(s, role) && !has {
				keys = append(keys, k)
			}
		}
		return rows.Err()
	}()
	if err != nil {
		return fmt.Errorf("aoh journal: set-aside: %w", err)
	}
	for _, k := range keys {
		p, err := readAside(ctx, tx, k.tbl, k.nkey)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return fmt.Errorf("aoh journal: set-aside: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE handback_log SET payload = ? WHERE id = ?`, string(raw), k.last); err != nil {
			return fmt.Errorf("aoh journal: set-aside: %w", err)
		}
	}
	// A set-aside key's seed rows go: the key ships after the replay as
	// this host's change, and a seed row left behind would outlive the
	// seed's markers (ClearSeed) and read in Replay as a newer edit.
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_log AS l WHERE l.shipped_seq IS NULL AND `+seedRowL+` AND `+setAsideKey); err != nil {
		return fmt.Errorf("aoh journal: set-aside: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_applied WHERE writer_host = ?`, markReseed); err != nil {
		return fmt.Errorf("aoh journal: set-aside: %w", err)
	}
	if err := putMark(ctx, tx, markReseed, id, PhaseAsked); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh journal: set-aside: %w", err)
	}
	return nil
}

// readAside reads one row whole (every stored column but a generated
// one, which no write may set, typed) by its logged key.
func readAside(ctx context.Context, tx *sql.Tx, table, nkey string) (setAside, error) {
	s := Tables[table]
	names, err := writableColumns(ctx, tx, table)
	if err != nil {
		return setAside{}, fmt.Errorf("aoh journal: set-aside of %s: %w", table, err)
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s LIMIT 1", strings.Join(names, ", "), quoteIdent(table), keyMatch(s)), nkey)
	if err != nil {
		return setAside{}, fmt.Errorf("aoh journal: set-aside of %s: %w", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return setAside{}, fmt.Errorf("aoh journal: set-aside of %s: %w", table, err)
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return setAside{}, fmt.Errorf("aoh journal: set-aside of %s: %w", table, err)
		}
		return setAside{Deleted: true}, nil
	}
	vals := make([]any, len(cols))
	dest := make([]any, len(cols))
	for i := range vals {
		dest[i] = &vals[i]
	}
	if err := rows.Scan(dest...); err != nil {
		return setAside{}, fmt.Errorf("aoh journal: set-aside of %s: %w", table, err)
	}
	out := setAside{Cols: make(map[string]json.RawMessage, len(cols))}
	for i, c := range cols {
		raw, err := encodeAside(vals[i])
		if err != nil {
			return setAside{}, fmt.Errorf("aoh journal: set-aside of %s.%s: %w", table, c, err)
		}
		out.Cols[c] = raw
	}
	return out, nil
}

// writableColumns lists table's columns a write may set, quoted: every
// one but the generated (table_xinfo's hidden 2 and 3).
func writableColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_xinfo(?) WHERE hidden NOT IN (2, 3) ORDER BY cid`, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, quoteIdent(n))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no columns")
	}
	return out, nil
}

// encodeAside keeps a column value's SQLite type: a blob as {"b": base64},
// everything else as its JSON value.
func encodeAside(v any) (json.RawMessage, error) {
	if b, ok := v.([]byte); ok {
		return json.Marshal(map[string]string{"b": base64.StdEncoding.EncodeToString(b)})
	}
	return json.Marshal(v)
}

func decodeAside(raw json.RawMessage) (any, error) {
	if len(raw) > 0 && raw[0] == '{' {
		var b struct {
			B string `json:"b"`
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, err
		}
		return base64.StdEncoding.DecodeString(b.B)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return i, nil
		}
		return n.Float64()
	}
	return v, nil
}

// SkipTo moves the asker to PhaseSkipped for request id: writer's
// applied seq of baselineID rises to skip (the seqs packed before the
// seed: the snapshot carries their rows), in one transaction with the
// phase. A request no longer stored (done, or replaced) changes nothing.
func SkipTo(ctx context.Context, d *sql.DB, id, writer, baselineID string, skip uint64) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh journal: reseed skip: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE handback_applied SET applied_seq = ? WHERE writer_host = ? AND baseline_id = ? AND applied_seq = ?`,
		PhaseSkipped, markReseed, id, PhaseAsked)
	if err != nil {
		return fmt.Errorf("aoh journal: reseed skip: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	if skip > 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO handback_applied (writer_host, baseline_id, applied_seq) VALUES (?1, ?2, ?3)
			ON CONFLICT (writer_host, baseline_id) DO UPDATE SET applied_seq = MAX(applied_seq, ?3)`, writer, baselineID, int64(skip)); err != nil {
			return fmt.Errorf("aoh journal: reseed skip: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh journal: reseed skip: %w", err)
	}
	return nil
}

// Replay writes the set-aside rows back over the applied snapshot and
// ends request id, in one transaction under the apply marker (the writes
// log nothing): the merge rule of an unshipped local change (Apply's
// unshippedChange: the change this host has not shipped wins over the
// peer's copy), so a row this host changed before the request ends as it
// left it, and a row it deleted is deleted again. The payloads are
// cleared and the log rows stay unpacked: Pack ships each row's state
// then, as any change. The request's marker goes and #seeded names peer.
// A request no longer stored changes nothing.
//
// A row written back by its columns updates the row its key matches
// (every column but id, which this host's own rows keep), or is inserted
// whole when the snapshot left none; an id the snapshot gave another row
// meanwhile is taken from the insert so the row lands with a new id.
func Replay(ctx context.Context, d *sql.DB, id, peer string) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("aoh journal: replay: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var phase int
	switch err := tx.QueryRowContext(ctx, `SELECT applied_seq FROM handback_applied WHERE writer_host = ? AND baseline_id = ?`, markReseed, id).Scan(&phase); {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("aoh journal: replay: %w", err)
	}
	if phase != PhaseSkipped {
		return fmt.Errorf("aoh journal: replay of request %s before its skip (phase %d)", id, phase)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_applying (id) VALUES (1)`); err != nil {
		return fmt.Errorf("aoh journal: replay: %w", err)
	}
	type item struct {
		id        int64
		tbl, nkey string
		p         setAside
	}
	var items []item
	err = func() error {
		// A key changed here after SetAside (a log row newer than the one
		// holding its payload) keeps that change: it is this host's
		// latest word on the key, made over whatever stood then, and it
		// ships as the key's state (Pack) once the payload clears.
		rows, err := tx.QueryContext(ctx, `SELECT l.id, l.tbl, l.nkey, l.payload FROM handback_log l WHERE l.payload IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM handback_log n WHERE n.tbl = l.tbl AND n.nkey = l.nkey AND n.id > l.id) ORDER BY l.id`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				it  item
				raw string
			)
			if err := rows.Scan(&it.id, &it.tbl, &it.nkey, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(raw), &it.p); err != nil {
				return fmt.Errorf("a set-aside %s row: %w", it.tbl, err)
			}
			items = append(items, it)
		}
		return rows.Err()
	}()
	if err != nil {
		return fmt.Errorf("aoh journal: replay: %w", err)
	}
	for _, it := range items {
		if err := writeBack(ctx, tx, it.tbl, it.nkey, it.p); err != nil {
			return err
		}
	}
	for _, q := range []string{
		`UPDATE handback_log SET payload = NULL WHERE payload IS NOT NULL`,
		`DELETE FROM handback_applying`,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("aoh journal: replay: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_applied WHERE writer_host IN (?, ?)`, markReseed, markSeeded); err != nil {
		return fmt.Errorf("aoh journal: replay: %w", err)
	}
	if err := putMark(ctx, tx, markSeeded, peer, 1); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("aoh journal: replay: %w", err)
	}
	return nil
}

// writeBack puts one set-aside row back (see Replay).
func writeBack(ctx context.Context, tx *sql.Tx, table, nkey string, p setAside) error {
	s, ok := Spec(table)
	if !ok {
		return nil
	}
	q := quoteIdent(table)
	if p.Deleted {
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE %s", q, keyMatch(s)), nkey); err != nil {
			return fmt.Errorf("aoh journal: replay of a %s delete: %w", table, err)
		}
		return nil
	}
	names := make([]string, 0, len(p.Cols))
	for c := range p.Cols {
		names = append(names, c)
	}
	sort.Strings(names)
	vals := make([]any, 0, len(names)+1)
	vals = append(vals, nkey) // ?1: keyMatch's key
	var sets []string
	byName := map[string]any{}
	for _, c := range names {
		v, err := decodeAside(p.Cols[c])
		if err != nil {
			return fmt.Errorf("aoh journal: replay of %s.%s: %w", table, c, err)
		}
		byName[c] = v
		if c == "id" {
			continue
		}
		vals = append(vals, v)
		sets = append(sets, fmt.Sprintf("%s = ?%d", quoteIdent(c), len(vals)))
	}
	res, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE %s SET %s WHERE %s", q, strings.Join(sets, ", "), keyMatch(s)), vals...)
	if err != nil {
		return fmt.Errorf("aoh journal: replay of a %s row: %w", table, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	insert := func(skipID bool) error {
		var cols, ph []string
		var args []any
		for _, c := range names {
			if skipID && c == "id" {
				continue
			}
			cols = append(cols, quoteIdent(c))
			args = append(args, byName[c])
			ph = append(ph, "?")
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", q, strings.Join(cols, ", "), strings.Join(ph, ", ")), args...)
		return err
	}
	if _, hasID := byName["id"]; hasID {
		var taken bool
		if err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %s WHERE id = ?)", q), byName["id"]).Scan(&taken); err != nil {
			return fmt.Errorf("aoh journal: replay of a %s row: %w", table, err)
		}
		if taken {
			if err := insert(true); err != nil {
				return fmt.Errorf("aoh journal: replay of a %s row: %w", table, err)
			}
			return nil
		}
	}
	if err := insert(false); err != nil {
		return fmt.Errorf("aoh journal: replay of a %s row: %w", table, err)
	}
	return nil
}

// putMark writes one '#' marker row.
func putMark(ctx context.Context, tx *sql.Tx, writer, id string, v int64) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_applied (writer_host, baseline_id, applied_seq) VALUES (?1, ?2, ?3)
		ON CONFLICT (writer_host, baseline_id) DO UPDATE SET applied_seq = ?3`, writer, id, v); err != nil {
		return fmt.Errorf("aoh journal: writing the %s marker: %w", writer, err)
	}
	return nil
}

// txTables lists the file's tables, read through tx.
func txTables(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, fmt.Errorf("aoh journal: listing tables: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("aoh journal: listing tables: %w", err)
		}
		out[n] = true
	}
	return out, rows.Err()
}
