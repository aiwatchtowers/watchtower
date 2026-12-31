package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/sqlcipher"
)

// WaitReason says why a batch is not applied yet; the caller keeps it and
// tries again after the next pull (or asks for a resend, ResendDue).
type WaitReason string

const (
	// WaitGap: an earlier seq of the same writer and baseline is not
	// applied yet (spec §6.3: a batch whose seq_from is not applied_seq + 1
	// waits).
	WaitGap WaitReason = "gap"
	// WaitUnmappedAccount: a row belongs to an account this host has no
	// mapping for yet (Task 15 fills the account map).
	WaitUnmappedAccount WaitReason = "unmapped account"
	// WaitMissingParent: a row references a row this host does not hold
	// and did not delete (see Apply).
	WaitMissingParent WaitReason = "missing parent"
	// WaitShipPending: this host tried to save a seq of its own and has
	// not marked it shipped (a crash between the save and the mark): its
	// changes may already have a relay order the peer compared against,
	// so no owner-state row merges until Ship marks it (order.go).
	WaitShipPending WaitReason = "ship pending"
)

// ApplyResult is Apply's outcome: Applied (now or before: a repeat) or
// Waiting, never both. Skipped counts rows the merge rule, a OneWay or
// non-journal table, or a deleted parent left out.
type ApplyResult struct {
	Applied bool
	Waiting WaitReason
	Skipped int
}

// AccountState is what a workspace account key is on this host.
type AccountState int

const (
	// AccountUnmapped: never mapped here; the batch waits
	// (WaitUnmappedAccount) until the account is signed in and verified.
	AccountUnmapped AccountState = iota
	// AccountMapped: mapped to a live local account.
	AccountMapped
	// AccountGone: mapped once, and the local account was since removed,
	// purged or repurposed (it now holds another identity): the rows
	// naming it are dropped with a note until a re-login maps it again
	// (spec §6.3).
	AccountGone
)

// AccountMapper resolves a workspace account key (spec §5.1, a record's
// account directory names it: BatchAccount) to this host's account of
// source. Apply calls it inside its write transaction, with q that
// transaction, so an account purge or removal that committed before it is
// seen and one after it waits for it. err is a read failure: Apply stops
// with it (the next pull tries again), never a wait or a drop.
// accounts.Mapper implements it over handback_account_map.
type AccountMapper interface {
	Resolve(ctx context.Context, q RowQuerier, source, accountKey string) (int64, AccountState, error)
}

// ApplyHost names the receiving host and the workspace's primary.
type ApplyHost struct {
	// Self is this host's id: a (host, origin_id) key naming it is this
	// host's own row coming back.
	Self string
	// Primary is the primary host's id: it wins a merge tie (P17 (a)).
	Primary string
	// RecipeDir is the folder this host's personal recipe files live in
	// (canonical, as the indexer keys paths), set on the AOH only: there
	// the config record writes the primary's recipe files (Task 22), so an
	// owner recipe the AOH lacks is inserted at its file in RecipeDir.
	// "" on the primary, whose recipes come from its own files: an owner
	// recipe it lacks was deleted there and is skipped ('task21').
	RecipeDir string
}

const stageApplyRow = "apply-row" // Apply, before each row

