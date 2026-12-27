package sessionstart

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/harness/opencode"
)

// A deleted session's folder goes at the daemon's next start, also one a
// launch left half-written; a live session's stays, and so does everything
// PrepareSession did not make and everything a link in the folder names.
func TestOpenCodeSessionConfigCleanup(t *testing.T) {
	w := newWorld(t)
	w.preparedDeps()
	owner := filepath.Join(os.Getenv("HOME"), ".config", "opencode")
	require.NoError(t, os.MkdirAll(filepath.Join(owner, "skills"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(owner, "skills", "mine.md"), []byte("mine"), 0o600))
	ws := filepath.Dir(w.dbPath)
	live := w.existingSession(w.target("Live"))
	const gone, half, held = 9001, 9002, 9003
	for _, row := range []int64{live, gone, held} {
		_, err := PrepareSession(context.Background(), string(opencode.ID), "", harness.PrepareInput{
			Workspace: ws, DBPath: filepath.Join(ws, "watchtower.db"), Row: row, SessionID: harness.SessionIDFormatOf(opencode.ID).New(), HookBinary: "/opt/watchtower",
		}, w.wb)
		require.NoError(t, err)
	}
	require.FileExists(t, filepath.Join(w.sessionDir(gone), "skills", "mine.md"))
	sessions := filepath.Join(ws, "sessions")
	require.NoError(t, os.MkdirAll(filepath.Join(sessions, "9002", "opencode", "plugins"), 0o700))
	other := []string{"notes", "007", "-1"}
	for _, name := range other {
		require.NoError(t, os.Mkdir(filepath.Join(sessions, name), 0o700))
	}
	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(sessions, "9004")))
	unlock, err := fsutil.LockFile(context.Background(), filepath.Join(sessions, "9003", "prepare.lock"))
	require.NoError(t, err)

	n, err := SweepSessionDirs(context.Background(), w.db, ws, noRuns)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.NoDirExists(t, filepath.Join(sessions, "9001"))
	assert.NoDirExists(t, filepath.Join(sessions, "9002"))
	assert.FileExists(t, filepath.Join(w.sessionDir(live), "opencode.json"))
	assert.FileExists(t, filepath.Join(w.sessionDir(held), "opencode.json"), "a launch is writing it")
	for _, name := range append(other, "9004") {
		_, err := os.Lstat(filepath.Join(sessions, name))
		assert.NoError(t, err, name)
	}
	assert.DirExists(t, outside)
	assert.FileExists(t, filepath.Join(owner, "skills", "mine.md"))

	unlock()
	n, err = SweepSessionDirs(context.Background(), w.db, ws, noRuns)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

// A link in a lock's place is neither followed nor in the way.
func TestSweepSessionDirs_LockIsNoLink(t *testing.T) {
	w := newWorld(t)
	ws := filepath.Dir(w.dbPath)
	dir := filepath.Join(ws, "sessions", "9001")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	elsewhere := filepath.Join(t.TempDir(), "made")
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(dir, "prepare.lock")))
	n, err := SweepSessionDirs(context.Background(), w.db, ws, noRuns)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.NoFileExists(t, elsewhere)
}

// A link put in the lock's place after the check is refused at the open, also
// one that stays inside the session folders: nothing is made, locked or
// removed through it.
func TestSweepSessionDirs_LockLinkedAtOpen(t *testing.T) {
	w := newWorld(t)
	ws := filepath.Dir(w.dbPath)
	dir := filepath.Join(ws, "sessions", "9001")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	defer func(f func()) { beforeSweepLock = f }(beforeSweepLock)
	beforeSweepLock = func() { require.NoError(t, os.Symlink("made", filepath.Join(dir, "prepare.lock"))) }
	n, err := SweepSessionDirs(context.Background(), w.db, ws, noRuns)
	require.ErrorIs(t, err, syscall.ELOOP)
	assert.NotContains(t, err.Error(), ws)
	assert.Zero(t, n)
	assert.DirExists(t, dir)
	assert.NoFileExists(t, filepath.Join(dir, "made"))
}

