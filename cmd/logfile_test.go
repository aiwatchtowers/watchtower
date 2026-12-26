package cmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/daemon"
)

// TestRotatingFile_RotatesWhileOpen pins the half of the log fix that bounds
// growth *during* a daemon's life, not only at its next start: several
// under-cap writes that cross the cap cumulatively must rotate, and the write
// after the rotation must land in the live path.
//
// That last assertion is the load-bearing one. A writer that renames the file
// but keeps appending through its original descriptor produces a correct
// looking ".1" and a live path that never grows again — the exact failure the
// inherited-fd problem on daemon.log is made of.
func TestRotatingFile_RotatesWhileOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.log")

	const capBytes = 64
	chunk := func(c byte) string { return strings.Repeat(string(c), 19) + "\n" }
	first := chunk('a') + chunk('b') + chunk('c') + chunk('d')
	require.Less(t, len(chunk('a')), capBytes,
		"each chunk must be under the cap: the point is that they cross it cumulatively")
	require.Greater(t, len(first), capBytes, "the four chunks together must cross the cap")

	w, err := newRotatingFile(path, capBytes)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	for _, c := range []byte{'a', 'b', 'c', 'd'} {
		n, err := w.Write([]byte(chunk(c)))
		require.NoError(t, err)
		require.Equal(t, len(chunk(c)), n)
	}

	rotated, err := os.ReadFile(path + ".1")
	require.NoError(t, err, "the pre-rotation bytes must be in .1")
	assert.Equal(t, first, string(rotated))

	live, err := os.ReadFile(path)
	require.NoError(t, err, "a fresh live file must exist after the rotation")
	assert.Empty(t, string(live), "the live file must hold only post-rotation bytes")

	// The only assertion that catches "renamed but kept the old inode".
	_, err = w.Write([]byte(chunk('e')))
	require.NoError(t, err)

	live, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, chunk('e'), string(live), "writes after a rotation must land in the live path")

	rotated, err = os.ReadFile(path + ".1")
	require.NoError(t, err)
	assert.Equal(t, first, string(rotated), "the rotated generation must stop growing")
}

// TestRotatingFile_SeedsSizeFromExistingFile pins the byte counter being
// seeded from the file already on disk. A counter starting at zero would let
// a daemon that restarts onto a nearly-full log write a whole further cap's
// worth before its first rotation.
func TestRotatingFile_SeedsSizeFromExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.log")
	existing := strings.Repeat("x", 100)
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	w, err := newRotatingFile(path, 64)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	_, err = w.Write([]byte("first line\n"))
	require.NoError(t, err)

	rotated, err := os.ReadFile(path + ".1")
	require.NoError(t, err, "one small write onto an over-cap file must rotate immediately")
	assert.Equal(t, existing+"first line\n", string(rotated))

	live, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Empty(t, string(live))
}

// TestRotatingFile_RotationFailureIsNotedOncePerCap pins the retry policy on
// a rotation that cannot happen — a read-only log directory, or something
// occupying the ".1" path. The write must still succeed (rotation never
// blocks a sync), the failure must be visible in the log, and the note must
// come once per cap crossed rather than once per line: an unbounded note per
// line would be the very log amplification this writer exists to stop, in the
// one situation where rotation is already failing.
func TestRotatingFile_RotationFailureIsNotedOncePerCap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.log")
	// A directory at the .1 path makes os.Rename fail (EISDIR/ENOTDIR), the
	// same trick TestRotateLogIfOversized uses for its rename-failure subtest.
	require.NoError(t, os.Mkdir(path+".1", 0o755))

	w, err := newRotatingFile(path, 64)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	for range 8 {
		n, err := w.Write([]byte(strings.Repeat("x", 19) + "\n"))
		require.NoError(t, err, "a failed rotation must never fail the write")
		require.Equal(t, 20, n)
	}

	b, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(string(b), "continuing without rotation"),
		"8 writes x 20 bytes over a 64-byte cap = one note per cap crossed, not one per line")
	assert.Contains(t, string(b), strings.Repeat("x", 19),
		"the lines themselves must still reach the log")
}

