//go:build darwin || linux

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

func writeSwapFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readSwapFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSwapFiles_Exchanges(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "watchtower.db")
	b := filepath.Join(dir, "watchtower.db.encrypting")
	writeSwapFile(t, a, "plain")
	writeSwapFile(t, b, "cipher")

	// A watcher stats both names until told to stop; it must never see
	// either one missing, which a two-rename fallback would show.
	var stop atomic.Bool
	var missing atomic.Int64
	var checks atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			for _, p := range []string{a, b} {
				if _, err := os.Lstat(p); err != nil {
					missing.Add(1)
				}
			}
			checks.Add(1)
		}
	}()

	// An even number of swaps leaves the contents where they started; one
	// more swaps them. Many swaps give the watcher time to catch a gap.
	const rounds = 201
	for i := 0; i < rounds; i++ {
		if err := SwapFiles(a, b); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("swap %d: %v", i, err)
		}
	}
	stop.Store(true)
	wg.Wait()

	if got := readSwapFile(t, a); got != "cipher" {
		t.Errorf("a = %q, want cipher", got)
	}
	if got := readSwapFile(t, b); got != "plain" {
		t.Errorf("b = %q, want plain", got)
	}
	if checks.Load() == 0 {
		t.Fatal("the watcher never ran")
	}
	if n := missing.Load(); n != 0 {
		t.Errorf("a name was missing %d times during the swaps", n)
	}
}

func TestSwapFiles_MissingSide(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "watchtower.db")
	b := filepath.Join(dir, "watchtower.db.encrypting")
	writeSwapFile(t, a, "plain")

	err := SwapFiles(a, b)
	if err == nil {
		t.Fatal("SwapFiles with a missing side: want an error")
	}
	if errors.Is(err, ErrSwapUnsupported) {
		t.Errorf("a missing side read as unsupported: %v", err)
	}
	if got := readSwapFile(t, a); got != "plain" {
		t.Errorf("a = %q after a failed swap, want plain", got)
	}
	if _, err := os.Lstat(b); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("b exists after a failed swap: %v", err)
	}
}

func TestSwapFiles_DifferentDirectories(t *testing.T) {
	a := filepath.Join(t.TempDir(), "a")
	b := filepath.Join(t.TempDir(), "b")
	writeSwapFile(t, a, "A")
	writeSwapFile(t, b, "B")

	if err := SwapFiles(a, b); err == nil {
		t.Fatal("SwapFiles across directories: want an error")
	}
	if readSwapFile(t, a) != "A" || readSwapFile(t, b) != "B" {
		t.Error("a refused swap changed the files")
	}
}

func TestSwapFiles_UnsupportedIsNamed(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	b := filepath.Join(dir, "b")
	writeSwapFile(t, a, "A")
	writeSwapFile(t, b, "B")

	for _, errno := range []syscall.Errno{syscall.ENOTSUP, syscall.EINVAL, syscall.ENOSYS} {
		t.Run(errno.Error(), func(t *testing.T) {
			orig := renameSwap
			renameSwap = func(string, string) error {
				return &os.LinkError{Op: "swap", Old: a, New: b, Err: errno}
			}
			t.Cleanup(func() { renameSwap = orig })

			err := SwapFiles(a, b)
			if !errors.Is(err, ErrSwapUnsupported) {
				t.Fatalf("err = %v, want ErrSwapUnsupported", err)
			}
			if !errors.Is(err, errno) {
				t.Errorf("err = %v, want the errno kept", err)
			}
		})
	}

	t.Run("other errors are not unsupported", func(t *testing.T) {
		orig := renameSwap
		renameSwap = func(string, string) error { return syscall.EACCES }
		t.Cleanup(func() { renameSwap = orig })

		if err := SwapFiles(a, b); err == nil || errors.Is(err, ErrSwapUnsupported) {
			t.Fatalf("err = %v, want a plain error", err)
		}
	})
}