// The row folder, or the session folders themselves, are swapped for a link
// between the check and the lock: what the link names is not touched.
func TestSweepSessionDirs_SwappedAtOpen(t *testing.T) {
	for _, swap := range []string{"sessions/9001", "sessions"} {
		t.Run(swap, func(t *testing.T) {
			w := newWorld(t)
			ws := filepath.Dir(w.dbPath)
			require.NoError(t, os.MkdirAll(filepath.Join(ws, "sessions", "9001"), 0o700))
			outside := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(outside, "9001"), 0o700))
			defer func(f func()) { beforeSweepLock = f }(beforeSweepLock)
			beforeSweepLock = func() {
				require.NoError(t, os.Rename(filepath.Join(ws, swap), filepath.Join(ws, "moved")))
				require.NoError(t, os.Symlink(outside, filepath.Join(ws, swap)))
			}
			n, err := SweepSessionDirs(context.Background(), w.db, ws, noRuns)
			if swap == "sessions" {
				require.NoError(t, err)
				assert.Equal(t, 1, n, "the folder that was opened is swept")
			} else {
				require.Error(t, err)
				assert.NotContains(t, err.Error(), ws)
				assert.Zero(t, n)
			}
			assert.NoFileExists(t, filepath.Join(outside, "prepare.lock"))
			assert.DirExists(t, filepath.Join(outside, "9001"))
			assert.NoFileExists(t, filepath.Join(outside, "9001", "prepare.lock"))
		})
	}
	// A link to another row's folder stays inside the session folders, where
	// os.Root would follow it.
	t.Run("another row's folder", func(t *testing.T) {
		w := newWorld(t)
		sessions := filepath.Join(filepath.Dir(w.dbPath), "sessions")
		require.NoError(t, os.MkdirAll(filepath.Join(sessions, "9001"), 0o700))
		require.NoError(t, os.Mkdir(filepath.Join(sessions, "other"), 0o700))
		defer func(f func()) { beforeSweepLock = f }(beforeSweepLock)
		beforeSweepLock = func() {
			require.NoError(t, os.Remove(filepath.Join(sessions, "9001")))
			require.NoError(t, os.Symlink("other", filepath.Join(sessions, "9001")))
		}
		_, err := SweepSessionDirs(context.Background(), w.db, filepath.Dir(sessions), noRuns)
		require.Error(t, err)
		assert.NoFileExists(t, filepath.Join(sessions, "other", "prepare.lock"))
	})
}

// Another folder takes the name after the lock was taken on the old one: it
// stays, whoever made it. So does a name that is gone.
func TestSweepSessionDirs_SwappedUnderTheLock(t *testing.T) {
	for name, replaced := range map[string]bool{"replaced": true, "gone": false} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			sessions := filepath.Join(filepath.Dir(w.dbPath), "sessions")
			dir := filepath.Join(sessions, "9001")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			defer func(f func()) { beforeSweepRemove = f }(beforeSweepRemove)
			beforeSweepRemove = func() {
				require.NoError(t, os.Rename(dir, filepath.Join(sessions, "moved")))
				if replaced {
					require.NoError(t, os.Mkdir(dir, 0o700))
				}
			}
			n, err := SweepSessionDirs(context.Background(), w.db, filepath.Dir(sessions), noRuns)
			require.NoError(t, err)
			assert.Zero(t, n)
			if replaced {
				assert.DirExists(t, dir)
			}
			assert.DirExists(t, filepath.Join(sessions, "moved"))
		})
	}
}

// A folder that cannot be checked under the lock stays, and that is told.
func TestSweepSessionDirs_CheckUnderTheLockFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root searches any folder")
	}
	w := newWorld(t)
	sessions := filepath.Join(filepath.Dir(w.dbPath), "sessions")
	dir := filepath.Join(sessions, "9001")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	t.Cleanup(func() { _ = os.Chmod(sessions, 0o700) })
	defer func(f func()) { beforeSweepRemove = f }(beforeSweepRemove)
	beforeSweepRemove = func() { require.NoError(t, os.Chmod(sessions, 0o600)) } // no search: Lstat inside it fails
	n, err := SweepSessionDirs(context.Background(), w.db, filepath.Dir(sessions), noRuns)
	require.ErrorIs(t, err, fs.ErrPermission)
	require.ErrorContains(t, err, "session 9001")
	assert.NotContains(t, err.Error(), sessions)
	assert.Zero(t, n)
	require.NoError(t, os.Chmod(sessions, 0o700))
	assert.DirExists(t, dir)
}

