package dbkey

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// readDevKey reads dir/dbkey.dev: missing is ErrKeyMissing, a wrong size is
// ErrSidecarCorrupt.
func readDevKey(dir string) ([]byte, error) {
	key, err := os.ReadFile(filepath.Join(dir, DevKeyFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: no %s", ErrKeyMissing, DevKeyFile)
	}
	if err != nil {
		return nil, fmt.Errorf("dbkey: read %s: %w", DevKeyFile, err)
	}
	if len(key) != KeyLen {
		clear(key)
		return nil, fmt.Errorf("%w: %s is %d bytes, want %d", ErrSidecarCorrupt, DevKeyFile, len(key), KeyLen)
	}
	return key, nil
}

// writeDevKey writes dir/dbkey.dev at 0600 through a temporary file, a
// rename and a directory fsync, so a crash leaves the old file or the new.
func writeDevKey(dir string, key []byte) error {
	tmp := filepath.Join(dir, DevKeyFile+".tmp")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("dbkey: remove %s: %w", filepath.Base(tmp), err)
	}
	if err := writeNewFile(tmp, key); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, DevKeyFile)); err != nil {
		return fmt.Errorf("dbkey: rename %s: %w", DevKeyFile, err)
	}
	return syncDir(dir)
}