// Apply applies one batch of a peer's journal (spec §6.3) in one write
// transaction: no network or account lookup inside it (the account check
// runs first), and the lock metrics flag one held 200 ms or more.
//
// Order: a batch applies only as the next seq of its writer and baseline
// (handback_applied); a seq at or below the applied one is a repeat and
// applies nothing (Applied, no change); a later one waits (WaitGap).
//
// No echo: the transaction inserts the handback_applying marker first and
// deletes it last, so the journal triggers log none of the rows it writes
// and the peer's own changes never ship back.
//
// Rows apply in their Order, each by its natural key in this host's form
// (localKey): an upsert updates the row, or inserts it when absent; a
// delete deletes it. Only the table's Columns are written; a host-local id
// (an "id" outside the natural key) is never written, the receiver numbers
// its own rows; a (host, origin_id) row from the peer is kept with the
// peer's host and id as (host, origin_id). On insert Fill gives the denied
// columns their value; "@recipe_path" is a built-in's "builtin:<id>", an
// owner recipe's its file in ApplyHost.RecipeDir. An owner recipe the AOH
// lacks is inserted at that path (Task 22 writes the file); one the
// primary lacks (RecipeDir "") was deleted there and is not inserted: it,
// and every row under it (its runs, outputs, state, grants), is recorded
// in handback_apply_skipped as 'task21' and the batch goes on. On the
// primary an owner recipe's update keeps its own content columns
// (recipeContentCols); a reference to an automation otherwise resolves by
// @automation_key (builtin_id, or scope and slug) to the local id, and one
// not held yet waits like any missing parent. A row whose AltKey matches a
// local row (a living output of the same automation and output_key)
// updates that row, and the owner-state merge rule (below) judges that
// row: its unshipped change wins, its relay order is the one compared and
// raised. Scrub rules apply again on receipt.
//
// References (Remap to a table) resolve through the parent's natural key
// to the local id. A parent not held is retried after the rest of the
// batch (it may come later in the same seq); then a nullable column gets
// NULL (TableSpec Remap: a parent the receiver does not hold maps to NULL),
// and a row with a NOT NULL one, when the owner deleted the parent here
// (deletedHere), is skipped as its ON DELETE CASCADE would take it; otherwise the batch
// waits (WaitMissingParent) and nothing of it applies. A parent the sender
// holds but never ships (keptLocalRef, a workbench target) leaves the
// column as it is here on update and NULL on insert; a NULL whose local
// value names this host's own unshipped parent keeps it too, as the peer
// never saw that parent to clear the link. A card's Inbox folder the primary
// no longer holds is dropped, never waited for (outputFolderGone). "@<rule>" remaps
// (calendar ids, media parents, agent action contexts) apply as shipped
// until Tasks 15 and 21.
//
// Merge: a JournalOwner row is skipped when this host changed it and has
// not shipped the change, or when the row already took a change later in
// relay order (order.go); a taken change records its order. Journal and
// HostScoped rows apply as they come (spec §6.3 "keyed by the source's
// natural keys so a repeated batch is a no-op"): a Journal row has one
// writer, the lease holder, and a HostScoped row has one, its host.
//
// A OneWay row from any writer but the primary is dropped (only the primary
// ships them), and so is a row of a table that never ships (Never,
// HostLocal, Config): a peer build that sends one is wrong, and the row
// must not land.
//
// Knowledge: an applied message, Gmail message or Jira issue or comment
// marks kb_dirty with the SRCDEL-03 keys (kbMark); main's own triggers
// mark only some edits and deletes.
//
// A bad row never wedges its writer: each row runs under a savepoint, and
// a row the database refuses (a constraint it breaks, a value it cannot
// take: rowError) is rolled back alone, recorded in handback_apply_skipped
// ('row_error', the error as detail) and counted Skipped; the rest of the
// batch applies. A FOREIGN KEY failure is no row_error but a parent not
// held (a reference the remap does not cover): that row waits like one. A row whose NOT NULL parent this host does not hold keeps
// the batch waiting, but only for so long: once a resend of the seq was
// asked (b.ResendAskedAt) and OrphanAfter of relay time passed since the
// ask (orphanSkipDue), the orphans are recorded ('orphan') and skipped
// and the rest applies. That bound also covers a parent the owner deleted
// here whose delete Prune already dropped from handback_log (deletedHere
// no longer sees it).
//
// Failure: a crash, a closed host or any other error before the commit
// (the host closed mid-batch, an I/O error) rolls everything back, marker
// and skip records included: nothing of the batch, no applied_seq, no
// order. The next pull applies the batch again from the start. A marker
// found at startup is ClearStaleMarker's.
//
// Writers: handback_applied and handback_apply_skipped have one writer,
// Apply, and Apply runs on the
// host runner only, one batch at a time; the write transaction serialises
// it against everything else. Prune reads it (the peer's applied record).
func Apply(ctx context.Context, d *sql.DB, h ApplyHost, b Batch, accts AccountMapper) (ApplyResult, error) {
	switch {
	case b.Format > Format:
		return ApplyResult{}, fmt.Errorf("aoh journal: batch format %d is newer than this build's %d", b.Format, Format)
	case b.Host == "" || b.Host == h.Self:
		return ApplyResult{}, fmt.Errorf("aoh journal: batch from host %q: not a peer's", b.Host)
	case b.SeqFrom == 0 || b.SeqTo < b.SeqFrom:
		return ApplyResult{}, fmt.Errorf("aoh journal: batch seqs %d..%d", b.SeqFrom, b.SeqTo)
	}
	rows := slices.Clone(b.Rows)
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Order < rows[j].Order })

	shipApplyMu.Lock()
	defer shipApplyMu.Unlock()
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %w", b.Host, b.SeqFrom, err)
	}
	defer func() { _ = tx.Rollback() }()
	var applied int64
	switch err := tx.QueryRowContext(ctx, `SELECT applied_seq FROM handback_applied WHERE writer_host = ? AND baseline_id = ?`,
		b.Host, b.BaselineID).Scan(&applied); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %w", b.Host, b.SeqFrom, err)
	}
	switch {
	case b.SeqTo <= uint64(applied):
		return ApplyResult{Applied: true}, nil
	case b.SeqFrom > uint64(applied)+1:
		return ApplyResult{Waiting: WaitGap}, nil
	}
	// Accounts after the replay check (a seq applied once is a no-op even
	// when the account map has since lost one of its accounts) and inside
	// the write transaction: the account map and the account rows are read
	// through tx, so a purge, a removal or a Verify either committed before
	// (and is seen) or waits for this commit.
	tr, err := translateAccounts(ctx, tx, b, rows, accts)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %w", b.Host, b.SeqFrom, err)
	}
	rows = tr.rows
	if len(tr.stalls) > 0 {
		if err := recordStalls(ctx, tx, b.Host, tr.stalls); err != nil {
			return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %w", b.Host, b.SeqFrom, err)
		}
		if err := tx.Commit(); err != nil {
			return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %w", b.Host, b.SeqFrom, err)
		}
		log.Printf("aoh journal: %s seq %d waits: %d account(s) it names are not mapped here (WaitUnmappedAccount)", b.Host, b.SeqFrom, len(tr.stalls))
		return ApplyResult{Waiting: WaitUnmappedAccount}, nil
	}
	if pending, err := shipPending(ctx, tx, rows); err != nil || pending != 0 {
		if err != nil {
			return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %w", b.Host, b.SeqFrom, err)
		}
		// Once per Apply call. The wait lasts only while Ship keeps
		// failing on that seq; the runner (Task 16) surfaces a
		// WaitShipPending that persists, no time bound here.
		log.Printf("aoh journal: %s seq %d waits for this host's seq %d to be marked shipped (WaitShipPending)", b.Host, b.SeqFrom, pending)
		return ApplyResult{Waiting: WaitShipPending}, nil
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_applying (id) VALUES (1)`); err != nil {
		return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: setting the marker: %w", b.Host, b.SeqFrom, err)
	}
	cache := &stmtCache{tx: tx}
	defer cache.close()
	a := &applier{tx: cache, h: h, b: b, notNull: notNullCols{}}
	res := ApplyResult{Applied: true, Skipped: tr.dropped}
	// Rounds: a row whose parent is not held yet is retried after the rest
	// (the parent may come later in the batch); a round without progress
	// is followed by a final one (deletedHere, nullable parents to NULL),
	// and progress there opens ordinary rounds again.
	pending, final := rows, false
	for len(pending) > 0 {
		var later []Row
		progress := false
		for _, r := range pending {
			stage(stageApplyRow)
			out, err := a.tryRow(ctx, r, final)
			if err != nil {
				return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %s: %w", b.Host, b.SeqFrom, r.Table, err)
			}
			switch out {
			case rowApplied:
				progress = true
			case rowSkipped:
				progress = true
				res.Skipped++
			case rowParentMissing:
				later = append(later, r)
			}
		}
		pending = later
		if progress {
			final = false
			continue
		}
		if final {
			break
		}
		final = true
	}
	if len(pending) > 0 && !orphanSkipDue(b) {
		log.Printf("aoh journal: %s seq %d waits: a %s row references a row this host does not hold", b.Host, b.SeqFrom, pending[0].Table)
		return ApplyResult{Waiting: WaitMissingParent}, nil
	}
	for _, r := range pending {
		log.Printf("aoh journal: %s seq %d: a %s row's parent never came; skipped", b.Host, b.SeqFrom, r.Table)
		if err := a.skip(ctx, r, skipOrphan, ""); err != nil {
			return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %s: %w", b.Host, b.SeqFrom, r.Table, err)
		}
		res.Skipped++
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_applied (writer_host, baseline_id, applied_seq) VALUES (?1, ?2, ?3)
		ON CONFLICT (writer_host, baseline_id) DO UPDATE SET applied_seq = excluded.applied_seq`,
		b.Host, b.BaselineID, int64(b.SeqTo)); err != nil {
		return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: recording it: %w", b.Host, b.SeqFrom, err)
	}
	// Every account of this writer's seq mapped: its earlier stall is over.
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_account_stall WHERE writer_host = ?`, b.Host); err != nil {
		return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: clearing its account stall: %w", b.Host, b.SeqFrom, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_applying`); err != nil {
		return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: clearing the marker: %w", b.Host, b.SeqFrom, err)
	}
	if err := tx.Commit(); err != nil {
		return ApplyResult{}, fmt.Errorf("aoh journal: applying %s seq %d: %w", b.Host, b.SeqFrom, err)
	}
	return res, nil
}

