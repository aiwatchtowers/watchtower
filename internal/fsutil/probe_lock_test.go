package fsutil

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A missing lock file (or its directory) is a free lock, and the probe
// creates neither: it opens without O_CREAT.
func TestProbeLockFile_MissingIsFreeAndCreatesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chat_turns")
	path := filepath.Join(dir, "7.lock")
	held, err := ProbeLockFile(path)
	if err != nil || held {
		t.Fatalf("missing directory: held=%v err=%v, want free", held, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the probe created the directory: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	held, err = ProbeLockFile(path)
	if err != nil || held {
		t.Fatalf("missing file: held=%v err=%v, want free", held, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the probe created the file: %v", err)
	}
}

// A lock another holder has is running.
func TestProbeLockFile_HeldIsRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "7.lock")
	unlock, err := LockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	held, err := ProbeLockFile(path)
	if err != nil || !held {
		t.Fatalf("held=%v err=%v, want held", held, err)
	}
	unlock()
	held, err = ProbeLockFile(path)
	if err != nil || held {
		t.Fatalf("after unlock: held=%v err=%v, want free", held, err)
	}
}

// A probe that found the lock free lets go of it at once: the next taker
// gets it without waiting.
func TestProbeLockFile_FreeIsReleasedAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "7.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := ProbeLockFile(path)
	if err != nil || held {
		t.Fatalf("held=%v err=%v, want free", held, err)
	}
	unlock, ok, err := TryLockFile(path)
	if err != nil || !ok {
		t.Fatalf("after a probe the lock is still taken: ok=%v err=%v", ok, err)
	}
	unlock()
}
