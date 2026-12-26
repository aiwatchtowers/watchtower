package dbencrypt

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"watchtower/internal/dbfile"
	"watchtower/internal/fsutil"
)

// companions are the files SQLite keeps beside a database.
var companions = []string{"-wal", "-shm", "-journal"}

// ErrNotACopy is returned by DeleteCopies when a named file is not (or no
// longer) a plaintext copy of the database. Nothing is deleted then.
var ErrNotACopy = errors.New("dbencrypt: not a plaintext copy")

// NotACopyError names the file that failed DeleteCopies' check. It matches
// ErrNotACopy under errors.Is.
type NotACopyError struct{ Name string }

func (e *NotACopyError) Error() string { return fmt.Sprintf("%s: %s", ErrNotACopy, e.Name) }

// Is makes errors.Is(err, ErrNotACopy) hold.
func (e *NotACopyError) Is(target error) bool { return target == ErrNotACopy }

// Copy is an older unencrypted copy of the database beside it (spec §9).
type Copy struct {
	Name string `json:"name"`
	// Bytes counts the file and its -wal/-shm/-journal.
	Bytes int64 `json:"bytes"`
}

// FindCopies lists the plaintext copies in dir, sorted by name (spec §9,
// R12): regular files directly in dir (no symlink, no subfolder) whose first
// 16 bytes are the SQLite header, other than the databases in Files, their
// companions and the step's own SuffixEncrypting files. It reads headers
// only and never opens SQLite. An unreadable candidate is an error.
func FindCopies(dir string) ([]Copy, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("dbencrypt: list copies: %w", err)
	}
	copies := []Copy{}
	for _, e := range entries {
		ok, err := isCopy(dir, e.Name())
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		size, err := copySize(dir, e.Name())
		if err != nil {
			return nil, err
		}
		copies = append(copies, Copy{Name: e.Name(), Bytes: size})
	}
	sort.Slice(copies, func(i, j int) bool { return copies[i].Name < copies[j].Name })
	return copies, nil
}

// DeleteCopies deletes the named copies in dir with their -wal/-shm/-journal.
// Every name is checked again first; if any is not a plaintext copy by
// FindCopies' rule (a path separator or a ".." component included), it
// returns a *NotACopyError for the first such name and deletes nothing.
// The directory is fsynced after the removals.
func DeleteCopies(dir string, names []string) error {
	for _, name := range names {
		ok, err := isCopy(dir, name)
		if err != nil {
			return err
		}
		if !ok {
			return &NotACopyError{Name: name}
		}
	}
	var errs []error
	for _, name := range names {
		for _, suffix := range append([]string{""}, companions...) {
			err := os.Remove(filepath.Join(dir, name+suffix))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("dbencrypt: delete copy: %w", err))
			}
		}
	}
	if err := fsutil.SyncDir(dir); err != nil {
		errs = append(errs, fmt.Errorf("dbencrypt: delete copies: sync directory: %w", err))
	}
	return errors.Join(errs...)
}

// isCopy applies spec §9's rule to one name in dir. A name that is not a
// plain file name, or a file that is gone, is simply not a copy.
func isCopy(dir, name string) (bool, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || isOwnFile(name) {
		return false, nil
	}
	path := filepath.Join(dir, name)
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("dbencrypt: list copies: %w", err)
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}
	// Transient: no SQLite handle in this process opens a copy, and a kept
	// descriptor would hold a deleted copy's space.
	state, err := dbfile.ClassifyTransient(path)
	if err != nil {
		return false, err
	}
	return state == dbfile.Plaintext, nil
}

// isOwnFile reports the databases, their temps and the companions of both.
// The match ignores case: on a case-insensitive disk "Watchtower.DB" is the
// live database.
func isOwnFile(name string) bool {
	for _, db := range Files {
		for _, base := range []string{db, db + SuffixEncrypting} {
			for _, suffix := range append([]string{""}, companions...) {
				if strings.EqualFold(name, base+suffix) {
					return true
				}
			}
		}
	}
	return false
}

// copySize sums the copy and whichever companions exist.
func copySize(dir, name string) (int64, error) {
	var total int64
	for _, suffix := range append([]string{""}, companions...) {
		info, err := os.Lstat(filepath.Join(dir, name+suffix))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return 0, fmt.Errorf("dbencrypt: size of copy: %w", err)
		}
		total += info.Size()
	}
	return total, nil
}