// OrphanAfter is how long, in relay time from the resend ask, a batch
// waits on a missing NOT NULL parent before its orphans are skipped.
const OrphanAfter = time.Hour

// orphanSkipDue reports whether b's orphans may be skipped: a resend was
// asked and OrphanAfter of relay time passed since the ask. Counting from
// the save instead would skip at once on a seq saved long ago (a host back
// after days), before the resend had any time to land. No relay time or no
// ask, no skip.
func orphanSkipDue(b Batch) bool {
	return !b.ResendAskedAt.IsZero() && !b.RelayNow.IsZero() && b.RelayNow.Sub(b.ResendAskedAt) > OrphanAfter
}

// recipeContentCols are an owner recipe's columns the primary derives from
// its own recipe file (db.UpsertAutomationIndex, MarkAutomationsRemovedExcept)
// or from the owner's confirm: the primary's own, never taken from the AOH.
// slug and scope are the natural key; enabled and the due times stay last
// writer wins.
var recipeContentCols = []string{
	"name", "trigger_kind", "trigger_spec", "missed_policy", "concurrency",
	"budget_tokens", "budget_minutes", "pause_timeout_hours", "permissions_json", "outputs_json", "inputs_json",
	"recipe_text", "content_hash", "approval_hash", "confirmed_hash", "parse_error", "removed_at",
}

// handback_apply_skipped reasons. 'task21': an owner recipe the primary
// lacks (ApplyHost.RecipeDir), and every row under it.
const (
	skipTask21   = "task21"
	skipRowError = "row_error"
	skipOrphan   = "orphan"
)

// tryRow runs row under a savepoint: a row that applies or is skipped is
// kept; one left for a later round, or that fails, is rolled back to the
// savepoint (no partial write, no kb_dirty mark of it). A rowError is
// recorded and the row skipped; any other error ends the batch.
func (a *applier) tryRow(ctx context.Context, r Row, final bool) (rowOutcome, error) {
	if _, err := a.tx.ExecContext(ctx, `SAVEPOINT aoh_row`); err != nil {
		return 0, err
	}
	out, err := a.row(ctx, r, final)
	if err == nil && out != rowParentMissing {
		_, err := a.tx.ExecContext(ctx, `RELEASE aoh_row`)
		return out, err
	}
	if _, rbErr := a.tx.ExecContext(ctx, `ROLLBACK TO aoh_row`); rbErr != nil {
		return 0, errors.Join(err, rbErr)
	}
	if _, rbErr := a.tx.ExecContext(ctx, `RELEASE aoh_row`); rbErr != nil {
		return 0, errors.Join(err, rbErr)
	}
	if err == nil {
		return out, nil
	}
	if r.Op == "upsert" && foreignKeyError(err) {
		// A parent the remap does not see (a FOREIGN KEY to a table that
		// is no Remap parent: channel_settings to channels) is not held
		// here yet: the row waits like any missing parent, rolled back
		// alone, and only past the orphan bound is it skipped as
		// 'orphan' (Apply). Never a row_error: the parent may still come.
		// A deletion refused by a FOREIGN KEY is different (below).
		return rowParentMissing, nil
	}
	if r.Op == "delete" && foreignKeyError(err) && !final {
		// Children hold the row: the batch may delete them later in its
		// order (a calendar's delete before its events'), so the row is
		// retried in the next round of this batch. In the final round it
		// is a row_error (below): children only this host holds, with no
		// later record bound to take them away, would hold the seq for
		// nothing, so it never waits across seqs (no orphan/resend path).
		// A crash mid-batch rolls the whole Apply back; it runs again.
		return rowParentMissing, nil
	}
	if !rowError(err) {
		return 0, err
	}
	log.Printf("aoh journal: %s seq %d: a %s row was refused (%v); skipped", a.b.Host, a.b.SeqFrom, r.Table, err)
	if err := a.skip(ctx, r, skipRowError, err.Error()); err != nil {
		return 0, err
	}
	return rowSkipped, nil
}

