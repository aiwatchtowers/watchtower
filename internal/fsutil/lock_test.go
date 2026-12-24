package fsutil

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestLockFile_ExcludesUntilUnlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.lock")
		unlock, err := LockFile(context.Background(), path)
		if err != nil {
			t.Fatalf("first lock: %v", err)
		}

		acquired := make(chan func(), 1)
		go func() {
			u, err := LockFile(context.Background(), path)
			if err != nil {
				t.Errorf("second lock: %v", err)
				close(acquired)
				return
			}
			acquired <- u
		}()

		// On the bubble's clock: six of LockFile's retries pass, nothing else.
		select {
		case <-acquired:
			t.Fatal("second lock acquired while the first is held")
		case <-time.After(150 * time.Millisecond):
		}
		unlock()
		if u, ok := <-acquired; ok {
			u()
		}
	})
}

func TestLockFile_ContextCancelStopsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.lock")
		unlock, err := LockFile(context.Background(), path)
		if err != nil {
			t.Fatalf("first lock: %v", err)
		}
		defer unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := LockFile(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestTryLockFile_SecondHolderGetsFalse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	unlock, ok, err := TryLockFile(path)
	if err != nil || !ok {
		t.Fatalf("first: ok=%v err=%v", ok, err)
	}
	if _, ok2, err := TryLockFile(path); err != nil || ok2 {
		t.Fatalf("second: ok=%v err=%v, want false, nil", ok2, err)
	}
	unlock()
	unlock2, ok3, err := TryLockFile(path)
	if err != nil || !ok3 {
		t.Fatalf("after unlock: ok=%v err=%v", ok3, err)
	}
	unlock2()
}

func TestLockFileShared(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	one, err := LockFileShared(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	two, err := LockFileShared(context.Background(), path)
	if err != nil {
		t.Fatalf("a second shared holder: %v", err)
	}
	one()
	if _, ok, err := TryLockFile(path); ok || err != nil {
		t.Fatalf("exclusive beside a shared holder: %v, %v", ok, err)
	}
	two()
	exclusive, ok, err := TryLockFile(path)
	if !ok || err != nil {
		t.Fatalf("exclusive on a free lock: %v, %v", ok, err)
	}
	defer exclusive()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if _, err := LockFileShared(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shared beside an exclusive holder: %v", err)
	}
}