// TestRotatingFile_OnOpenFollowsRotation pins how the detached daemon's
// stderr keeps following watchtower.log: the hook sees the live file at open
// and after every rotation, never the renamed ".1".
func TestRotatingFile_OnOpenFollowsRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.log")
	var opened []string
	w, err := newRotatingFileWithHook(path, 64, func(f *os.File) { opened = append(opened, f.Name()) })
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })

	for range 8 { // a 64-byte cap rotates after every 4th 20-byte line: two rotations
		_, err := w.Write([]byte(strings.Repeat("x", 19) + "\n"))
		require.NoError(t, err)
	}
	assert.Equal(t, []string{path, path, path}, opened)
}

// TestDetachedChildEnv pins that the detached daemon never inherits a
// GOTRACEBACK setting: the default ("single") prints the panicking stack
// without the other goroutines' frames and values.
func TestDetachedChildEnv(t *testing.T) {
	env := detachedChildEnv([]string{"HOME=/h", "GOTRACEBACK=all", "PATH=/bin"})
	assert.Equal(t, []string{"HOME=/h", "PATH=/bin", daemon.DetachEnvKey + "=1"}, env)
}

// TestLogWriterFor pins the one-stream half: a detached child's stderr is
// pointed at watchtower.log itself (redirectStderr, following each rotation),
// so adding os.Stderr to the logger would write every line to it twice.
// Only --verbose adds stderr.
func TestLogWriterFor(t *testing.T) {
	t.Run("detached alone does not add stderr", func(t *testing.T) {
		buf := &bytes.Buffer{}
		assert.Same(t, buf, logWriterFor(buf, false, true),
			"a detached child must get the bare log file: its stderr already is watchtower.log")
	})

	t.Run("plain foreground run does not add stderr", func(t *testing.T) {
		buf := &bytes.Buffer{}
		assert.Same(t, buf, logWriterFor(buf, false, false))
	})

	t.Run("verbose adds stderr", func(t *testing.T) {
		buf := &bytes.Buffer{}
		w := logWriterFor(buf, true, false)
		assert.NotSame(t, buf, w, "--verbose must fan out to stderr as well as the file")
		_, err := w.Write([]byte("line\n"))
		require.NoError(t, err)
		assert.Equal(t, "line\n", buf.String(), "the file must still get every line")
	})

	t.Run("verbose and detached still fans out", func(t *testing.T) {
		buf := &bytes.Buffer{}
		assert.NotSame(t, buf, logWriterFor(buf, true, true),
			"--verbose --detach duplicating is the operator asking for it")
	})
}

// TestNewSyncLogWriter_WrapsSyncLogPath pins which file the daemon's logger
// rotates. The intuitive wrong fix wraps the file named "daemon": daemon.log
// reaches the child as an inherited descriptor from a parent that has since
// exited, so renaming its path never moves the child's writes.
func TestNewSyncLogWriter_WrapsSyncLogPath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}

	w, err := newSyncLogWriter(cfg)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()

	assert.Equal(t, syncLogFilePath(cfg), w.path, "the logger writes watchtower.log")
	assert.NotEqual(t, logFilePath(cfg), w.path, "daemon.log cannot be rotated by the child that inherited it")
	assert.Equal(t, int64(maxLogSize), w.maxSize, "production uses the shared cap")
}

// The log directory is the workspace (database, logs): created private.
func TestNewSyncLogWriter_CreatesAPrivateWorkspace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	w, err := newSyncLogWriter(cfg)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()
	info, err := os.Stat(cfg.WorkspaceDir())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

// An existing log directory an older install created 0755 is narrowed too.
func TestNewSyncLogWriter_NarrowsAnExistingWorkspace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "test"}
	dir := filepath.Dir(syncLogFilePath(cfg))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.Chmod(dir, 0o755))
	w, err := newSyncLogWriter(cfg)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

// Two writers on one path (concurrent codex-run processes): once one rotated
// it, the other's next line goes to the new file, not the renamed one.
func TestRotatingFile_SharedFollowsAnotherWritersRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.log")
	a, err := newRotatingFile(path, 32)
	require.NoError(t, err)
	defer func() { _ = a.Close() }()
	b, err := newRotatingFile(path, 32)
	require.NoError(t, err)
	defer func() { _ = b.Close() }()
	a.shared, b.shared = true, true

	_, err = a.Write([]byte(strings.Repeat("a", 40) + "\n")) // past the cap: a rotates
	require.NoError(t, err)
	_, err = b.Write([]byte("from b\n"))
	require.NoError(t, err)

	cur, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "from b\n", string(cur), "b's line must land in the new file")
	old, err := os.ReadFile(path + ".1")
	require.NoError(t, err)
	require.NotContains(t, string(old), "from b")
}