// rowError reports whether err is the database refusing one row's values
// (a constraint, a type mismatch, a value too big), not the host failing.
func rowError(err error) bool {
	var e sqlcipher.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case sqlcipher.ErrConstraint, sqlcipher.ErrMismatch, sqlcipher.ErrTooBig, sqlcipher.ErrRange:
		return true
	}
	return false
}

// foreignKeyError reports whether err is a FOREIGN KEY constraint failure.
func foreignKeyError(err error) bool {
	var e sqlcipher.Error
	return errors.As(err, &e) && e.ExtendedCode == sqlcipher.ErrConstraintForeignKey
}

// skip records a row Apply did not write in handback_apply_skipped, with
// the row's own account as this host numbers it (the rows were translated
// before), so an account purge here (PURGE-02, by local account) takes the
// record too.
func (a *applier) skip(ctx context.Context, r Row, reason, detail string) error {
	nkey, _, err := compactJSON(r.NKey)
	if err != nil {
		nkey = string(r.NKey)
	}
	source, id, err := a.skippedAccount(ctx, r)
	if err != nil {
		return err
	}
	if _, err := a.tx.ExecContext(ctx, `INSERT INTO handback_apply_skipped
		(writer_host, baseline_id, seq, tbl, nkey, reason, detail, account_source, account_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.b.Host, a.b.BaselineID, int64(a.b.SeqFrom), r.Table, nkey, reason, detail, source, id); err != nil {
		return fmt.Errorf("recording a skipped row: %w", err)
	}
	return nil
}

// skippedAccount is the local account a translated row names: its own
// account as the journal triggers read it (primaryAccount), a Google
// calendar event's through its calendar here.
func (a *applier) skippedAccount(ctx context.Context, r Row) (string, sql.NullInt64, error) {
	spec, ok := Spec(r.Table)
	if !ok || spec.Account == nil {
		return "", sql.NullInt64{}, nil
	}
	if spec.Account.Rules["calendar_id"] == "@calendar_account" {
		var id sql.NullInt64
		err := a.tx.QueryRowContext(ctx, `SELECT account_id FROM calendar_calendars WHERE id = ?`, asText(r.Cols["calendar_id"])).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", sql.NullInt64{}, fmt.Errorf("reading a skipped row's calendar: %w", err)
		}
		if !id.Valid {
			return "", sql.NullInt64{}, nil
		}
		return "google", id, nil
	}
	src, id, ok := primaryAccount(spec, r.Cols)
	if !ok {
		return "", sql.NullInt64{}, nil
	}
	return src, sql.NullInt64{Int64: id, Valid: true}, nil
}

type rowOutcome int

const (
	rowApplied rowOutcome = iota
	rowSkipped
	rowParentMissing
)

type applier struct {
	tx      dbtx
	h       ApplyHost
	b       Batch
	notNull notNullCols
}

// row applies one row. final: the last round, where a missing NOT NULL
// parent the owner deleted here skips the row.
func (a *applier) row(ctx context.Context, r Row, final bool) (rowOutcome, error) {
	if r.Op == opProject {
		return a.project(ctx, r)
	}
	spec, ok := Spec(r.Table)
	if !ok || (spec.Class != Journal && spec.Class != JournalOwner && spec.Class != HostScoped) {
		log.Printf("aoh journal: %s seq %d carries a %s row, a table that never ships; dropped", a.b.Host, a.b.SeqFrom, r.Table)
		return rowSkipped, nil
	}
	if spec.OneWay && a.b.Host != a.h.Primary {
		log.Printf("aoh journal: %s seq %d carries a %s row, which only the primary ships; dropped", a.b.Host, a.b.SeqFrom, r.Table)
		return rowSkipped, nil
	}
	if r.Op != "upsert" && r.Op != "delete" {
		return 0, fmt.Errorf("unknown op %q", r.Op)
	}
	key, ok, err := localKey(ctx, a.tx, a.h.Self, spec, r.NKey)
	if err != nil {
		return 0, err
	}
	if !ok {
		if r.Op == "delete" {
			return rowSkipped, nil // its parent is gone here, and with it the row
		}
		return a.parentMissing(ctx, spec, r, final)
	}
	if left, err := leftWhere(ctx, a.tx, r.Table, spec, key); err != nil {
		return 0, err
	} else if left {
		// Counted in Skipped; not recorded in handback_apply_skipped,
		// whose reasons only mark rows a later child must follow.
		log.Printf("aoh journal: %s seq %d: a %s %s skipped: the row left this table's shared set here", a.b.Host, a.b.SeqFrom, r.Table, r.Op)
		return rowSkipped, nil
	}
	// mergeKey is the local row the change lands on: the key's, or, when
	// the key finds no row here, the row its AltKey matches (upsert then
	// updates that one), so the merge rule judges the row actually written.
	mergeKey := key
	if spec.Class == JournalOwner {
		if k, ok, err := a.altKeyRow(ctx, spec, r, key); err != nil {
			return 0, err
		} else if ok {
			mergeKey = k
		}
		if busy, err := unshippedChange(ctx, a.tx, r.Table, mergeKey); err != nil || busy {
			return rowSkipped, err
		}
		later, err := laterThanKept(ctx, a.tx, r.Table, mergeKey, a.b.RecordSeq[r.AcctTag], r.Order, a.b.Host, a.h.Primary)
		if err != nil || !later {
			return rowSkipped, err
		}
	}
	if err := kbMark(ctx, a.tx, r.Table, spec, key); err != nil {
		return 0, err
	}
	if r.Op == "delete" {
		// The peer's copy of a cursor row (#3135, watermark.go): none.
		if err := recordAppliedCursor(ctx, a.tx, r.Table, spec, key, nil, true); err != nil {
			return 0, err
		}
		q := fmt.Sprintf("DELETE FROM %s WHERE %s", quoteIdent(r.Table), keyMatch(spec))
		if _, err := a.tx.ExecContext(ctx, q, key); err != nil {
			return 0, fmt.Errorf("deleting: %w", err)
		}
	} else {
		out, err := a.upsert(ctx, spec, r, key, final)
		if err != nil || out != rowApplied {
			return out, err
		}
		if err := kbMark(ctx, a.tx, r.Table, spec, key); err != nil {
			return 0, err
		}
		if err := recordAppliedCursor(ctx, a.tx, r.Table, spec, key, r.Cols, false); err != nil {
			return 0, err
		}
	}
	if spec.Class == JournalOwner {
		return rowApplied, recordOrder(ctx, a.tx, r.Table, mergeKey, a.b.RecordSeq[r.AcctTag], r.Order)
	}
	return rowApplied, nil
}

// project merges a projection row's watermarks onto this host's account
// row (its id already translated) or the workspace row: ProjectCursors.
func (a *applier) project(ctx context.Context, r Row) (rowOutcome, error) {
	if _, ok := ProjectionFor(r.Table); !ok {
		log.Printf("aoh journal: %s seq %d carries a projection of %s, which has none; dropped", a.b.Host, a.b.SeqFrom, r.Table)
		return rowSkipped, nil
	}
	var id int64
	if r.Table != "workspace" {
		v, err := sqlArg(r.Cols["id"])
		if err != nil {
			return 0, err
		}
		n, ok := v.(int64)
		if !ok {
			return 0, fmt.Errorf("a %s projection with no account id", r.Table)
		}
		id = n
	}
	if err := ProjectCursors(ctx, a.tx, r.Table, id, r.Cols); err != nil {
		return 0, err
	}
	return rowApplied, nil
}

// leftWhere says whether this host holds the row named by key but it no
// longer meets the table's Where (a target moved into a workbench since the
// peer last saw it): the peer's write was to a row this host stopped
// sharing, so it is skipped and this host's row stays. Writers: this host's
// edit that moved the row out wins over a peer edit of the shared copy; if
// the row comes back into the Where, its next local change ships it again.
func leftWhere(ctx context.Context, tx dbtx, table string, spec TableSpec, key string) (bool, error) {
	if spec.Where == "" {
		return false, nil
	}
	var left bool
	q := fmt.Sprintf("SELECT EXISTS (SELECT 1 FROM %s WHERE %s AND NOT (%s))", quoteIdent(table), keyMatch(spec), spec.Where)
	if err := tx.QueryRowContext(ctx, q, key).Scan(&left); err != nil {
		return false, fmt.Errorf("checking the row against the Where: %w", err)
	}
	return left, nil
}

// parentMissing decides a row whose NOT NULL reference (or remapped key
// column) names a row not held: retried later, skipped in the last round
// when the owner deleted that parent here, else the batch waits.
func (a *applier) parentMissing(ctx context.Context, spec TableSpec, r Row, final bool) (rowOutcome, error) {
	if !final {
		return rowParentMissing, nil
	}
	for c, p := range spec.Remap {
		var ref json.RawMessage
		if _, ok := remapParent(spec, c); ok && refApplies(spec, c, r.Cols) {
			var err error
			if ref, err = a.refOf(spec, r, c); err != nil {
				return 0, err
			}
		} else {
			e, ok, err := embeddedRefOf(spec, r, c)
			if err != nil {
				return 0, err
			}
			if !ok {
				continue
			}
			p, ref = e.parent, e.key
		}
		if isKeptLocal(ref) {
			continue // a parent the sender never ships: nothing to wait for
		}
		gone, err := deletedHere(ctx, a.tx, a.h.Self, p, ref)
		if err != nil {
			return 0, err
		}
		if gone {
			return rowSkipped, nil
		}
		if waits, err := skippedForTask21(ctx, a.tx, p, ref); err != nil || waits {
			if err == nil {
				err = a.skip(ctx, r, skipTask21, "its "+p+" row is an owner recipe the primary lacks")
			}
			return rowSkipped, err
		}
	}
	return rowParentMissing, nil
}

// skippedForTask21 says whether the parent row named by the shipped key
// was skipped as 'task21' (an owner recipe the primary lacks, or a row
// under one): the rows under it are skipped too, so they never wedge the
// batch. They are never asked for again: the recipe is gone on the primary.
// Older 'task21' rows on an AOH come from pre-Task-21 builds only, which
// never shipped, so nothing resends them either.
func skippedForTask21(ctx context.Context, tx dbtx, parent string, ref json.RawMessage) (bool, error) {
	if len(ref) == 0 || string(ref) == "null" || isKeptLocal(ref) {
		return false, nil
	}
	key, _, err := compactJSON(ref)
	if err != nil {
		return false, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM handback_apply_skipped WHERE tbl = ? AND nkey = ? AND reason = ?`, parent, key, skipTask21).Scan(&n); err != nil {
		return false, fmt.Errorf("reading the skipped %s rows: %w", parent, err)
	}
	return n > 0, nil
}

