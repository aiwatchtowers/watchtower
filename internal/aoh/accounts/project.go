package accounts

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"watchtower/internal/aoh/journal"
)

// ProjectCursors merges the projected sync watermarks cols of the writer's
// account onto this host's account of source with id localID
// (journal.ProjectCursors: only the transferable columns of the table's
// Projection, forward only; tokens, auth state, client ids and memory
// watermarks are never in a projection). Writers of those columns: this
// host's own syncs and this merge, both moving forward, so a race keeps
// the larger watermark.
func ProjectCursors(tx *sql.Tx, source string, localID int64, cols map[string]any) error {
	table, ok := journal.ProjectionTable(source)
	if !ok {
		return fmt.Errorf("aoh accounts: no cursor projection for %q", source)
	}
	return journal.ProjectCursors(context.Background(), tx, table, localID, cols)
}

// StalledAccounts lists, in display form (a source and an address or a
// user, never a token or a feed URL), the accounts a peer's batch waits on
// (handback_account_stall) that still block Apply under its own rules,
// oldest first: a key Mapper.Resolve finds unmapped, and every
// "unkeyed:" note (only the writer's next batch clears it). A key now
// mapped or gone no longer blocks (Apply maps or drops its rows) and is
// left out until Apply clears its note. Task 26 shows them as the status
// reason. It reads in one read-only transaction.
func StalledAccounts(ctx context.Context, db *sql.DB) ([]string, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("aoh accounts: reading stalled accounts: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stalls, err := readStalls(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("aoh accounts: reading stalled accounts: %w", err)
	}
	var out []string
	for _, s := range stalls {
		if !strings.HasPrefix(s.key, "unkeyed:") {
			_, st, err := Mapper{}.Resolve(ctx, tx, s.source, s.key)
			if err != nil {
				return nil, err
			}
			if st != journal.AccountUnmapped {
				continue
			}
		}
		out = append(out, display(s.key))
	}
	return out, nil
}

type stall struct{ key, source string }

// readStalls lists the stall notes, oldest first.
func readStalls(ctx context.Context, tx *sql.Tx) ([]stall, error) {
	rows, err := tx.QueryContext(ctx, `SELECT account_key, account_source FROM handback_account_stall ORDER BY first_seen_at, account_key`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []stall
	for rows.Next() {
		var s stall
		if err := rows.Scan(&s.key, &s.source); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
