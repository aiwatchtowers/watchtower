package journal

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"

	"watchtower/internal/db"
)

// opProject is a projection row's op: the shipped watermarks of one
// account row (its writer-local id in Cols["id"], mapped on apply) or of
// the workspace row, merged onto this host's row (ProjectCursors). The
// producers are SeedLog (the seed ships "cursors and projections", Task 17)
// and the projection triggers (ProjectionTriggerPrefix) for every later
// change.
const opProject = "project"

// ProjectCursors merges shipped watermarks onto this host's row of a
// projection table (id: the local account id; ignored for "workspace"),
// in the caller's transaction (spec §6.3 "Cursors"). Only the table's
// Projection.Columns are taken: any other column (a token, an auth state,
// a client id, a memory watermark (keepLocal), or one a newer writer
// added) is logged and dropped, never written; the rest still applies.
//
// Merge, per column, so that a watermark never moves back and a repeat is
// a no-op:
//   - a NULL, ” or 0 shipped value changes nothing;
//   - first_cycle_at: the earlier stamp stays (first write wins,
//     SetSlackFirstCycleAtOnce);
//   - email_accounts last_uid and uidvalidity move as a pair: the same
//     uidvalidity takes the larger last_uid; another one is taken only
//     when this host has none yet (0), else this host's own sync, which
//     sees the change itself, keeps its pair;
//   - every other column takes the larger value (SQLite's ordering under
//     the column's affinity: numbers numerically, RFC 3339 and dates as
//     text).
//
// Writers: this host's own syncs advance the same columns; whichever
// writes later still leaves the larger value, so the race is harmless.
// No account row here (removed, or never signed in): nothing is written.
// No workspace row here (this host's Inbox and other workspace writers
// have not run yet): the row is created first with the statement every
// workspace writer uses (db.EnsureWorkspaceRowSQL), so the first
// watermark is not dropped. That statement starts the ideas floors at
// this host's own tops, which the journalled rows of this same batch
// already reached; a projected floor is lower and would lose the merge,
// and the rows between it and the top would never be mined here or, once
// this host's floor ships back, on the peer (IDEA-01). So on a row
// created here a projected floor over a journalled table (sharedIDFloors)
// is taken as shipped, 0 included
// (the peer has mined nothing yet), and a projection of nothing but 0
// floors creates the row too; a floor not shipped keeps the top. The
// statement inserts only into an empty table, so a local writer racing it
// still leaves one row: if the row was already there, the merge above
// runs onto it unchanged (ensureWorkspaceRow).
func ProjectCursors(ctx context.Context, tx dbtx, table string, id int64, cols map[string]any) error {
	p, ok := ProjectionFor(table)
	if !ok {
		return fmt.Errorf("aoh journal: %s has no shipped watermarks", table)
	}
	names := make([]string, 0, len(cols))
	for c := range cols {
		if c == "id" {
			continue
		}
		if !slices.Contains(p.Columns, c) {
			// A writer of a newer build may ship a column this one does
			// not take; never written, and the seq still applies.
			log.Printf("aoh journal: %s.%s is not a shipped watermark here; dropped", table, c)
			continue
		}
		names = append(names, c)
	}
	sort.Strings(names)
	where, whereArgs := "id = ?", []any{id}
	if table == "workspace" {
		where, whereArgs = "1 = 1", nil
	}
	var assign []string
	var args []any
	for _, c := range names {
		v, err := sqlArg(cols[c])
		if err != nil {
			return fmt.Errorf("aoh journal: %s.%s: %w", table, c, err)
		}
		if emptyWatermark(v) {
			continue
		}
		q := quoteIdent(c)
		switch {
		case c == "first_cycle_at":
			assign = append(assign, fmt.Sprintf("%[1]s = CASE WHEN %[1]s IS NULL OR %[1]s = '' OR %[1]s > ? THEN ? ELSE %[1]s END", q))
			args = append(args, v, v)
		case table == "email_accounts" && (c == "last_uid" || c == "uidvalidity"):
			continue // as a pair, below
		default:
			assign = append(assign, fmt.Sprintf("%[1]s = CASE WHEN %[1]s IS NULL OR %[1]s < ? THEN ? ELSE %[1]s END", q))
			args = append(args, v, v)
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
			// Both from the row as it stood: a pair, compared against
			// the pair as it stands here.
			assign = append(assign,
				"last_uid = CASE WHEN uidvalidity = ? THEN MAX(last_uid, ?) WHEN uidvalidity = 0 THEN ? ELSE last_uid END",
				"uidvalidity = CASE WHEN uidvalidity = 0 THEN ? ELSE uidvalidity END")
			args = append(args, uv, lu, lu, uv)
		}
	}
	// What a peer has is the floor of a rewind after a void (watermark.go).
	acct := sql.NullInt64{Int64: id, Valid: table != "workspace"}
	if err := mergeSafe(ctx, tx, table, projectionKey(table, id), acct, projectionSource(table), cols, true); err != nil {
		return fmt.Errorf("aoh journal: projecting %s: %w", table, err)
	}
	if table == "workspace" {
		if err := ensureWorkspaceRow(ctx, tx, names, cols, len(assign) > 0); err != nil {
			return err
		}
	}
	if len(assign) == 0 {
		return nil
	}
	q := fmt.Sprintf("UPDATE %s SET %s WHERE %s", quoteIdent(table), strings.Join(assign, ", "), where)
	if _, err := tx.ExecContext(ctx, q, append(args, whereArgs...)...); err != nil {
		return fmt.Errorf("aoh journal: projecting %s: %w", table, err)
	}
	return nil
}

