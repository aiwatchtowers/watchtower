package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ErrSwapUnsupported is returned by SwapFiles when the volume or the kernel
// has no atomic exchange of two names (a volume that is not APFS or HFS+ on
// macOS, an old kernel or a filesystem without RENAME_EXCHANGE on Linux).
// Callers treat it as "this disk cannot do it" and write nothing: there is no
// two-rename fallback, because between the two renames one name would be
// missing and a creating open elsewhere would make an empty file there.
var ErrSwapUnsupported = errors.New("fsutil: atomic swap not supported on this volume")

// renameSwap exchanges two names atomically; a seam so a test can force an
// errno. The per-OS files set it.
var renameSwap = renameSwapOS

// SwapFiles atomically exchanges the names a and b, which must both exist and
// sit in the same directory: every reader sees either the old pair or the
// swapped pair, never one name missing. It then fsyncs the directory so the
// exchange survives a crash. ENOTSUP, EINVAL and ENOSYS from the kernel wrap
// ErrSwapUnsupported (keeping the errno); any other failure means nothing was
// renamed. An error from the directory fsync comes after a done swap.
func SwapFiles(a, b string) error {
	dir := filepath.Dir(a)
	if filepath.Dir(b) != dir {
		return fmt.Errorf("fsutil: swap %s and %s: not in one directory", a, b)
	}
	if err := renameSwap(a, b); err != nil {
		if swapUnsupported(err) {
			return fmt.Errorf("%w: swap %s and %s: %w", ErrSwapUnsupported, filepath.Base(a), filepath.Base(b), err)
		}
		return fmt.Errorf("fsutil: swap %s and %s: %w", filepath.Base(a), filepath.Base(b), err)
	}
	if err := SyncDir(dir); err != nil {
		return fmt.Errorf("fsutil: swap %s and %s: sync directory: %w", filepath.Base(a), filepath.Base(b), err)
	}
	return nil
}

// swapUnsupported reports the errnos that mean "no atomic swap here".
func swapUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSYS)
}

// SyncDir fsyncs a directory so a rename or removal inside it is durable.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}
