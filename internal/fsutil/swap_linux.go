package fsutil

import (
	"os"

	"golang.org/x/sys/unix"
)

// renameSwapOS exchanges a and b with renameat2(RENAME_EXCHANGE).
func renameSwapOS(a, b string) error {
	if err := unix.Renameat2(unix.AT_FDCWD, a, unix.AT_FDCWD, b, unix.RENAME_EXCHANGE); err != nil {
		return &os.LinkError{Op: "renameat2", Old: a, New: b, Err: err}
	}
	return nil
}