// A database that cannot be read, a missing folder and a sessions entry that
// is a link remove nothing.
func TestSweepSessionDirs_RemovesNothingWhenUnsure(t *testing.T) {
	w := newWorld(t)
	ws := filepath.Dir(w.dbPath)
	n, err := SweepSessionDirs(context.Background(), w.db, ws, noRuns)
	require.NoError(t, err)
	assert.Zero(t, n)

	elsewhere := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(elsewhere, "9001"), 0o700))
	linked := t.TempDir()
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(linked, "sessions")))
	_, err = SweepSessionDirs(context.Background(), w.db, linked, noRuns)
	require.Error(t, err)
	assert.DirExists(t, filepath.Join(elsewhere, "9001"))

	dir := filepath.Join(ws, "sessions", "9001")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = SweepSessionDirs(ctx, w.db, ws, noRuns)
	require.Error(t, err)
	assert.DirExists(t, dir)
}

// noRuns is a session host with nothing running on it (none listens).
func noRuns(context.Context) (map[int64]time.Time, error) {
	return nil, fmt.Errorf("%w: %w", ErrHostNotRunning, syscall.ECONNREFUSED)
}

// A deleted row whose launch still runs on the host keeps its folder, at the
// sweep and at the delete; a host that cannot say removes nothing.
func TestSessionDirs_KeptWhileTheSessionRuns(t *testing.T) {
	w := newWorld(t)
	ws := filepath.Dir(w.dbPath)
	for _, row := range []string{"9001", "9002"} {
		require.NoError(t, os.MkdirAll(filepath.Join(ws, "sessions", row, "opencode"), 0o700))
	}
	running := func(context.Context) (map[int64]time.Time, error) { return map[int64]time.Time{9001: {}}, nil }
	n, err := SweepSessionDirs(context.Background(), w.db, ws, running)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.DirExists(t, filepath.Join(ws, "sessions", "9001"))
	assert.NoDirExists(t, filepath.Join(ws, "sessions", "9002"))

	require.NoError(t, RemoveSessionDirs(context.Background(), w.db, ws, []int64{9001}, running))
	assert.DirExists(t, filepath.Join(ws, "sessions", "9001"))

	unsure := func(context.Context) (map[int64]time.Time, error) { return nil, errors.New("host busy") }
	_, err = SweepSessionDirs(context.Background(), w.db, ws, unsure)
	require.Error(t, err)
	require.Error(t, RemoveSessionDirs(context.Background(), w.db, ws, []int64{9001}, unsure))
	assert.DirExists(t, filepath.Join(ws, "sessions", "9001"))
}

// The delete removes only the rows it deleted: a row still there, a row it
// did not name and a row that never had a folder are left alone.
func TestRemoveSessionDirs_OnlyTheDeletedRows(t *testing.T) {
	w := newWorld(t)
	w.preparedDeps()
	ws := filepath.Dir(w.dbPath)
	live := w.existingSession(w.target("Live"))
	for _, row := range []int64{live, 9001, 9002} {
		_, err := PrepareSession(context.Background(), string(opencode.ID), "", harness.PrepareInput{
			Workspace: ws, DBPath: filepath.Join(ws, "watchtower.db"), Row: row, SessionID: harness.SessionIDFormatOf(opencode.ID).New(), HookBinary: "/opt/watchtower",
		}, w.wb)
		require.NoError(t, err)
	}
	require.NoError(t, RemoveSessionDirs(context.Background(), w.db, ws, []int64{live, 9001, 9005}, noRuns))
	assert.NoDirExists(t, w.sessionDir(9001))
	assert.DirExists(t, w.sessionDir(9002))
	assert.DirExists(t, w.sessionDir(live))
	require.NoError(t, RemoveSessionDirs(context.Background(), w.db, t.TempDir(), []int64{9002}, noRuns), "no sessions folder")
}

