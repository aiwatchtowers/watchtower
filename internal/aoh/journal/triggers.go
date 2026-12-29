package journal

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
)

// ProjectionTriggerPrefix names the projection triggers, one per table of
// Projections: aoh_projection_<table>, AFTER UPDATE OF its shipped
// watermark columns. A change of one of them logs the row the seed logs for
// it ('upsert', the account row's id as key and account; '[]' and no
// account for the workspace row), so a watermark moved after the seed ships
// too (spec §6.2 step 4: the primary's cursors are the always-on host's
// when it comes back; gap found by the Phase 1 gate, Task 33: only the seed
// logged projections). Like the purge capture they sit outside
// triggerPrefix and are not counted; they are installed, dropped and left
// with the journal triggers, and fenced like the holder's rows (fenced in
// pack.go). Writers of the watermarks: the gated sync and derive phases of
// the lease holder; on the primary also, without the lease, features
// enable's fast-forward, the account purge's kept-account reset, db
// wipe-llm and the Slack purge (theirs wait for its lease); and
// ProjectCursors inside an apply (no echo: the trigger skips while
// handback_applying has a row). A race of both hosts is settled by
// ProjectCursors' merge (the larger value wins; an empty or zero value is
// never applied, so a rewind stays local and a later projection of the
// peer raises it again — a known limit, Task 33's done comment).
// Failure: the trigger fires in the writer's transaction, so a crash before
// its commit leaves neither the watermark nor the log row.
const ProjectionTriggerPrefix = "aoh_projection_"

func projectionTriggerNames() []string {
	out := make([]string, len(Projections))
	for i, p := range Projections {
		out[i] = ProjectionTriggerPrefix + p.Table
	}
	return out
}

func projectionTriggerSQL(p Projection) string {
	cols := make([]string, len(p.Columns))
	changed := make([]string, len(p.Columns))
	for i, c := range p.Columns {
		cols[i] = quoteIdent(c)
		changed[i] = "OLD." + quoteIdent(c) + " IS NOT NEW." + quoteIdent(c)
	}
	values := fmt.Sprintf("%s, 'upsert', json_array(NEW.id), NEW.id, %s", sqlString(p.Table), sqlString(projectionSource(p.Table)))
	if projectionSource(p.Table) == "" {
		values = sqlString(p.Table) + ", 'upsert', '[]', NULL, ''"
	}
	return fmt.Sprintf("CREATE TRIGGER %s AFTER UPDATE OF %s ON %s WHEN (%s) AND NOT EXISTS (SELECT 1 FROM handback_applying) "+
		"BEGIN INSERT INTO handback_log (tbl, op, nkey, account_id, account_source) VALUES (%s); END",
		quoteIdent(ProjectionTriggerPrefix+p.Table), strings.Join(cols, ", "), quoteIdent(p.Table), strings.Join(changed, " OR "), values)
}

// The journal triggers (spec §6.3, plan Task 13). Each journalled table gets
// three triggers, handback_<table>_insert, _update and _delete, that log the
// changed row's natural key, its op and its account into handback_log — never
// a column value of the row (FILES-01, AOH-03): Pack reads the row itself at
// ship time, through the table's Columns.
//
// Writers of handback_log: these triggers are its only inserters; Pack pins
// unpacked rows to a seq (shipped_seq, baseline_id) and deletes unpacked
// rows that never ship (unknown table, kept back by the Where, too large,
// void); Ship unpacks or deletes the rows it withholds; neither touches a
// shipped row; a purge deletes an account's rows (aohPurgeSteps). A trigger
// fires inside the writer's own transaction, so a writer that rolls back
// leaves no log row, and a crash never leaves a change without its row.
//
// Where: a trigger logs only a row its table's Where (and, for a host-scoped
// table, "this host's own row") holds for — the new row after an insert or
// an update, the old row before a delete. Pack checks the same predicate
// again at ship time: a row that left it since ships nothing. A row that
// leaves the Where by an update (a target moved into a workbench) is not
// logged at all, and the peer keeps the copy it holds. The one exception is
// a private recording (privacyTriggerSQL, Task 23): the recaps and notes it
// keeps back log a delete, which Pack ships as a withdrawal.
//
// The no-echo marker: while handback_applying holds its row (Task 14's apply
// transaction), no trigger logs anything, so an applied peer batch is never
// shipped back.

