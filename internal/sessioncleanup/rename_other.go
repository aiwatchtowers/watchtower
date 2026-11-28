//go:build !darwin && !linux

package sessioncleanup

import (
	"errors"
	"io/fs"
	"os"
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