// Only a host that is not there means nothing runs: a missing socket and a
// socket nobody listens on let the folder go; a host that hangs up before
// Hello, a timeout or any other failure leave liveness unknown and remove
// nothing, at the sweep, at a delete and at the hub's close of a session.
func TestSessionDirs_OnlyAnAbsentHostMeansNoRuns(t *testing.T) {
	w := newWorld(t)
	ws := filepath.Dir(w.dbPath)
	dir, err := os.MkdirTemp("", "sw")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	stale := filepath.Join(dir, "stale.sock")
	l, err := net.Listen("unix", stale)
	require.NoError(t, err)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	require.NoError(t, l.Close())
	host := func(socket string) Deps { return Deps{DB: w.db, Socket: socket, DBPath: w.dbPath} }
	folder := func() string {
		require.NoError(t, os.MkdirAll(filepath.Join(w.sessionDir(9001), "opencode"), 0o700))
		return w.sessionDir(9001)
	}

	for name, socket := range map[string]string{"no socket": filepath.Join(dir, "none.sock"), "nothing listens": stale} {
		folder()
		t.Run(name, func(t *testing.T) {
			n, err := SweepSessionDirs(context.Background(), w.db, ws, HostRuns(host(socket)))
			require.NoError(t, err)
			assert.Equal(t, 1, n)
			assert.NoDirExists(t, w.sessionDir(9001))
			folder()
			require.NoError(t, RemoveSessionDirs(context.Background(), w.db, ws, []int64{9001}, HostRuns(host(socket))))
			assert.NoDirExists(t, w.sessionDir(9001))
			folder()
			p := NewPort(host(socket), nil)
			t.Cleanup(func() { _ = p.Close() })
			require.NoError(t, p.RemoveSessionFolder(context.Background(), 9001))
			assert.NoDirExists(t, w.sessionDir(9001))
		})
	}
	folder()

	unknown := map[string]LiveRows{
		"hangs up before Hello": HostRuns(host(droppingSocket(t))),
		"timed out": func(context.Context) (map[int64]time.Time, error) {
			return nil, context.DeadlineExceeded
		},
		"not running for another reason": func(context.Context) (map[int64]time.Time, error) {
			return nil, fmt.Errorf("%w: %w", ErrHostNotRunning, errors.New("session host hello: EOF"))
		},
	}
	for name, live := range unknown {
		t.Run(name, func(t *testing.T) {
			_, err := SweepSessionDirs(context.Background(), w.db, ws, live)
			require.Error(t, err)
			require.Error(t, RemoveSessionDirs(context.Background(), w.db, ws, []int64{9001}, live))
			assert.DirExists(t, w.sessionDir(9001))
		})
	}
	p := NewPort(host(droppingSocket(t)), nil)
	t.Cleanup(func() { _ = p.Close() })
	require.Error(t, p.RemoveSessionFolder(context.Background(), 9001), "the hub's close")
	assert.DirExists(t, w.sessionDir(9001))
}

// The gone rows are read before the host's runs: a row deleted while its
// launch starts, after it was read as there, keeps its folder even when
// the host's snapshot predates the run.
func TestSessionDirs_RowsReadBeforeTheRuns(t *testing.T) {
	w := newWorld(t)
	ws := filepath.Dir(w.dbPath)
	row := w.existingSession(w.target("Starting"))
	require.NoError(t, os.MkdirAll(filepath.Join(w.sessionDir(row), "opencode"), 0o700))
	// An already-orphaned folder, so the sweep has a gone row and reads the
	// host at all.
	const orphan = 9001
	require.NoError(t, os.MkdirAll(w.sessionDir(orphan), 0o700))
	called := false
	live := func(context.Context) (map[int64]time.Time, error) {
		called = true
		_, err := w.db.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, row)
		require.NoError(t, err)
		return noRuns(context.Background())
	}
	n, err := SweepSessionDirs(context.Background(), w.db, ws, live)
	require.NoError(t, err)
	require.True(t, called, "the host was read")
	assert.Equal(t, 1, n)
	assert.DirExists(t, w.sessionDir(row), "left for the next sweep")
	assert.NoDirExists(t, filepath.Dir(w.sessionDir(orphan)), "only the orphan goes")
}

// A host that accepts and never answers gives up after HostRunsTimeout:
// liveness is unknown, so nothing is removed this pass.
func TestSessionDirs_HostReadIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		runs, err := liveSnapshot(context.Background(), func(ctx context.Context) (map[int64]time.Time, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Nil(t, runs)
		assert.Equal(t, HostRunsTimeout, time.Since(start))
	})
}
