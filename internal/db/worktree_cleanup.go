package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// WorktreeCleanupMode is what a workbench's cleanup does to a finished
// session's worktree (#2987, projects.worktree_cleanup).
type WorktreeCleanupMode string

const (
	// CleanupRemoveMerged removes a merged worktree and prunes caches; the
	// default, stored as NULL.
	CleanupRemoveMerged WorktreeCleanupMode = "remove_merged"
	// CleanupCachesOnly prunes caches and keeps the worktree.
	CleanupCachesOnly WorktreeCleanupMode = "caches_only"
	// CleanupLeave touches nothing.
	CleanupLeave WorktreeCleanupMode = "leave"
)

// Valid reports whether m is one of the three modes.
func (m WorktreeCleanupMode) Valid() bool {
	switch m {
	case CleanupRemoveMerged, CleanupCachesOnly, CleanupLeave:
		return true
	}
	return false
}

// Cache folder row states and writers (workbench_cache_folders.state, .added_by).
const (
	CacheFolderAdded  = "added" // a folder an owner or an agent named as a cache
	CacheFolderOff    = "off"   // a detected cache kind the owner switched off
	CacheAddedByOwner = "owner"
	CacheAddedByAgent = "agent"
)

// cacheFolderStampLayout is the layout of workbench_cache_folders.created_at,
// the column default's strftime('%Y-%m-%dT%H:%M:%SZ').
const cacheFolderStampLayout = "2006-01-02T15:04:05Z"

// CacheFolderRow is one workbench_cache_folders row. SessionLabel "" is
// stored as NULL.
type CacheFolderRow struct {
	Path         string
	State        string // CacheFolderAdded | CacheFolderOff
	AddedBy      string // CacheAddedByOwner | CacheAddedByAgent
	SessionLabel string
	CreatedAt    time.Time
}

// WorktreeCleanupSettings is a workbench's cleanup mode and cache folder
// rows. ModeIsDefault is true when the mode is stored as NULL.
type WorktreeCleanupSettings struct {
	Mode          WorktreeCleanupMode
	ModeIsDefault bool
	Rows          []CacheFolderRow
}

// WorktreeCleanup reads workbench wbID's cleanup mode (NULL read as
// CleanupRemoveMerged) and its cache folder rows, oldest first, in one
// read-only snapshot, so a write committing meanwhile is seen whole or not at
// all. ErrWorkbenchNotFound when the workbench does not exist.
func (db *DB) WorktreeCleanup(ctx context.Context, wbID int64) (WorktreeCleanupSettings, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return WorktreeCleanupSettings{}, fmt.Errorf("reading workbench %d worktree cleanup: %w", wbID, err)
	}
	defer func() { _ = tx.Rollback() }()
	out, err := readWorktreeCleanup(ctx, tx, wbID)
	if err != nil {
		return WorktreeCleanupSettings{}, err
	}
	if err := tx.Commit(); err != nil {
		return WorktreeCleanupSettings{}, fmt.Errorf("reading workbench %d worktree cleanup: %w", wbID, err)
	}
	return out, nil
}

