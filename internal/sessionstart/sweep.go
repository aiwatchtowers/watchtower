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

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// SweepSessionDirs removes the session folders PrepareSession wrote under
// workspace (<workspace>/sessions/<row>) whose session row is gone; the
// daemon runs it at its start. A row's id is never used twice, so a folder
// without its row belongs to nobody. A launch holds the folder's lock while
// it writes: such a folder is left for the next start. A failed read of the
// database removes nothing. Nothing outside workspace/sessions is touched: a
// link in the folder goes, what it names stays.
func SweepSessionDirs(ctx context.Context, d *db.DB, workspace string) (int, error) {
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
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, fmt.Errorf("opening the session folders: %w", err)
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return 0, fmt.Errorf("reading the session folders: %w", err)
	}
	removed := 0
	var errs []error
	for _, e := range entries {
		row, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || row <= 0 || strconv.FormatInt(row, 10) != e.Name() || !e.IsDir() {
			continue // not a folder PrepareSession made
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
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(dir, name, "prepare.lock"))
	if err != nil || !ok {
		return false, err
	}
	defer unlock()
	if err := root.RemoveAll(name); err != nil {
		return false, fmt.Errorf("removing the folder of session %d: %w", row, err)
	}
	return true, nil
}
