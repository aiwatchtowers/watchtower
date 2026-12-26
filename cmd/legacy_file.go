package cmd

import (
	"errors"
	"io/fs"
	"os"
)

// legacyFile is the path of a sign-in file from before there were accounts:
// one per service, moved into the first account's sign-in by the
// ensureLegacy steps and never written again.
type legacyFile string

// Exists reports whether the file is there.
func (f legacyFile) Exists() (bool, error) {
	_, err := os.Lstat(string(f))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Delete removes the file; nil when there is none.
func (f legacyFile) Delete() error {
	if err := os.Remove(string(f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