func readWorktreeCleanup(ctx context.Context, tx *sql.Tx, wbID int64) (WorktreeCleanupSettings, error) {
	var mode sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT worktree_cleanup FROM projects WHERE id = ?`, wbID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return WorktreeCleanupSettings{}, fmt.Errorf("workbench %d: %w", wbID, ErrWorkbenchNotFound)
	}
	if err != nil {
		return WorktreeCleanupSettings{}, fmt.Errorf("reading workbench %d worktree cleanup: %w", wbID, err)
	}
	out := WorktreeCleanupSettings{Mode: WorktreeCleanupMode(mode.String), ModeIsDefault: !mode.Valid}
	if !mode.Valid {
		out.Mode = CleanupRemoveMerged
	}
	rows, err := tx.QueryContext(ctx, `SELECT path, state, added_by, session_label, created_at
		FROM workbench_cache_folders WHERE workbench_id = ? ORDER BY created_at, id`, wbID)
	if err != nil {
		return WorktreeCleanupSettings{}, fmt.Errorf("reading workbench %d cache folders: %w", wbID, err)
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanCacheFolder(rows)
		if err != nil {
			return WorktreeCleanupSettings{}, fmt.Errorf("reading workbench %d cache folders: %w", wbID, err)
		}
		out.Rows = append(out.Rows, r)
	}
	if err := rows.Err(); err != nil {
		return WorktreeCleanupSettings{}, fmt.Errorf("reading workbench %d cache folders: %w", wbID, err)
	}
	return out, nil
}

// SetWorktreeCleanupMode stores workbench wbID's cleanup mode;
// CleanupRemoveMerged, the default, is stored as NULL.
func (db *DB) SetWorktreeCleanupMode(ctx context.Context, wbID int64, m WorktreeCleanupMode) error {
	if !m.Valid() {
		return fmt.Errorf("worktree cleanup mode %q: not one of remove_merged, caches_only, leave", m)
	}
	val := sql.NullString{String: string(m), Valid: m != CleanupRemoveMerged}
	res, err := db.ExecContext(ctx, `UPDATE projects SET worktree_cleanup = ?,
		updated_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ?`, val, wbID)
	if err != nil {
		return fmt.Errorf("setting workbench %d worktree cleanup: %w", wbID, err)
	}
	return requireAffected(res, fmt.Errorf("workbench %d: %w", wbID, ErrWorkbenchNotFound))
}

// AddCacheFolder inserts row for workbench wbID unless a row with its path
// exists. The first writer's row is kept: existed is true when the path was
// already stored, and stored is the row as it stands after this call. A zero
// row.CreatedAt takes the column default (now). The insert and its read back
// share one short write transaction, so a concurrent remove of the same path
// cannot fall between them. The caller validates the path first, outside it.
// Only an added row goes in here: a kind is switched off by SetCacheKindOff.
// Paths compare without case (APFS), so ".Cache" finds ".cache".
func (db *DB) AddCacheFolder(ctx context.Context, wbID int64, row CacheFolderRow) (stored CacheFolderRow, existed bool, err error) {
	if row.State != CacheFolderAdded {
		return CacheFolderRow{}, false, fmt.Errorf("adding cache folder %q: state %q, want %q (SetCacheKindOff switches a kind off)",
			row.Path, row.State, CacheFolderAdded)
	}
	var created sql.NullString
	if !row.CreatedAt.IsZero() {
		created = sql.NullString{String: row.CreatedAt.UTC().Format(cacheFolderStampLayout), Valid: true}
	}
	err = db.withTxContext(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT INTO workbench_cache_folders
			(workbench_id, path, state, added_by, session_label, created_at)
			VALUES (?1, ?2, ?3, ?4, ?5, COALESCE(?6, strftime('%Y-%m-%dT%H:%M:%SZ','now')))
			ON CONFLICT (workbench_id, path) DO NOTHING`,
			wbID, row.Path, row.State, row.AddedBy,
			sql.NullString{String: row.SessionLabel, Valid: row.SessionLabel != ""}, created)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		existed = n == 0
		stored, err = scanCacheFolder(tx.QueryRowContext(ctx, `SELECT path, state, added_by, session_label, created_at
			FROM workbench_cache_folders WHERE workbench_id = ? AND path = ?`, wbID, row.Path))
		return err
	})
	if err != nil {
		return CacheFolderRow{}, false, fmt.Errorf("adding cache folder %q to workbench %d: %w", row.Path, wbID, err)
	}
	return stored, existed, nil
}

// RemoveCacheFolder deletes workbench wbID's added row for path. With
// agentOnly it deletes the row only when an agent added it, so an agent
// never takes an owner's row. removed is false when no row matched.
func (db *DB) RemoveCacheFolder(ctx context.Context, wbID int64, path string, agentOnly bool) (removed bool, err error) {
	q := `DELETE FROM workbench_cache_folders WHERE workbench_id = ? AND path = ? AND state = 'added'`
	if agentOnly {
		q += ` AND added_by = 'agent'`
	}
	res, err := db.ExecContext(ctx, q, wbID, path)
	if err != nil {
		return false, fmt.Errorf("removing cache folder %q from workbench %d: %w", path, wbID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("removing cache folder %q from workbench %d: %w", path, wbID, err)
	}
	return n > 0, nil
}

// SetCacheKindOff switches the detected cache kind named kind off (stores
// an owner's 'off' row; a second off keeps the first) or back on (deletes
// the 'off' row) for workbench wbID.
func (db *DB) SetCacheKindOff(ctx context.Context, wbID int64, kind string, off bool) error {
	var err error
	if off {
		_, err = db.ExecContext(ctx, `INSERT INTO workbench_cache_folders (workbench_id, path, state, added_by)
			VALUES (?, ?, 'off', 'owner') ON CONFLICT (workbench_id, path) DO NOTHING`, wbID, kind)
	} else {
		_, err = db.ExecContext(ctx, `DELETE FROM workbench_cache_folders
			WHERE workbench_id = ? AND path = ? AND state = 'off'`, wbID, kind)
	}
	if err != nil {
		return fmt.Errorf("switching cache kind %q of workbench %d (off=%t): %w", kind, wbID, off, err)
	}
	return nil
}

func scanCacheFolder(s interface{ Scan(...any) error }) (CacheFolderRow, error) {
	var r CacheFolderRow
	var label sql.NullString
	var created string
	if err := s.Scan(&r.Path, &r.State, &r.AddedBy, &label, &created); err != nil {
		return CacheFolderRow{}, err
	}
	r.SessionLabel = label.String
	t, err := time.Parse(cacheFolderStampLayout, created)
	if err != nil {
		return CacheFolderRow{}, fmt.Errorf("cache folder %q created_at %q: %w", r.Path, created, err)
	}
	r.CreatedAt = t
	return r, nil
}