// PurgeCaptureTrigger is the purge capture trigger (plan Task 19): a
// delete of a handback_account_map row — an account purge's map step
// (internal/db aohPurgeSteps), in that step's own statement — leaves the
// key, source and generation in handback_purge_pending for the purge
// runner (internal/aoh/purge), unless accounts.Verify holds its re-key
// guard row (handback_map_rekey). It is no journal trigger (its name is
// outside triggerPrefix, it logs nothing and is not counted), but it is
// installed and dropped with them: a migration that created it would touch
// handback_account_map and stop the drift repair from replaying AOH
// version 1, and a map table that repair recreated gets it back at the
// next install. A host without the purge tables (schema drift) installs
// none and logs it.
const PurgeCaptureTrigger = "aoh_purge_capture"

var purgeCaptureTables = []string{"handback_account_map", "handback_purge_pending", "handback_map_rekey"}

const purgeCaptureSQL = `CREATE TRIGGER ` + PurgeCaptureTrigger + ` AFTER DELETE ON handback_account_map
WHEN NOT EXISTS (SELECT 1 FROM handback_map_rekey)
BEGIN
    INSERT INTO handback_purge_pending (account_key, account_source, generation, created_at)
    VALUES (OLD.account_key, OLD.account_source, OLD.generation, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
    ON CONFLICT (account_key, generation) DO NOTHING;
END`

// Role names the host that installs the triggers.
type Role int

const (
	// RolePrimary is the customer's Mac: it logs every journalled table.
	RolePrimary Role = iota
	// RoleAOH is the always-on host: it does not log the OneWay tables
	// (meeting recaps and notes travel primary → AOH only).
	RoleAOH
)

// triggerPrefix starts the name of every journal trigger.
const triggerPrefix = "handback_"

// hostColumnTables have the host column (AOH migrations v2, v4 and v10): an
// empty host is this host's own row.
var hostColumnTables = map[string]bool{
	"pipeline_runs": true, "automation_runs": true, "llm_calls": true,
	"pipeline_steps": true, "targets": true, "automation_outputs": true,
	"owner_presses": true,
}

// Triggered reports whether role logs table's changes.
func Triggered(s TableSpec, role Role) bool {
	switch s.Class {
	case Journal, JournalOwner, HostScoped:
		return !(s.OneWay && role == RoleAOH)
	case Config, HostLocal, Never:
		return false
	}
	return false
}