// refOf is the shipped reference of column c: from the key for a key
// column, else from the row's columns.
func (a *applier) refOf(spec TableSpec, r Row, c string) (json.RawMessage, error) {
	if i := slices.Index(spec.NaturalKey, c); i >= 0 && !hostOrigin(spec) && !automationKey(spec) {
		var elems []json.RawMessage
		if err := json.Unmarshal(r.NKey, &elems); err != nil || len(elems) <= i {
			return nil, fmt.Errorf("malformed key")
		}
		return elems[i], nil
	}
	return refJSON(r.Cols[c])
}

// refValue resolves reference column c's shipped value v to this host's id
// of its parent p. missing: the parent is not held (it may come later in
// the batch, or the row waits); keep: the column's UPDATE assignment when
// it is not the value ("-" leaves it out, else an SQL expression).
func (a *applier) refValue(ctx context.Context, p, c string, v any, notNull, final bool) (val any, keep string, missing bool, err error) {
	ref, err := refJSON(v)
	if err != nil {
		return nil, "", false, err
	}
	if isKeptLocal(ref) {
		// The sender holds the parent but never ships it: keep this
		// host's value; an insert has none, so NULL.
		return nil, "-", notNull, nil
	}
	id, err := resolveRef(ctx, a.tx, a.h.Self, p, ref)
	switch {
	case errors.Is(err, errParentMissing) && (notNull || !final):
		// Not held yet: the parent may come later in the batch.
		return nil, "", true, nil
	case errors.Is(err, errParentMissing):
		// A nullable parent neither held nor in the batch: NULL. A later
		// seq that brings the parent does not re-link the row (cross-seq
		// re-link: Task 17).
		id = sql.NullInt64{}
	case err != nil:
		return nil, "", false, fmt.Errorf("column %s: %w", c, err)
	}
	if id.Valid {
		return id.Int64, "", false, nil
	}
	if w := Tables[p].Where; w != "" {
		// A NULL from a peer that never saw this host's parent outside
		// the Where (a workbench target): keep that link; the peer cannot
		// have cleared it.
		return nil, fmt.Sprintf("CASE WHEN %[1]s IN (SELECT id FROM %[2]s WHERE NOT (%[3]s)) THEN %[1]s ELSE NULL END", quoteIdent(c), quoteIdent(p), w), false, nil
	}
	return nil, "", false, nil
}

