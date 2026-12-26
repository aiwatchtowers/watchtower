package dbkey

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// readDevKey reads dir/dbkey.dev: missing is ErrKeyFileMissing, a wrong size
// is ErrSidecarCorrupt. It loads only a regular file that nobody but its owner
// can read or write (no symlink, FIFO, socket or folder), and checks the open
// file, so no other one can take its place in between; else it is
// ErrKeyFileExposed. A regular file that cannot be opened is a read error.
func readDevKey(dir string) ([]byte, error) {
	path := filepath.Join(dir, DevKeyFile)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, ErrKeyFileMissing
	case errors.Is(err, syscall.ELOOP):
		return nil, fmt.Errorf("%w: it is a symlink", ErrKeyFileExposed)
	case err != nil:
		// A socket cannot be opened at all.
		if info, lerr := os.Lstat(path); lerr == nil && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: its mode is %v", ErrKeyFileExposed, info.Mode())
		}
		return nil, fmt.Errorf("dbkey: read %s: %w", DevKeyFile, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("dbkey: stat %s: %w", DevKeyFile, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%w: its mode is %v", ErrKeyFileExposed, info.Mode())
	}
	if info.Size() != KeyLen {
		return nil, fmt.Errorf("%w: %s is %d bytes, want %d", ErrSidecarCorrupt, DevKeyFile, info.Size(), KeyLen)
	}
	key := make([]byte, KeyLen)
	if _, err := io.ReadFull(f, key); err != nil {
		clear(key)
		return nil, fmt.Errorf("dbkey: read %s: %w", DevKeyFile, err)
	}
	return key, nil
}

// setAsideLoneDevKey renames a dbkey.dev that has no dbkey.json to
// dbkey.dev.stale-<stamp>: it may be the last copy of a key. No file is fine;
// a taken name is fs.ErrExist, with nothing changed.
func setAsideLoneDevKey(dir, stamp string) error {
	path := filepath.Join(dir, DevKeyFile)
	switch _, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("dbkey: stat %s: %w", DevKeyFile, err)
	}
	aside := path + ".stale-" + stamp
	if err := requireAbsent(aside); err != nil {
		return fmt.Errorf("dbkey: set aside %s: %w", DevKeyFile, err)
	}
	if err := os.Rename(path, aside); err != nil {
		return fmt.Errorf("dbkey: set aside %s: %w", DevKeyFile, err)
	}
	return syncDir(dir)
}

// requireAbsent is fs.ErrExist when path has anything at it.
func requireAbsent(path string) error {
	switch _, err := os.Lstat(path); {
	case err == nil:
		return fmt.Errorf("dbkey: %s: %w", filepath.Base(path), fs.ErrExist)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("dbkey: stat %s: %w", filepath.Base(path), err)
	}
	return nil
}

// writeDevKey writes dir/dbkey.dev at 0600 through a temporary file, a
// rename and a directory fsync, so a crash leaves the old file or the new. An
// error leaves neither the temporary file nor dbkey.dev when it made them.
func writeDevKey(dir string, key []byte) error {
	tmp := filepath.Join(dir, DevKeyFile+".tmp")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("dbkey: remove %s: %w", filepath.Base(tmp), err)
	}
	if err := writeNewFile(tmp, key); err != nil {
		return err
	}
	path := filepath.Join(dir, DevKeyFile)
	if err := renameFile(tmp, path); err != nil {
		return errors.Join(fmt.Errorf("dbkey: rename %s: %w", DevKeyFile, err), removeMade(tmp))
	}
	if err := syncDir(dir); err != nil {
		return errors.Join(err, removeMade(path))
	}
	return nil
}
