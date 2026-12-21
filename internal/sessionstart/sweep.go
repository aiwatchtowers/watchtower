package sessionstart

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// LiveRows is the rows whose launch runs on the session host (Port.Runs);
// ErrHostNotRunning counts as none.
type LiveRows func(ctx context.Context) (map[int64]time.Time, error)

// HostRuns is d's session host's LiveRows, each call on its own connection
// (a plain dial: it never starts a host).
func HostRuns(d Deps) LiveRows {
	return func(ctx context.Context) (map[int64]time.Time, error) {
		p := newPort(d, nil)
		defer func() { _ = p.Close() }()
		return p.Runs(ctx)
	}
}

// SweepSessionDirs removes the session folders PrepareSession wrote under
// workspace (<workspace>/sessions/<row>) whose session row is gone; the
// daemon runs it at its start and then every sweep period, which also takes
// the rows the Desktop deletes. A row's id is never used twice, so a folder
// without its row belongs to nobody. A row whose launch still runs (live)
// keeps it, and a launch holds the folder's lock while it writes: such a
// folder is left for a later sweep. A failed read of the database or of live
// removes nothing. Nothing outside workspace/sessions is touched: a link in
// the folder goes, what it names stays.
func SweepSessionDirs(ctx context.Context, d *db.DB, workspace string, live LiveRows) (int, error) {
	return sessionDirs(ctx, d, workspace, nil, live)
}

// RemoveSessionDirs is SweepSessionDirs for rows only, run by a writer after
// its delete of them committed; a row still there keeps its folder.
func RemoveSessionDirs(ctx context.Context, d *db.DB, workspace string, rows []int64, live LiveRows) error {
	if len(rows) == 0 {
		return nil
	}
	_, err := sessionDirs(ctx, d, workspace, rows, live)
	return err
}

// sessionDirs removes the folders of gone, not running rows: every one under
// workspace/sessions when only is nil, else only's.
func sessionDirs(ctx context.Context, d *db.DB, workspace string, only []int64, live LiveRows) (int, error) {
	dir := filepath.Join(workspace, "sessions")
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("reading the session folders: %w", err)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !info.IsDir() || !ok || int(st.Uid) != os.Getuid() {
		return 0, errors.New("the session folders are not a folder of this user")
	}
	runs, err := live(ctx)
	if err != nil && !errors.Is(err, ErrHostNotRunning) {
		return 0, fmt.Errorf("reading the running sessions: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, fmt.Errorf("opening the session folders: %w", err)
	}
	defer func() { _ = root.Close() }()
	rows := only
	if rows == nil {
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return 0, fmt.Errorf("reading the session folders: %w", err)
		}
		for _, e := range entries {
			row, err := strconv.ParseInt(e.Name(), 10, 64)
			if err != nil || row <= 0 || strconv.FormatInt(row, 10) != e.Name() || !e.IsDir() {
				continue // not a folder PrepareSession made
			}
			rows = append(rows, row)
		}
	}
	removed := 0
	var errs []error
	for _, row := range rows {
		if _, running := runs[row]; running || row <= 0 {
			continue
		}
		if info, err := root.Lstat(strconv.FormatInt(row, 10)); err != nil || !info.IsDir() {
			continue // none, or not a folder PrepareSession made
		}
		ok, err := removeSessionDir(ctx, d, root, dir, row)
		if err != nil {
			errs = append(errs, err)
		}
		if ok {
			removed++
		}
	}
	return removed, errors.Join(errs...)
}

// removeSessionDir removes row's folder when the row is gone and no launch
// holds its lock.
func removeSessionDir(ctx context.Context, d *db.DB, root *os.Root, dir string, row int64) (bool, error) {
	var there bool
	if err := d.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM terminal_sessions WHERE id = ?)`, row).Scan(&there); err != nil {
		return false, fmt.Errorf("reading session %d: %w", row, err)
	}
	if there {
		return false, nil
	}
	name := strconv.FormatInt(row, 10)
	lock := filepath.Join(name, "prepare.lock")
	if info, err := root.Lstat(lock); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		_ = root.Remove(lock) // no launch holds a link
	}
	// Made here without following a link, so the shared TryLockFile below
	// opens our own file, never one a link names.
	f, err := root.OpenFile(lock, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return false, fmt.Errorf("the lock of session %d: %w", row, err)
	}
	_ = f.Close()
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(dir, lock))
	if err != nil || !ok {
		return false, err
	}
	defer unlock()
	if err := root.RemoveAll(name); err != nil {
		return false, fmt.Errorf("removing the folder of session %d: %w", row, err)
	}
	return true, nil
}