// keyElem is one element of a shipped natural key as a column value.
func keyElem(raw json.RawMessage) (any, error) {
	var v any
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return nil, fmt.Errorf("malformed key: %w", err)
	}
	return v, nil
}

// updateByKey updates the row named by the key (updArgs[0]) with assign;
// with nothing to assign it only checks the row is held. done: the row is
// here, nothing to insert.
func (a *applier) updateByKey(ctx context.Context, spec TableSpec, table string, assign []string, updArgs []any) (bool, error) {
	if len(assign) == 0 {
		var n int
		q := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s", quoteIdent(table), keyMatch(spec))
		err := a.tx.QueryRowContext(ctx, q, updArgs[0]).Scan(&n)
		return n > 0, err
	}
	q := fmt.Sprintf("UPDATE %s SET %s WHERE %s", quoteIdent(table), strings.Join(assign, ", "), keyMatch(spec))
	res, err := a.tx.ExecContext(ctx, q, updArgs...)
	if err != nil {
		return false, fmt.Errorf("updating: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// upsert updates the row named by key, or inserts it.
func (a *applier) upsert(ctx context.Context, spec TableSpec, r Row, key string, final bool) (rowOutcome, error) {
	notNull, err := a.notNull.of(ctx, a.tx, r.Table)
	if err != nil {
		return 0, err
	}
	var cols []string
	var vals []any
	set := func(c string, v any) {
		cols = append(cols, c)
		vals = append(vals, v)
	}
	// keep: a column's UPDATE assignment other than its value: "-" leaves
	// it out, else an SQL expression.
	keep := map[string]string{}
	keyIdx := map[string]int{}
	for i, c := range spec.NaturalKey {
		keyIdx[c] = i
	}
	var keyElems []json.RawMessage
	if err := json.Unmarshal([]byte(key), &keyElems); err != nil {
		return 0, fmt.Errorf("malformed key: %w", err)
	}
	for _, c := range spec.Columns {
		v, shipped := r.Cols[c]
		switch {
		case hostOrigin(spec) && (c == "id" || c == "host" || c == "origin_id"):
			continue // from the key below
		case automationKey(spec) && c == "id":
			continue // host-local
		case c == "id" && !slices.Contains(spec.NaturalKey, "id"):
			continue // host-local: the receiver numbers its own rows
		case !shipped:
			continue
		case c == "host" && hostColumnTables[r.Table]:
			// A writer ships only its own rows (an empty host): the row
			// is stored under the writer's host, so it never ships
			// back and a local prune of it journals nothing (llm_calls).
			v = a.b.Host
		}
		if i, ok := keyIdx[c]; ok && !automationKey(spec) {
			// the key in local form (a remapped key column resolved)
			if v, err = keyElem(keyElems[i]); err != nil {
				return 0, err
			}
		} else if p, ok := remapParent(spec, c); ok && refApplies(spec, c, r.Cols) {
			var k string
			var missing bool
			v, k, missing, err = a.refValue(ctx, p, c, v, notNull[c], final)
			switch {
			case err != nil:
				return 0, err
			case missing:
				return a.parentMissing(ctx, spec, r, final)
			case k == "-":
				keep[c] = k
				set(c, nil)
				continue
			case k != "":
				keep[c] = k
			}
		} else if ev, out, done, err := a.embeddedColumn(ctx, spec, r, c, v, keep, final); done {
			return out, err
		} else {
			v = ev
		}
		if rule, ok := spec.Scrub[c]; ok {
			if v, err = scrubValue(rule, v); err != nil {
				return 0, err
			}
		}
		arg, err := sqlArg(v)
		if err != nil {
			return 0, fmt.Errorf("column %s: %w", c, err)
		}
		if gone, err := a.outputFolderGone(ctx, r.Table, c, arg); err != nil {
			return 0, err
		} else if gone {
			keep[c], arg = "-", nil
		}
		set(c, arg)
	}
	a.keepOwnRecipeContent(r, keep)
	var assign []string
	updArgs := []any{key}
	for i, c := range cols {
		switch k := keep[c]; k {
		case "-":
		case "":
			updArgs = append(updArgs, vals[i])
			assign = append(assign, fmt.Sprintf("%s = ?%d", quoteIdent(c), len(updArgs)))
		default:
			assign = append(assign, fmt.Sprintf("%s = %s", quoteIdent(c), k))
		}
	}
	if done, err := a.updateByKey(ctx, spec, r.Table, assign, updArgs); err != nil || done {
		return rowApplied, err
	}
	if done, err := a.updateByAltKey(ctx, spec, r.Table, cols, vals, assign, updArgs); err != nil || done {
		return rowApplied, err
	}
	recipePath, skipped, err := a.recipePath(ctx, r)
	if err != nil || skipped {
		return rowSkipped, err
	}
	// Absent: insert, with the (host, origin_id) key and the Fill values.
	if hostOrigin(spec) {
		var ko []any
		d := json.NewDecoder(strings.NewReader(key))
		d.UseNumber()
		if err := d.Decode(&ko); err != nil {
			return 0, fmt.Errorf("malformed key: %w", err)
		}
		if len(ko) == 1 { // this host's own row, deleted here meanwhile: back under its id
			id, err := sqlArg(ko[0])
			if err != nil {
				return 0, err
			}
			set("id", id)
		} else {
			o, err := sqlArg(ko[1])
			if err != nil {
				return 0, err
			}
			set("host", ko[0])
			set("origin_id", o)
		}
	}
	for c, f := range spec.Fill {
		if slices.Contains(cols, c) {
			continue
		}
		v, err := fillValue(f, recipePath)
		if err != nil {
			return 0, fmt.Errorf("%w for %s", err, c)
		}
		set(c, v)
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = quoteIdent(c)
	}
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", quoteIdent(r.Table), strings.Join(quoted, ", "), placeholders(len(cols)))
	if _, err := a.tx.ExecContext(ctx, q, vals...); err != nil {
		return 0, fmt.Errorf("inserting: %w", err)
	}
	return rowApplied, nil
}

// fillValue is the value a Fill rule f gives a column of an inserted row.
func fillValue(f, recipePath string) (any, error) {
	switch f {
	case "NULL":
		return nil, nil
	case "''":
		return "", nil
	case "@recipe_path":
		return recipePath, nil
	}
	return nil, fmt.Errorf("unknown Fill %q", f)
}

// outputFolderGone reports whether id, the shipped value of column c, is the
// Inbox folder of a card and the primary, which owns the folder tree, does
// not hold that folder: it was deleted after the peer placed the card, so
// waiting for it would hold the batch up for nothing. A new card is then
// inserted with no folder of its own (its automation's route, else the
// root). One already here keeps the folder it has here: the one the delete
// moved it to (FOLDER-01), or, for a living card the peer rewrote into the
// deleted folder, the one it was in before that rewrite. On the AOH a
// missing folder may still come with the config record, so the
// row waits for it as for any parent (tryRow).
func (a *applier) outputFolderGone(ctx context.Context, table, c string, id any) (bool, error) {
	if table != "automation_outputs" || c != "folder_id" || id == nil || a.h.Self != a.h.Primary {
		return false, nil
	}
	var held bool
	if err := a.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM inbox_folders WHERE id = ?)`, id).Scan(&held); err != nil {
		return false, fmt.Errorf("reading a card's inbox folder: %w", err)
	}
	return !held, nil
}

// ownerRecipe reports whether r is an owner recipe's automations row (no
// builtin_id).
func ownerRecipe(r Row) bool {
	b, _ := r.Cols["builtin_id"].(string)
	return r.Table == "automations" && b == ""
}

// keepOwnRecipeContent leaves an owner recipe's content columns out of an
// update on the primary (RecipeDir ""): its owner recipes come from its own
// files and the owner's confirm, so an AOH change of one (its due times)
// applies without the AOH's copy of the content, and an oversize stand-in
// (Task 22) or an AOH-side parse never overwrites it.
func (a *applier) keepOwnRecipeContent(r Row, keep map[string]string) {
	if a.h.RecipeDir != "" || !ownerRecipe(r) {
		return
	}
	for _, c := range recipeContentCols {
		keep[c] = "-"
	}
}

// recipePath is the "@recipe_path" Fill of an automations row this host
// lacks: a built-in's "builtin:<id>" (db.UpsertBuiltinAutomation); an
// owner recipe's its file in RecipeDir on the AOH (the config record
// writes the primary's files there, Task 22), named as the indexer names
// it. The primary never inserts an owner recipe: its recipes come from its
// own files, so one it lacks was deleted there; it is recorded as
// 'task21' (skipped true), and the rows under it are skipped too
// (parentMissing). 'task21' rows of pre-Task-21 builds (skipped on the AOH
// too) are not resent: those builds never shipped. A slug that is no file
// stem is a row_error (skipped true).
func (a *applier) recipePath(ctx context.Context, r Row) (path string, skipped bool, err error) {
	if r.Table != "automations" {
		return "", false, nil
	}
	if !ownerRecipe(r) {
		b, _ := r.Cols["builtin_id"].(string)
		return "builtin:" + b, false, nil
	}
	if a.h.RecipeDir == "" {
		return "", true, a.skip(ctx, r, skipTask21, "an owner recipe the primary lacks (its file was deleted there)")
	}
	slug, _ := r.Cols["slug"].(string)
	if !automations.ValidSlug(slug) {
		log.Printf("aoh journal: %s seq %d: an owner recipe whose slug is no recipe file name; skipped", a.b.Host, a.b.SeqFrom)
		return "", true, a.skip(ctx, r, skipRowError, "an owner recipe slug that is no recipe file name")
	}
	return filepath.Join(a.h.RecipeDir, automations.RecipeFileName(slug)), false, nil
}

// altKeyRow returns the local natural key (as the log and
// handback_row_order spell it, nkeyExpr) of the row an upsert would update
// by AltKey: only when the table has one, the key finds no row here and
// every AltKey value of the shipped row is set and resolves. A reference
// not held yet is no match (the row then waits or inserts as before). It
// only reads, inside Apply's transaction: a crash rolls nothing half-way,
// and the writers of the matched row (the local owner's edits, Apply) are
// ordered by the merge rule on this key like any other.
func (a *applier) altKeyRow(ctx context.Context, spec TableSpec, r Row, key string) (string, bool, error) {
	if len(spec.AltKey) == 0 || r.Op != "upsert" {
		return "", false, nil
	}
	var n int
	if err := a.tx.QueryRowContext(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s", quoteIdent(r.Table), keyMatch(spec)), key).Scan(&n); err != nil {
		return "", false, fmt.Errorf("reading the row of the key: %w", err)
	}
	if n > 0 {
		return "", false, nil
	}
	var args []any
	conds := make([]string, 0, len(spec.AltKey))
	for _, c := range spec.AltKey {
		v, shipped := r.Cols[c]
		if !shipped || v == nil {
			return "", false, nil
		}
		if p, ok := remapParent(spec, c); ok {
			ref, err := refJSON(v)
			if err != nil {
				return "", false, err
			}
			id, err := resolveRef(ctx, a.tx, a.h.Self, p, ref)
			switch {
			case errors.Is(err, errParentMissing):
				return "", false, nil
			case err != nil:
				return "", false, fmt.Errorf("column %s: %w", c, err)
			case !id.Valid:
				return "", false, nil
			}
			v = id.Int64
		}
		arg, err := sqlArg(v)
		if err != nil {
			return "", false, fmt.Errorf("column %s: %w", c, err)
		}
		if arg == nil {
			return "", false, nil
		}
		args = append(args, arg)
		conds = append(conds, fmt.Sprintf("t.%s = ?%d", quoteIdent(c), len(args)))
	}
	var k string
	q := fmt.Sprintf("SELECT %s FROM %s t WHERE %s LIMIT 1", nkeyExpr(spec, "t"), quoteIdent(r.Table), strings.Join(conds, " AND "))
	switch err := a.tx.QueryRowContext(ctx, q, args...).Scan(&k); {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("reading the row of %v: %w", spec.AltKey, err)
	}
	return k, true, nil
}

// updateByAltKey updates the local row of the shipped row's AltKey, when
// the table has one and every AltKey value is set: true when one was
// updated. The UPDATE leaves the local row's natural key as it is.
func (a *applier) updateByAltKey(ctx context.Context, spec TableSpec, table string, cols []string, vals []any, assign []string, updArgs []any) (bool, error) {
	if len(spec.AltKey) == 0 || len(assign) == 0 {
		return false, nil
	}
	args := slices.Clone(updArgs)
	conds := make([]string, 0, len(spec.AltKey))
	for _, c := range spec.AltKey {
		i := slices.Index(cols, c)
		if i < 0 || vals[i] == nil {
			return false, nil
		}
		args = append(args, vals[i])
		conds = append(conds, fmt.Sprintf("%s = ?%d", quoteIdent(c), len(args)))
	}
	q := fmt.Sprintf("UPDATE %s SET %s WHERE %s", quoteIdent(table), strings.Join(assign, ", "), strings.Join(conds, " AND "))
	res, err := a.tx.ExecContext(ctx, q, args...)
	if err != nil {
		return false, fmt.Errorf("updating by %v: %w", spec.AltKey, err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// kbSources are the tables whose applied rows mark the knowledge index
// dirty, with the SRCDEL-03 key of a row (schema.sql's kb_dirty triggers:
// messages_kb_dirty, gmail_messages_kb_dirty, jira_comments_kb_dirty, and
// internal/kb's source keys). An idea has no trigger, but its row and its
// quotes arrive with the peer's times, which the index cursor here may have
// passed.
var kbSources = map[string][2]string{
	"ideas":         {"idea", `'idea:' || id`},
	"idea_mentions": {"idea", `'idea:' || idea_id`},
	"messages": {"slack", `CASE WHEN COALESCE(thread_ts, '') != '' THEN 'slack:thread:' || channel_id || ':' || thread_ts
		ELSE 'slack:day:' || channel_id || ':' || date(ts_unix, 'unixepoch') END`},
	"gmail_messages": {"gmail", `'gmail:' || account_id || ':' || CASE WHEN thread_id = '' THEN 'm:' || id ELSE thread_id END`},
	"jira_issues":    {"jira", `'jira:' || account_id || ':' || "key"`},
	"jira_comments":  {"jira", `'jira:' || account_id || ':' || issue_key`},
}

// kbMark marks the knowledge document of the row named by key dirty, read
// from the row as it stands: called before a write (the document the row
// leaves) and after an upsert (the one it joins).
func kbMark(ctx context.Context, tx dbtx, table string, spec TableSpec, key string) error {
	src, ok := kbSources[table]
	if !ok {
		return nil
	}
	q := fmt.Sprintf(`INSERT INTO kb_dirty (source, key) SELECT '%s', %s FROM %s WHERE %s
		ON CONFLICT (source, key) DO UPDATE SET gen = gen + 1`, src[0], src[1], quoteIdent(table), keyMatch(spec))
	if _, err := tx.ExecContext(ctx, q, key); err != nil {
		return fmt.Errorf("marking kb_dirty: %w", err)
	}
	return nil
}

// ResendAfter is how long, in relay time, a seq may wait on a gap or a
// missing record before the receiver asks for a resend (spec §6.3).
const ResendAfter = 10 * time.Minute

// ResendDue reports whether a wait that began with a record saved at
// savedAt (relay time) has lasted past ResendAfter at relayNow. Both are the
// relay's clock, so no host clock enters it.
func ResendDue(savedAt, relayNow time.Time) bool {
	return !savedAt.IsZero() && !relayNow.IsZero() && relayNow.Sub(savedAt) > ResendAfter
}
