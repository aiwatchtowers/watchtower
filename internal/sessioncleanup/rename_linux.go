package sessioncleanup

import "golang.org/x/sys/unix"

// renameNoReplace renames from to to, failing when to exists (never
// replacing it, a directory included).
func renameNoReplace(from, to string) error {
	return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE) //nolint:wrapcheck // callers name the move
}
