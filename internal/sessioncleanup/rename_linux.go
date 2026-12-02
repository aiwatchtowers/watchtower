package sessioncleanup

import "golang.org/x/sys/unix"

// renameNoReplace renames from to to, failing when to exists (never
// replacing it, a directory included).
func renameNoReplace(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE) //nolint:wrapcheck // callers name the move
}

// renameAtNoReplace renames from to to, both in the directory fd, failing
// when to exists.
func renameAtNoReplace(fd int, from, to string) error {
	return unix.Renameat2(fd, from, fd, to, unix.RENAME_NOREPLACE) //nolint:wrapcheck // callers name the move
}

// volumeCaseSensitive: Linux filesystems tell names apart by case.
func volumeCaseSensitive(string) bool { return true }
