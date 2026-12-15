//go:build unix

package dbfile_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/dbfile"
)

// SQLite's unix VFS takes its SHARED lock as a read lock on these bytes of
// the main file (SHARED_FIRST, SHARED_SIZE in os_unix.c); an EXCLUSIVE lock
// is a write lock on the same range.
const (
	sharedFirst = 0x40000002
	sharedSize  = 510
)

const probeEnv = "DBFILE_TEST_LOCK_PROBE"

func TestMain(m *testing.M) {
	if path := os.Getenv(probeEnv); path != "" {
		os.Exit(runProbe(path))
	}
	os.Exit(m.Run())
}

// runProbe is the child side of probeExclusive: it tries the write lock
// SQLite's EXCLUSIVE takes and prints "busy" or "locked".
func runProbe(path string) int {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: sharedFirst, Len: sharedSize}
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

// probeExclusive asks a child process whether it can take an exclusive
// lock on path's SHARED range now: "busy" or "locked".
func probeExclusive(t *testing.T, path string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^$")
	cmd.Env = append(os.Environ(), probeEnv+"="+path)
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

// holdShared takes the read lock SQLite's SHARED takes, on its own
// descriptor, as a connection of this process would.
func holdShared(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	lk := syscall.Flock_t{Type: syscall.F_RDLCK, Whence: 0, Start: sharedFirst, Len: sharedSize}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		t.Fatal(err)
	}
}

// TestClassify_KeepsTheProcessLocks: classifying a file this process holds a
// SQLite lock on must not drop that lock (closing any descriptor on a file
// drops every POSIX lock the process holds on it), so another process still
// cannot take the file exclusively.
func TestClassify_KeepsTheProcessLocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watchtower.db")
	if err := os.WriteFile(path, plaintextPage(), 0o600); err != nil {
		t.Fatal(err)
	}
	holdShared(t, path)
	if got := probeExclusive(t, path); got != "busy" {
		t.Fatalf("before Classify the probe says %q, want busy", got)
	}
	for range 3 {
		if got, err := dbfile.Classify(path); err != nil || got != dbfile.Plaintext {
			t.Fatalf("Classify = %v, %v", got, err)
		}
	}
	if got := probeExclusive(t, path); got != "busy" {
		t.Fatalf("after Classify the probe says %q, want busy: the read lock was dropped", got)
	}
}

// TestClassify_SwappedInode: a new file renamed over the path is classified
// from its own bytes, not from the descriptor kept for the old one.
func TestClassify_SwappedInode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	if err := os.WriteFile(path, plaintextPage(), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := dbfile.Classify(path); err != nil || got != dbfile.Plaintext {
		t.Fatalf("Classify = %v, %v", got, err)
	}
	next := filepath.Join(dir, "watchtower.db-encrypting")
	if err := os.WriteFile(next, encryptedFirstPage, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	if got, err := dbfile.Classify(path); err != nil || got != dbfile.Encrypted {
		t.Fatalf("after the swap Classify = %v, %v; want encrypted", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got, err := dbfile.Classify(path); err != nil || got != dbfile.Absent {
		t.Fatalf("after the unlink Classify = %v, %v; want absent", got, err)
	}
	// Rewritten in place: the same inode is read afresh.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := dbfile.Classify(path); err != nil || got != dbfile.Absent {
		t.Fatalf("zero bytes: Classify = %v, %v; want absent", got, err)
	}
	if err := os.WriteFile(path, plaintextPage(), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := dbfile.Classify(path); err != nil || got != dbfile.Plaintext {
		t.Fatalf("grown in place: Classify = %v, %v; want plaintext", got, err)
	}
}

// TestClassify_DescriptorsBounded: repeated classifies of the same files
// keep one descriptor per file, and an absent file keeps none.
func TestClassify_DescriptorsBounded(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for i := range 3 {
		p := filepath.Join(dir, fmt.Sprintf("db%d", i))
		if err := os.WriteFile(p, plaintextPage(), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	missing := filepath.Join(dir, "missing.db")
	before := dbfile.HeldDescriptors()
	for range 50 {
		for _, p := range append(paths, missing) {
			if _, err := dbfile.Classify(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := dbfile.HeldDescriptors() - before; got != len(paths) {
		t.Fatalf("descriptors held: %d more, want %d", got, len(paths))
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Classify created %s: %v", missing, err)
	}
}

func plaintextPage() []byte {
	return append([]byte("SQLite format 3\x00"), make([]byte, 84)...)
}

// TestClassifyTransient_KeepsNoDescriptor: files read transiently, removed
// afterwards, leave no descriptor behind (and so no space held on disk).
func TestClassifyTransient_KeepsNoDescriptor(t *testing.T) {
	dir := t.TempDir()
	before := dbfile.HeldDescriptors()
	for i := range 20 {
		p := filepath.Join(dir, fmt.Sprintf("copy%d.db", i))
		if err := os.WriteFile(p, plaintextPage(), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := dbfile.ClassifyTransient(p); err != nil || got != dbfile.Plaintext {
			t.Fatalf("ClassifyTransient = %v, %v", got, err)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if got := dbfile.HeldDescriptors() - before; got != 0 {
		t.Fatalf("descriptors held: %d more, want 0", got)
	}
}

// TestClassifyTransient_KeptFileKeepsLocks: a database Classify has read,
// swapped to a temp name, is read transiently through the kept descriptor,
// so the process's lock on it survives.
func TestClassifyTransient_KeptFileKeepsLocks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "watchtower.db")
	if err := os.WriteFile(path, plaintextPage(), 0o600); err != nil {
		t.Fatal(err)
	}
	holdShared(t, path)
	if got, err := dbfile.Classify(path); err != nil || got != dbfile.Plaintext {
		t.Fatalf("Classify = %v, %v", got, err)
	}
	temp := path + ".encrypting"
	if err := os.Rename(path, temp); err != nil {
		t.Fatal(err)
	}
	before := dbfile.HeldDescriptors()
	for range 3 {
		if got, err := dbfile.ClassifyTransient(temp); err != nil || got != dbfile.Plaintext {
			t.Fatalf("ClassifyTransient = %v, %v", got, err)
		}
	}
	if got := dbfile.HeldDescriptors() - before; got != 0 {
		t.Fatalf("descriptors held: %d more, want 0", got)
	}
	if got := probeExclusive(t, temp); got != "busy" {
		t.Fatalf("after ClassifyTransient the probe says %q, want busy: the read lock was dropped", got)
	}
}