// TriggeredTables lists, sorted, the tables role logs.
func TriggeredTables(role Role) []string {
	var out []string
	for name := range Tables {
		if s, _ := Spec(name); Triggered(s, role) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// TriggerName is the name of table's trigger for op (insert, update, delete).
func TriggerName(table, op string) string { return triggerPrefix + table + "_" + op }

// TriggerSQL is every CREATE TRIGGER statement role installs, generated from
// Tables.
func TriggerSQL(role Role) []string {
	var out []string
	for _, t := range TriggeredTables(role) {
		out = append(out, tableTriggerSQL(t, Tables[t])...)
	}
	return append(out, privacyTriggerSQL(role)...)
}

// privacyTable is the table whose private flag withdraws (or restores) the
// meeting rows of its recording: a recording turned private after its recap
// shipped (MEETPRIV-04, AOH Task 23).
const privacyTable = "meeting_transcripts"

// withdrawnTables are the OneWay tables a recording's private flag keeps
// back: its recaps, and its event's notes while any recording of the event
// is private.
var withdrawnTables = []string{"meeting_recaps", "meeting_notes"}

// withdrawable reports whether table's rows are withdrawn when their
// recording turns private: Ship records their relay order, the trigger's
// sign that the peer may hold them.
func withdrawable(table string) bool {
	for _, w := range withdrawnTables {
		if w == table {
			return true
		}
	}
	return false
}

// privacyTriggerSQL is the triggers on meeting_transcripts, for a role that
// logs the meeting tables (the primary), that withdraw from the peer what a
// private recording keeps back, and give it back once nothing does:
//
//   - its private flag flips: its recaps, and its event's notes;
//   - a recording inserted private (saved private, or private by default):
//     its event's notes;
//   - a private recording moved to another event (linked to a calendar
//     event, MEETPRIV-03): the notes of both events;
//   - a private recording deleted: its event's notes.
//
// Each logs, for the rows it names, a delete while they are kept back and
// an upsert otherwise. A delete is logged only for a row a Ship ever saved
// (Ship records their relay order in handback_row_order, as for owner
// state), or whose seq a Ship began saving (handback_ship_saving, written
// before the first save, gone at the mark: a crash between the save and the
// mark leaves no row order, yet the peer may hold the row); Pack ships it
// though the row stays here (readRow: withdrawn), so the peer drops its
// copy. A row never shipped logs nothing, so a recording private before
// its first ship leaves no trace in the journal (MEETPRIV-02). An upsert
// ships each row the Where lets through again; the upsert of one still
// kept back ships nothing. chapters_json is a column of the recording,
// which never ships (Never): nothing to withdraw.
func privacyTriggerSQL(role Role) []string {
	for _, w := range withdrawnTables {
		if s, ok := Tables[w]; !ok || !Triggered(s, role) {
			return nil
		}
	}
	recaps := func(id string) string {
		return withdrawSQL("meeting_recaps", "r.transcript_id = "+id,
			"CASE WHEN NEW.private = 1 THEN 'delete' ELSE 'upsert' END")
	}
	notes := func(ev string) string {
		return withdrawSQL("meeting_notes", "r.event_id = "+ev,
			"CASE WHEN EXISTS (SELECT 1 FROM meeting_transcripts pt WHERE pt.event_id = "+ev+" AND pt.private = 1) THEN 'delete' ELSE 'upsert' END")
	}
	trigger := func(name, event, when string, body ...string) string {
		return fmt.Sprintf("CREATE TRIGGER %s AFTER %s ON %s WHEN %s AND NOT EXISTS (SELECT 1 FROM handback_applying) BEGIN %s END",
			quoteIdent(TriggerName(privacyTable, name)), event, quoteIdent(privacyTable), when, strings.Join(body, " "))
	}
	return []string{
		trigger("private", "UPDATE OF private", "OLD.private IS NOT NEW.private", recaps("NEW.id"), notes("NEW.event_id")),
		trigger("private_insert", "INSERT", "NEW.private = 1 AND NEW.event_id IS NOT NULL", notes("NEW.event_id")),
		trigger("private_event", "UPDATE OF event_id", "OLD.event_id IS NOT NEW.event_id AND (NEW.private = 1 OR OLD.private = 1)",
			notes("NEW.event_id"), notes("OLD.event_id")),
		trigger("private_delete", "DELETE", "OLD.private = 1 AND OLD.event_id IS NOT NULL", notes("OLD.event_id")),
	}
}

// withdrawSQL logs op (an expression giving 'delete' or 'upsert') for
// table's rows r matching where; a delete only for a row the peer may hold.
func withdrawSQL(table, where, op string) string {
	s := Tables[table]
	id, src := accountExprs(s, "r")
	key := nkeyExpr(s, "r")
	return fmt.Sprintf("INSERT INTO handback_log (tbl, op, nkey, account_id, account_source) "+
		"SELECT '%[1]s', %[2]s, %[3]s, %[4]s, %[5]s FROM %[6]s r WHERE %[7]s "+
		"AND (%[2]s = 'upsert' OR EXISTS (SELECT 1 FROM handback_row_order o WHERE o.tbl = '%[1]s' AND o.nkey = %[3]s) "+
		"OR EXISTS (SELECT 1 FROM handback_ship_saving sv JOIN handback_batch_rows br ON br.baseline_id = sv.baseline_id AND br.seq = sv.seq "+
		"WHERE br.tbl = '%[1]s' AND br.nkey = %[3]s));",
		table, op, key, id, src, quoteIdent(table), where)
}

// InstallTriggers drops every journal trigger and creates role's set, in one
// write transaction: a crash or an error part-way leaves the old set whole,
// and a refresh (a new binary with a changed Tables) never leaves a table
// half logged. A journalled table the file does not have (schema drift) is
// skipped and named in the log; CheckSchemaDrift repairs it and the next
// install covers it. It returns the number of journal triggers created (the
// purge capture trigger, also installed here, is not counted).
//
// A file whose set is already role's, byte for byte, and still fits the
// file (the same write probes) is left untouched: the check runs in a
// read-only transaction, so a runner start over a current file takes no
// write lock and changes no schema (a DDL bumps schema_version, and every
// process then re-prepares its statements) (#3126). Any difference (another
// role, a trigger a table rebuild dropped, a stray one an older build left,
// a changed body) takes the full install. Writers of the set: this install
// (the runner's start), DropTriggers and Leave (the unlink), and a
// migration's table rebuild (which drops the table's triggers); a change
// landing after the check is caught by the next start, as one landing
// after a full install is.
func InstallTriggers(ctx context.Context, d *sql.DB, role Role) (int, error) {
	present, err := existingTables(ctx, d)
	if err != nil {
		return 0, err
	}
	var stmts, missing, installed []string
	for _, t := range TriggeredTables(role) {
		if !present[t] {
			missing = append(missing, t)
			continue
		}
		installed = append(installed, t)
		stmts = append(stmts, tableTriggerSQL(t, Tables[t])...)
	}
	var captureMissing []string
	for _, t := range purgeCaptureTables {
		if !present[t] {
			captureMissing = append(captureMissing, t)
		}
	}
	capture := len(captureMissing) == 0
	var projection []string
	for _, p := range Projections {
		if present[p.Table] {
			projection = append(projection, projectionTriggerSQL(p))
		}
	}
	var privacy []string
	if present[privacyTable] && present["meeting_recaps"] && present["meeting_notes"] {
		privacy = privacyTriggerSQL(role)
		stmts = append(stmts, privacy...)
	}
	want := slices.Clone(stmts)
	if capture {
		want = append(want, purgeCaptureSQL)
	}
	if current, err := triggersCurrent(ctx, d, want, installed, len(privacy) > 0, capture); err != nil {
		return 0, err
	} else if current {
		logSkipped(missing, captureMissing)
		return len(stmts), nil
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("journal triggers: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	old, err := journalTriggers(ctx, tx)
	if err != nil {
		return 0, err
	}
	for _, name := range append(append(old, PurgeCaptureTrigger), projectionTriggerNames()...) {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS "`+name+`"`); err != nil {
			return 0, fmt.Errorf("journal triggers: dropping %s: %w", name, err)
		}
	}
	for _, s := range append(stmts, projection...) {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return 0, fmt.Errorf("journal triggers: %w", err)
		}
	}
	if capture {
		if _, err := tx.ExecContext(ctx, purgeCaptureSQL); err != nil {
			return 0, fmt.Errorf("journal triggers: purge capture: %w", err)
		}
	}
	if err := probeInstalled(ctx, tx, installed, len(privacy) > 0, capture); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("journal triggers: %w", err)
	}
	logSkipped(missing, captureMissing)
	return len(stmts), nil
}

func logSkipped(missing, captureMissing []string) {
	if len(missing) > 0 {
		log.Printf("aoh journal: %d journalled tables missing, not logged: %s", len(missing), strings.Join(missing, ","))
	}
	if len(captureMissing) > 0 {
		log.Printf("aoh journal: purge capture not installed, tables missing: %s", strings.Join(captureMissing, ","))
	}
}

// triggersCurrent says whether the file's journal triggers (and the purge
// capture) are exactly want and still fit the file, read in a read-only
// transaction (no write lock).
func triggersCurrent(ctx context.Context, d *sql.DB, want, installed []string, privacy, capture bool) (bool, error) {
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("journal triggers: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	have, err := triggerSQLs(ctx, tx)
	if err != nil {
		return false, err
	}
	slices.Sort(have)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(have, want) {
		return false, nil
	}
	// A current set that no longer fits the file (a column gone) takes
	// the full install, which fails the same way and names it.
	return probeInstalled(ctx, tx, installed, privacy, capture) == nil, nil
}

// triggerSQLs is the CREATE text of every journal trigger and the purge
// capture on the file.
func triggerSQLs(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'trigger' AND (name LIKE 'handback\_%' ESCAPE '\' OR name = ?)`, PurgeCaptureTrigger)
	if err != nil {
		return nil, fmt.Errorf("journal triggers: listing: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			return nil, fmt.Errorf("journal triggers: listing: %w", err)
		}
		out = append(out, s.String)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal triggers: listing: %w", err)
	}
	return out, nil
}

// probeInstalled prepares one no-op write per op on every table the
// install covers. SQLite resolves a trigger body's names when a write that
// fires it is prepared, not at CREATE TRIGGER: a column the file lacks
// would make every later write to the table fail. Probing fails the
// install instead, and the old set stays.
func probeInstalled(ctx context.Context, tx *sql.Tx, installed []string, privacy, capture bool) error {
	if capture {
		if err := probeWrite(ctx, tx, "EXPLAIN DELETE FROM handback_account_map WHERE 0"); err != nil {
			return fmt.Errorf("journal triggers: the purge capture does not fit the file: %w", err)
		}
	}
	for _, t := range installed {
		q := quoteIdent(t)
		for _, probe := range []string{
			"EXPLAIN INSERT INTO " + q + " (rowid) SELECT rowid FROM " + q + " WHERE 0",
			"EXPLAIN UPDATE " + q + " SET rowid = rowid WHERE 0",
			"EXPLAIN DELETE FROM " + q + " WHERE 0",
		} {
			if err := probeWrite(ctx, tx, probe); err != nil {
				return fmt.Errorf("journal triggers: %s does not fit the file: %w", t, err)
			}
		}
	}
	if privacy {
		q := quoteIdent(privacyTable)
		for _, probe := range []string{
			"EXPLAIN INSERT INTO " + q + " (rowid) SELECT rowid FROM " + q + " WHERE 0",
			"EXPLAIN UPDATE " + q + " SET private = private, event_id = event_id WHERE 0",
			"EXPLAIN DELETE FROM " + q + " WHERE 0",
		} {
			if err := probeWrite(ctx, tx, probe); err != nil {
				return fmt.Errorf("journal triggers: %s does not fit the file: %w", privacyTable, err)
			}
		}
	}
	return nil
}

// probeWrite prepares (EXPLAINs) a write without running it.
func probeWrite(ctx context.Context, tx *sql.Tx, probe string) error {
	rows, err := tx.QueryContext(ctx, probe)
	if err != nil {
		return err
	}
	defer rows.Close()
	return rows.Err()
}

// DropTriggers removes every journal trigger and the purge capture trigger
// (the host leaves the workspace).
func DropTriggers(ctx context.Context, d *sql.DB) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("journal triggers: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	old, err := journalTriggers(ctx, tx)
	if err != nil {
		return err
	}
	for _, name := range append(append(old, PurgeCaptureTrigger), projectionTriggerNames()...) {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS "`+name+`"`); err != nil {
			return fmt.Errorf("journal triggers: dropping %s: %w", name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("journal triggers: %w", err)
	}
	return nil
}

// LeaveTables is the journal state of one link that Leave empties: the
// log, what was applied and in which relay order (spec §6.5 step 4), and
// the packed seqs waiting for a zone that is going away, and the
// watermarks the old peer had and the voids owed against it (#3122: a
// later link's Ship and apply fill it again). Account maps,
// seen hashes, purge generations and the owner-action ledger stay: they
// are this host's own and outlive a link.
var LeaveTables = []string{
	"handback_log", "handback_applied", "handback_row_order",
	"handback_ship_state", "handback_batches", "handback_batch_rows",
	"handback_batch_directory", "handback_ship_saving", "handback_ship_replace",
	"handback_watermarks",
}

// Leave is the host leaving the workspace link with no peer left (spec
// §6.5, Task 35): every journal trigger and the purge capture trigger are
// dropped and LeaveTables emptied, in one transaction, so no row is logged
// after the drop and none of the old link's state ships under a later one.
// It is idempotent: a crash before the commit leaves everything as it was,
// and a second run finds nothing left to drop.
func Leave(ctx context.Context, d *sql.DB) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("journal leave: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	old, err := journalTriggers(ctx, tx)
	if err != nil {
		return err
	}
	for _, name := range append(append(old, PurgeCaptureTrigger), projectionTriggerNames()...) {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS "`+name+`"`); err != nil {
			return fmt.Errorf("journal leave: dropping %s: %w", name, err)
		}
	}
	for _, tbl := range LeaveTables {
		// #nosec G202 -- tbl is one of the fixed LeaveTables names, never input.
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tbl); err != nil {
			return fmt.Errorf("journal leave: emptying %s: %w", tbl, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("journal leave: %w", err)
	}
	return nil
}

func journalTriggers(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'trigger' AND name LIKE 'handback\_%' ESCAPE '\'`)
	if err != nil {
		return nil, fmt.Errorf("journal triggers: listing: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("journal triggers: listing: %w", err)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func existingTables(ctx context.Context, d *sql.DB) (map[string]bool, error) {
	rows, err := d.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, fmt.Errorf("journal triggers: listing tables: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("journal triggers: listing tables: %w", err)
		}
		out[n] = true
	}
	return out, rows.Err()
}

// tableTriggerSQL is table's three CREATE TRIGGER statements. Insert and
// update log after the write (the new row is there for the Where check);
// delete logs before it (the old row still is). An update that changes the
// natural key logs the old key too, so Pack finds it gone and ships its
// delete.
func tableTriggerSQL(table string, s TableSpec) []string {
	q := quoteIdent(table)
	where := shipWhere(table, s)
	when := func(ref string) string {
		w := "NOT EXISTS (SELECT 1 FROM handback_applying)"
		if where != "" {
			w += fmt.Sprintf(" AND EXISTS (SELECT 1 FROM %s WHERE %s.rowid = %s.rowid AND (%s))", q, q, ref, where)
		}
		return w
	}
	ins := func(op, ref string) string {
		id, src := accountExprs(s, ref)
		return fmt.Sprintf("INSERT INTO handback_log (tbl, op, nkey, account_id, account_source) VALUES ('%s', '%s', %s, %s, %s);",
			table, op, nkeyExpr(s, ref), id, src)
	}
	oldID, oldSrc := accountExprs(s, "OLD")
	oldKey := fmt.Sprintf("INSERT INTO handback_log (tbl, op, nkey, account_id, account_source) SELECT '%s', 'upsert', %s, %s, %s WHERE %s IS NOT %s;",
		table, nkeyExpr(s, "OLD"), oldID, oldSrc, nkeyExpr(s, "OLD"), nkeyExpr(s, "NEW"))
	return []string{
		fmt.Sprintf("CREATE TRIGGER %s AFTER INSERT ON %s WHEN %s BEGIN %s END",
			quoteIdent(TriggerName(table, "insert")), q, when("NEW"), ins("upsert", "NEW")),
		fmt.Sprintf("CREATE TRIGGER %s AFTER UPDATE ON %s WHEN %s BEGIN %s %s END",
			quoteIdent(TriggerName(table, "update")), q, when("NEW"), ins("upsert", "NEW"), oldKey),
		fmt.Sprintf("CREATE TRIGGER %s BEFORE DELETE ON %s WHEN %s BEGIN %s END",
			quoteIdent(TriggerName(table, "delete")), q, when("OLD"), ins("delete", "OLD")),
	}
}

// shipWhere is the predicate, over the bare table name, on the rows of table
// this host ships: the table's Where and, for a host-scoped table, this
// host's own rows (an empty host on a run ledger; a child's run among them).
func shipWhere(table string, s TableSpec) string {
	var parts []string
	if s.Where != "" {
		parts = append(parts, "("+s.Where+")")
	}
	if s.Class == HostScoped {
		q := quoteIdent(table)
		switch {
		case hostColumnTables[table]:
			parts = append(parts, q+".host = ''")
		default:
			cols := make([]string, 0, len(s.Remap))
			for c := range s.Remap {
				cols = append(cols, c)
			}
			sort.Strings(cols)
			for _, c := range cols {
				if p := s.Remap[c]; hostColumnTables[p] {
					parts = append(parts, fmt.Sprintf("%s.%s IN (SELECT id FROM %s WHERE host = '')", q, quoteIdent(c), quoteIdent(p)))
				}
			}
		}
	}
	return strings.Join(parts, " AND ")
}

// hostOrigin reports whether table is keyed by (host, origin_id): its local
// rows carry an empty host and origin_id NULL, so the log keys them by id and
// Pack ships the key as [this host, id]; a row applied from the peer carries
// (host, origin_id), and the log keys it so, [host, origin_id], shipped as
// is (a JournalOwner table logs one when the owner edits the peer's target
// or output; a Journal table, automation_runs, when the lease holder resumes
// a run the peer started; a HostScoped table logs only its own rows).
func hostOrigin(s TableSpec) bool {
	return slices.Equal(s.NaturalKey, []string{"host", "origin_id"})
}

// automationKey reports whether the natural key is "@automation_key".
func automationKey(s TableSpec) bool {
	return slices.Equal(s.NaturalKey, []string{"@automation_key"})
}

// nkeyExpr is the SQL value of a row's logged natural key: a JSON array.
// "@automation_key" logs ["builtin", builtin_id] or ["owner", scope, slug].
func nkeyExpr(s TableSpec, ref string) string {
	switch {
	case hostOrigin(s):
		return fmt.Sprintf("CASE WHEN %[1]s.host = '' THEN json_array(%[1]s.id) ELSE json_array(%[1]s.host, %[1]s.origin_id) END", ref)
	case automationKey(s):
		return fmt.Sprintf("CASE WHEN %[1]s.builtin_id IS NOT NULL THEN json_array('builtin', %[1]s.builtin_id) ELSE json_array('owner', %[1]s.scope, %[1]s.slug) END", ref)
	}
	cols := make([]string, len(s.NaturalKey))
	for i, c := range s.NaturalKey {
		cols[i] = ref + "." + quoteIdent(c)
	}
	return "json_array(" + strings.Join(cols, ", ") + ")"
}

// keyMatch is the predicate, over the bare table, on the row whose logged
// key is the JSON array bound as ?1.
func keyMatch(s TableSpec) string {
	switch {
	case hostOrigin(s):
		return "((json_array_length(?1) = 1 AND id = json_extract(?1, '$[0]') AND host = '') OR " +
			"(json_array_length(?1) = 2 AND host = json_extract(?1, '$[0]') AND origin_id = json_extract(?1, '$[1]')))"
	case automationKey(s):
		return "(CASE json_extract(?1, '$[0]') WHEN 'builtin' THEN builtin_id IS json_extract(?1, '$[1]') " +
			"ELSE builtin_id IS NULL AND scope IS json_extract(?1, '$[1]') AND slug IS json_extract(?1, '$[2]') END)"
	}
	parts := make([]string, len(s.NaturalKey))
	for i, c := range s.NaturalKey {
		parts[i] = fmt.Sprintf("%s IS json_extract(?1, '$[%d]')", quoteIdent(c), i)
	}
	return strings.Join(parts, " AND ")
}

// UnresolvedSource is the account_source a journal row logs when its table
// declares an account the row should name but the trigger cannot read one
// (a Slack id without its account prefix, a mail key without a numeric
// account, an event whose calendar is gone). Pack keeps such a row back: it
// never ships under the no-account tag.
const UnresolvedSource = "?"

// slackInboxTriggers are the inbox trigger types whose channel_id is a
// namespaced Slack id (db's slackInboxTriggers without briefing_ready, whose
// channel_id is the fixed "briefing").
const slackInboxTriggers = "('mention','dm','thread_reply','reaction','stream','decision_made')"

// accountExprs are the SQL values of a row's account id and source, read
// from its AccountRef: an id column with a literal or row-named source, a
// per-kind column, a Slack namespaced column's "<account>:" prefix, a mail
// or Slack inbox source key, an event's calendar account (@calendar_account)
// or a learned rule's scope key (@learned_rule_scope). A row with no account
// (under ZeroIsNone a zero id too) logs none (NULL and an empty source) and
// ships under the no-account tag; a row that should name one and does not
// logs UnresolvedSource. Mail kinds are logged as the purge source names:
// gmail → google.
func accountExprs(s TableSpec, ref string) (id, source string) {
	a := s.Account
	if a == nil {
		return "NULL", "''"
	}
	col := func(c string) string { return ref + "." + quoteIdent(c) }
	nsID := func(c string) string { return slackPrefix(col(c)) }
	present := func(v string) string { return fmt.Sprintf("(%[1]s IS NOT NULL AND %[1]s != '')", v) }
	unresolved := "0"
	switch {
	case a.Rules["calendar_id"] == "@calendar_account":
		c := col("calendar_id")
		id = fmt.Sprintf("(SELECT cc.account_id FROM calendar_calendars cc WHERE cc.id = %s)", c)
		source = "'google'"
		unresolved = fmt.Sprintf("(%s AND NOT EXISTS (SELECT 1 FROM calendar_calendars cc WHERE cc.id = %s))", present(c), c)
	case a.Rules["scope_key"] == "@learned_rule_scope":
		sk := col("scope_key")
		// A pipeline-prefixed key ("digest:channel:<account>:<id>") is read
		// past its prefix.
		k := fmt.Sprintf("(CASE WHEN %[1]s LIKE 'channel:%%' OR %[1]s LIKE 'sender:%%' THEN %[1]s ELSE substr(%[1]s, instr(%[1]s, ':') + 1) END)", sk)
		gm, im := slackPrefix("substr("+k+", 15)"), slackPrefix("substr("+k+", 14)")
		ch, sd := slackPrefix("substr("+k+", 9)"), slackPrefix("substr("+k+", 8)")
		id = fmt.Sprintf("(CASE WHEN %[1]s LIKE 'channel:gmail:%%' THEN %[2]s WHEN %[1]s LIKE 'channel:imap:%%' THEN %[3]s WHEN %[1]s LIKE 'channel:%%' THEN %[4]s WHEN %[1]s LIKE 'sender:%%' THEN %[5]s END)", k, gm, im, ch, sd)
		source = fmt.Sprintf("(CASE WHEN %[1]s LIKE 'channel:gmail:%%' THEN 'google' WHEN %[1]s LIKE 'channel:imap:%%' THEN 'imap' ELSE 'slack' END)", k)
		// A Slack id without its account prefix; a mail sender is an
		// address and names no account.
		unresolved = fmt.Sprintf("(%[1]s IS NULL AND (%[2]s LIKE 'channel:gmail:%%' OR %[2]s LIKE 'channel:imap:%%' OR ((%[2]s LIKE 'channel:%%' OR %[2]s LIKE 'sender:%%') AND %[2]s NOT LIKE '%%@%%')))", id, k)
	case strings.HasPrefix(a.Source, "@") && len(a.ByKind) > 0:
		kind := col(strings.TrimPrefix(a.Source, "@"))
		kinds := sortedKeys(a.ByKind)
		var ids, srcs, raws []string
		for _, k := range kinds {
			c := a.ByKind[k]
			v := col(c)
			if slices.Contains(a.NamespacedColumns, c) {
				v = nsID(c)
			}
			ids = append(ids, fmt.Sprintf("WHEN '%s' THEN %s", k, v))
			srcs = append(srcs, fmt.Sprintf("WHEN '%s' THEN '%s'", k, purgeSource(k)))
			raws = append(raws, fmt.Sprintf("WHEN '%s' THEN %s", k, col(c)))
		}
		id = fmt.Sprintf("(CASE %s %s END)", kind, strings.Join(ids, " "))
		source = fmt.Sprintf("(CASE %s %s ELSE '' END)", kind, strings.Join(srcs, " "))
		unresolved = fmt.Sprintf("(%s IS NULL AND %s)", id, present(fmt.Sprintf("(CASE %s %s END)", kind, strings.Join(raws, " "))))
	case strings.HasPrefix(a.Source, "@") && a.IDColumn != "":
		kind := col(strings.TrimPrefix(a.Source, "@"))
		id = col(a.IDColumn)
		if a.ZeroIsNone {
			id = fmt.Sprintf("NULLIF(%s, 0)", id)
		}
		source = fmt.Sprintf("(CASE %[1]s WHEN 'gmail' THEN 'google' ELSE COALESCE(%[1]s, '') END)", kind)
	case a.Source != "" && a.IDColumn != "":
		id, source = col(a.IDColumn), "'"+purgeSource(a.Source)+"'"
	case len(a.NamespacedColumns) > 0:
		c := a.NamespacedColumns[0]
		id, source = nsID(c), "'slack'"
		if a.Source == "slack" {
			// A Slack table: every id in it carries its account.
			unresolved = fmt.Sprintf("(%s IS NULL AND %s)", id, present(col(c)))
		}
	case a.Rules["channel_id"] == "@inbox_source_key":
		c := col("channel_id")
		mail := func(p string) string {
			rest := fmt.Sprintf("substr(%s, %d)", c, len(p)+1)
			return slackPrefix(rest)
		}
		id = fmt.Sprintf("(CASE WHEN %[1]s LIKE 'gmail:%%' THEN %[2]s WHEN %[1]s LIKE 'imap:%%' THEN %[3]s ELSE %[4]s END)",
			c, mail("gmail:"), mail("imap:"), slackPrefix(c))
		source = fmt.Sprintf("(CASE WHEN %[1]s LIKE 'gmail:%%' THEN 'google' WHEN %[1]s LIKE 'imap:%%' THEN 'imap' ELSE 'slack' END)", c)
		unresolved = fmt.Sprintf("(%[1]s IS NULL AND (%[2]s LIKE 'gmail:%%' OR %[2]s LIKE 'imap:%%' OR (%[3]s IN %[4]s AND %[5]s)))",
			id, c, col("trigger_type"), slackInboxTriggers, present(c))
	default:
		return "NULL", "''"
	}
	return id, fmt.Sprintf("(CASE WHEN %s THEN '%s' WHEN %s IS NULL THEN '' ELSE %s END)", unresolved, UnresolvedSource, id, source)
}

// slackPrefix is the SQL integer before the first ':' of v when it is all
// digits ("<account id>:<raw id>"), else NULL.
func slackPrefix(v string) string {
	p := fmt.Sprintf("substr(%[1]s, 1, instr(%[1]s, ':') - 1)", v)
	return fmt.Sprintf("(CASE WHEN instr(%[1]s, ':') > 1 AND %[2]s NOT GLOB '*[^0-9]*' THEN CAST(%[2]s AS INTEGER) END)", v, p)
}

// purgeSource maps an account kind to the source name a purge uses.
func purgeSource(kind string) string {
	if kind == "gmail" {
		return "google"
	}
	return kind
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// KeyExpr is the natural key the triggers log for a row of s (the
// handback_log nkey), as an SQL expression over the row alias ref.
func KeyExpr(s TableSpec, ref string) string { return nkeyExpr(s, ref) }
