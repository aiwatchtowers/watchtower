package sessioncleanup

import "golang.org/x/sys/unix"

// renameNoReplace renames from to to, failing when to exists (never
// replacing it, a directory included).
func renameNoReplace(from, to string) error {
	return unix.RenamexNp(from, to, unix.RENAME_EXCL) //nolint:wrapcheck // callers name the move
}
