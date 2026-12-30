package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// SetProtectionAccepted stores, for the live workbench folder at each path,
// that the owner accepts its default branch without protection on GitHub (or,
// with accepted false, takes that back). All paths are written or none: a
// path that is no live folder is ErrWorkbenchNotFound.
func (db *DB) SetProtectionAccepted(ctx context.Context, paths []string, accepted bool, now time.Time) error {
	var at any
	if accepted {
		at = now.UTC().Format(time.RFC3339)
	}
	return db.WithTx(func(tx *sql.Tx) error {
		for _, path := range paths {
			f, err := db.LiveFolderByPath(ctx, tx, path)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE workbench_folders SET protection_accepted_at = ? WHERE id = ?`, at, f.ID); err != nil {
				return fmt.Errorf("storing the accepted protection of %s: %w", path, err)
			}
		}
		return nil
	})
}

// ProtectionPathKey is path as ProtectionAcceptedPaths keys it: a session's
// folder may be spelled in another case than its folder row (APFS), as
// LiveFolderByPath allows.
func ProtectionPathKey(path string) string { return strings.ToLower(path) }

// ProtectionAcceptedPaths is the set of live workbench folders the owner
// accepted without protection, keyed by ProtectionPathKey. A database not migrated yet (`watchman arm
// --check` never migrates) has none.
func (db *DB) ProtectionAcceptedPaths(ctx context.Context) (map[string]bool, error) {
	ok, err := db.hasColumnsCached(ctx, "workbench_folders", "protection_accepted_at")
	if err != nil || !ok {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT folder_path FROM workbench_folders
		WHERE removed_at IS NULL AND protection_accepted_at IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("listing the repositories accepted without protection: %w", err)
	}
	defer rows.Close()
	paths := map[string]bool{}
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("listing the repositories accepted without protection: %w", err)
		}
		paths[ProtectionPathKey(path)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the repositories accepted without protection: %w", err)
	}
	return paths, nil
}
