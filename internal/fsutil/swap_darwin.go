package fsutil

import (
	"os"

	"golang.org/x/sys/unix"
)

// renameSwapOS exchanges a and b with renameatx_np(RENAME_SWAP) (APFS, HFS+).
func renameSwapOS(a, b string) error {
	if err := unix.RenameatxNp(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_SWAP); err != nil {
		return &os.LinkError{Op: "renameatx_np", Old: a, New: b, Err: err}
	}
	return nil
}
