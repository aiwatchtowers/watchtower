package sessioncleanup

import "golang.org/x/sys/unix"

// renameNoReplace renames from to to, failing when to exists (never
// replacing it, a directory included).
func renameNoReplace(from, to string) error {
	return unix.RenamexNp(from, to, unix.RENAME_EXCL) //nolint:wrapcheck // callers name the move
}

// renameAtNoReplace renames from to to, both in the directory fd, failing
// when to exists.
func renameAtNoReplace(fd int, from, to string) error {
	return unix.RenameatxNp(fd, from, fd, to, unix.RENAME_EXCL) //nolint:wrapcheck // callers name the move
}

// pcCaseSensitive is darwin's _PC_CASE_SENSITIVE pathconf name.
const pcCaseSensitive = 11

// volumeCaseSensitive: the volume holding dir tells names apart by case
// (pathconf _PC_CASE_SENSITIVE); an answer that cannot be read is false.
func volumeCaseSensitive(dir string) bool {
	v, err := unix.Pathconf(dir, pcCaseSensitive)
	return err == nil && v == 1
}
