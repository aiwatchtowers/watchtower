//go:build !darwin && !linux

package sessioncleanup

import (
	"errors"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// renameNoReplace renames from to to, failing when to exists. Without an
// exclusive rename the check and the rename are two steps; to is a fresh
// random trash name, so nothing else is expected there.
func renameNoReplace(from, to string) error {
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: fs.ErrExist}
	}
	return os.Rename(from, to) //nolint:wrapcheck // callers name the move
}

// renameAtNoReplace renames from to to, both in the directory fd, failing
// when to exists (two steps, as renameNoReplace).
func renameAtNoReplace(fd int, from, to string) error {
	var st unix.Stat_t
	if err := unix.Fstatat(fd, to, &st, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, unix.ENOENT) {
		return unix.EEXIST
	}
	return unix.Renameat(fd, from, fd, to) //nolint:wrapcheck // callers name the move
}