// A stress smoke test: overlapping writers never corrupt a line or fail. A
// write that finds the lock busy drops its line, so the count is at most all
// of them. The lock itself is guarded by TestRotatingFile_SharedWriteHoldsTheLock.
func TestRotatingFile_SharedOverlappingWritersSmoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.log")
	const writers, lines = 4, 40
	var wg sync.WaitGroup
	for range writers {
		w, err := newRotatingFile(path, 2000)
		require.NoError(t, err)
		w.shared = true
		t.Cleanup(func() { _ = w.Close() })
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range lines {
				_, err := w.Write([]byte(strings.Repeat("x", 19) + "\n"))
				assert.NoError(t, err)
			}
		}()
	}
	wg.Wait()
	cur, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".1")
	all := string(cur) + string(old)
	assert.Equal(t, strings.Count(all, "\n"), strings.Count(all, strings.Repeat("x", 19)+"\n"), "every line is whole")
	assert.LessOrEqual(t, strings.Count(all, "\n"), writers*lines)
}

// A busy lock drops the line at once, with no error.
func TestRotatingFile_SharedBusyLockDropsTheLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.log")
	w, err := newRotatingFile(path, 64)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()
	w.shared = true
	// A write that would wait for the lock fails here instead of hanging
	// the test on the hold below.
	w.flock = func(fd, how int) error {
		if how&syscall.LOCK_NB == 0 {
			return errors.New("the shared write would wait for the lock")
		}
		return syscall.Flock(fd, how)
	}
	held, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer func() { _ = held.Close() }()
	require.NoError(t, syscall.Flock(int(held.Fd()), syscall.LOCK_EX)) // another process's hold
	n, err := w.Write([]byte("dropped\n"))
	require.NoError(t, err)
	require.Equal(t, 8, n)
	b, _ := os.ReadFile(path)
	require.Empty(t, string(b), "the line is dropped while the lock is held")
	require.NoError(t, syscall.Flock(int(held.Fd()), syscall.LOCK_UN))
	_, err = w.Write([]byte("kept\n"))
	require.NoError(t, err)
	b, _ = os.ReadFile(path)
	require.Equal(t, "kept\n", string(b))
}

// A new generation starts with no retry threshold from the old one.
func TestRotatingFile_SharedFollowResetsRetryAfter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.log")
	w, err := newRotatingFile(path, 64)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()
	w.shared = true
	w.retryAfter = 1000
	require.NoError(t, os.Rename(path, path+".1")) // another process rotated
	_, err = w.Write([]byte("x\n"))
	require.NoError(t, err)
	require.Zero(t, w.retryAfter)
}

// A rotation that fails in shared mode is noted once per cap, like the plain one.
func TestRotatingFile_SharedRotationFailureIsNotedOncePerCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.log")
	require.NoError(t, os.Mkdir(path+".1", 0o755))
	w, err := newRotatingFile(path, 64)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()
	w.shared = true
	for range 8 {
		n, err := w.Write([]byte(strings.Repeat("x", 19) + "\n"))
		require.NoError(t, err)
		require.Equal(t, 20, n)
	}
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(string(b), "continuing without rotation"))
}

// A shared write holds the flock of "<path>.lock" while it checks, appends and rotates.
func TestRotatingFile_SharedWriteHoldsTheLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.log")
	w, err := newRotatingFile(path, 64)
	require.NoError(t, err)
	defer func() { _ = w.Close() }()
	w.shared = true
	var tried error
	w.inLock = func() {
		other, err := os.OpenFile(path+".lock", os.O_RDWR, 0o600)
		require.NoError(t, err)
		defer func() { _ = other.Close() }()
		tried = syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	_, err = w.Write([]byte("x\n"))
	require.NoError(t, err)
	require.ErrorIs(t, tried, syscall.EWOULDBLOCK, "another process must be shut out during a write")
	other, err := os.OpenFile(path+".lock", os.O_RDWR, 0o600)
	require.NoError(t, err)
	defer func() { _ = other.Close() }()
	require.NoError(t, syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB), "the lock must be free after the write")
}
