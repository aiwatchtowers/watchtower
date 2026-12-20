package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// SQLite's unix VFS takes SHARED as a read lock on these bytes of the main
// file (SHARED_FIRST, SHARED_SIZE in os_unix.c); EXCLUSIVE is a write lock
// on the same range.
const (
	lockSharedFirst = 0x40000002
	lockSharedSize  = 510
)

// lockProbeEnv makes the test binary a lock probe (TestMain).
const lockProbeEnv = "DB_TEST_LOCK_PROBE"

// runLockProbe is the child side of probeExclusiveLock: it tries the write
// lock SQLite's EXCLUSIVE takes on path and prints "busy" or "locked".
func runLockProbe(path string) int {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Start: lockSharedFirst, Len: lockSharedSize}
	err = syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk)
	switch {
	case err == nil:
		fmt.Println("locked")
	case errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES):
		fmt.Println("busy")
	default:
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}

// probeExclusiveLock asks a child process whether it could take path
// exclusively now: "busy" or "locked".
func probeExclusiveLock(t *testing.T, path string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^$")
	cmd.Env = append(os.Environ(), lockProbeEnv+"="+path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("probe: %v (stderr %q)", err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// TestHeaderConnector_NewConnectionKeepsReadLock: a pool connection opened
// while another handle of this process holds a read transaction reads the
// file's header (headerConnector) without dropping that handle's SHARED
// lock, so another process still cannot take the file exclusively — the
// exclusion dbencrypt's in-use check and its journal-mode switch rely on.
func TestHeaderConnector_NewConnectionKeepsReadLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	ctx := context.Background()
	tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if got := probeExclusiveLock(t, path); got != "busy" {
		t.Fatalf("with the read transaction open the probe says %q, want busy", got)
	}

	other, err := OpenExistingRW(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	other.SetMaxIdleConns(0)
	for range 3 { // each query opens a new pool connection: a header read each
		if err := other.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	if got := probeExclusiveLock(t, path); got != "busy" {
		t.Fatalf("after new connections the probe says %q, want busy: the read lock was dropped", got)
	}
}