// sharedIDFloors are the ideas floors over journalled tables, whose ids
// are the same on both hosts (digest_topics, stream_digests): only there
// does a shipped floor say which of this host's rows are still to mine.
// ideas_transcript_floor is over meeting_transcripts, which never travel
// (AOH-03): the peer's value says nothing about this host's ids, so it
// keeps this host's top and the larger-wins merge.
var sharedIDFloors = []string{"ideas_digest_floor", "ideas_stream_digest_floor"}

// hostLocalFloors are the projected workspace columns over a table that
// never travels: their ids are this host's own, so a peer's value is no
// floor here. ProjectCursors merges them larger-wins; the rewind after a
// void (rewindKey) leaves them alone (#3137, IDEA-01): lowering one would
// mine this host's old meetings again.
var hostLocalFloors = []string{"ideas_transcript_floor"}

// ensureWorkspaceRow creates the workspace row before a workspace
// projection merges onto it (see ProjectCursors), when the projection
// carries anything: a watermark to merge (merging) or a shipped
// sharedIDFloors floor, 0 included. On a row it created it sets those
// floors as shipped, in place of this host's tops.
func ensureWorkspaceRow(ctx context.Context, tx dbtx, names []string, cols map[string]any, merging bool) error {
	var set []string
	var args []any
	for _, c := range names {
		if !slices.Contains(sharedIDFloors, c) {
			continue
		}
		v, _ := sqlArg(cols[c]) // checked by the caller
		// 0 is a floor here: the peer has mined nothing yet.
		if v == nil || v == "" {
			continue
		}
		set = append(set, quoteIdent(c)+" = ?")
		args = append(args, v)
	}
	if !merging && len(set) == 0 {
		return nil
	}
	res, err := tx.ExecContext(ctx, db.EnsureWorkspaceRowSQL)
	if err != nil {
		return fmt.Errorf("aoh journal: creating the workspace row: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("aoh journal: creating the workspace row: %w", err)
	}
	if n == 0 || len(set) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE workspace SET "+strings.Join(set, ", "), args...); err != nil {
		return fmt.Errorf("aoh journal: projecting workspace floors: %w", err)
	}
	return nil
}

// emptyWatermark: a value that never moves a watermark.
func emptyWatermark(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case int64:
		return t == 0
	case float64:
		return t == 0
	}
	return false
}
