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

	"golang.org/x/sys/unix"

	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// LiveRows is the rows whose launch runs on the session host (Port.Runs).
// Only a host that is not there (no socket, or nothing listening on it)
// counts as none running; any other failure leaves liveness unknown.
type LiveRows func(ctx context.Context) (map[int64]time.Time, error)

// HostRunsTimeout bounds every cleanup's read of the running rows: a host
// that accepts and never answers leaves the folders to a later sweep.
const HostRunsTimeout = 3 * time.Second

// HostRuns is d's session host's LiveRows, each call on its own connection
// (a plain dial: it never starts a host).
func HostRuns(d Deps) LiveRows {
	return func(ctx context.Context) (map[int64]time.Time, error) {
		p := newPort(d, nil)
		defer func() { _ = p.Close() }()
		return p.Runs(ctx)
	}
}

// noHost reports a LiveRows error that says no host is there: its socket
// is missing or nothing listens on it. A handshake failure, a timeout or
// anything else is not.
func noHost(err error) bool {
	return errors.Is(err, ErrHostNotRunning) &&
		(errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED))
}

// liveSnapshot is live's answer within HostRunsTimeout; an error means
// liveness is unknown (no host there is an empty snapshot).
func liveSnapshot(ctx context.Context, live LiveRows) (map[int64]time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, HostRunsTimeout)
	defer cancel()
	runs, err := live(ctx)
	if err != nil {
		if noHost(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the running sessions: %w", err)
	}
	return runs, nil
}

// SweepSessionDirs removes the session folders PrepareSession wrote under
// workspace (<workspace>/sessions/<row>) whose session row is gone; the
// daemon runs it at its start and then every sweep period, which also takes
// the rows the Desktop deletes. A row's id is never used twice, so a folder
// without its row belongs to nobody. A row whose launch still runs (live,
// read after the rows) keeps it, and a launch holds the folder's lock while
// it writes: such a folder is left for a later sweep. A failed read of the
// database or of live removes nothing. Nothing outside workspace/sessions is
// touched: a link in the folder goes, what it names stays.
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
// workspace/sessions when only is nil, else only's. The gone rows are read
// first and the host's runs after them, so a run that starts before the
// snapshot is in it.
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
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, fmt.Errorf("opening the session folders: %w", err)
	}
	defer func() { _ = root.Close() }()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		return 0, errors.New("the session folders were replaced while they were opened")
	}
	rows := only
	if rows == nil {
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return 0, fmt.Errorf("reading the session folders: %w", err)
		}
		for _, e := range entries {
			row, err := strconv.ParseInt(e.Name(), 10, 64)
			if err != nil || strconv.FormatInt(row, 10) != e.Name() || !e.IsDir() {
				continue // not a folder PrepareSession made
			}
			rows = append(rows, row)
		}
	}
	var gone []int64
	for _, row := range rows {
		if row <= 0 {
			continue
		}
		if info, err := root.Lstat(strconv.FormatInt(row, 10)); err != nil || !info.IsDir() {
			continue // none, or not a folder PrepareSession made
		}
		var there bool
		if err := d.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM terminal_sessions WHERE id = ?)`, row).Scan(&there); err != nil {
			return 0, fmt.Errorf("reading session %d: %w", row, err)
		}
		if !there {
			gone = append(gone, row)
		}
	}
	if len(gone) == 0 {
		return 0, nil
	}
	runs, err := liveSnapshot(ctx, live)
	if err != nil {
		return 0, err
	}
	removed := 0
	var errs []error
	for _, row := range gone {
		if _, running := runs[row]; running {
			continue
		}
		ok, err := removeSessionDir(root, row)
		if err != nil {
			errs = append(errs, err)
		}
		if ok {
			removed++
		}
	}
	return removed, errors.Join(errs...)
}

// beforeSweepLock runs between the check for a link in a lock's place and the
// lock; tests use it to put one there.
var beforeSweepLock = func() {}

// beforeSweepRemove runs with the lock held, before the delete; tests use it
// to put another folder in the locked one's place.
var beforeSweepRemove = func() {}

// openRowDir opens the row folder name in root's own open folder, never
// through a link and never by path: whatever takes the place of the row
// folder, or of the session folders themselves, is not reached. os.Root alone
// would follow a link that stays inside it, O_NOFOLLOW or not.
func openRowDir(root *os.Root, name string) (*os.File, error) {
	top, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("opening the session folders: %w", err)
	}
	defer func() { _ = top.Close() }()
	fd, err := unix.Openat(int(top.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the session
	}
	return os.NewFile(uintptr(fd), name), nil
}

// removeSessionDir removes gone row's folder when no launch holds its lock.
func removeSessionDir(root *os.Root, row int64) (bool, error) {
	name := strconv.FormatInt(row, 10)
	lock := filepath.Join(name, "prepare.lock")
	if info, err := root.Lstat(lock); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		_ = root.Remove(lock) // no launch holds a link
	}
	beforeSweepLock()
	dir, err := openRowDir(root, name)
	if err != nil {
		return false, fmt.Errorf("the folder of session %d: %w", row, err)
	}
	defer func() { _ = dir.Close() }()
	unlock, ok, err := fsutil.TryLockFileAt(dir, "prepare.lock")
	if err != nil {
		return false, fmt.Errorf("the lock of session %d: %w", row, err)
	}
	if !ok {
		return false, nil // a launch holds it
	}
	defer unlock()
	beforeSweepRemove()
	// The delete goes by name: only while it still names the locked folder. A
	// swap between this check and the delete is accepted.
	named, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil // gone
	}
	if err != nil {
		return false, fmt.Errorf("checking the folder of session %d: %w", row, err)
	}
	locked, err := dir.Stat()
	if err != nil {
		return false, fmt.Errorf("checking the locked folder of session %d: %w", row, err)
	}
	if !os.SameFile(locked, named) {
		return false, nil // another folder took the name
	}
	if err := root.RemoveAll(name); err != nil {
		return false, fmt.Errorf("removing the folder of session %d: %w", row, err)
	}
	return true, nil
}
