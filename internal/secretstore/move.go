package secretstore

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"watchtower/internal/fsutil"
)

// Sign-ins were files once (Kind.FileName). A file still there is read and
// moved into the backend; nothing writes one any more, except an older
// Watchtower that is still running. Between a file and a row the newer wins:
// the file's modification time against the row's.

// errReadBack: the backend gave back something else than was just saved.
var errReadBack = errors.New("it reads back differently")

// oldFile is what one of those files held when it was read.
type oldFile struct {
	path  string
	value []byte
	info  os.FileInfo
}

// readOldFile reads path; fs.ErrNotExist when there is none.
func readOldFile(path string) (oldFile, error) {
	info, err := os.Stat(path)
	if err != nil {
		return oldFile{}, err
	}
	value, err := os.ReadFile(path)
	if err != nil {
		return oldFile{}, err
	}
	return oldFile{path: path, value: value, info: info}, nil
}

// newerThan compares in the row's precision; an equal time is not newer.
func (f oldFile) newerThan(updatedAt time.Time) bool {
	return updatedAt.Before(f.info.ModTime().Truncate(time.Millisecond))
}

// remove deletes the file, unless it is not the one that was read.
func (f oldFile) remove() error {
	now, err := os.Stat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(now, f.info) || now.Size() != f.info.Size() || !now.ModTime().Equal(f.info.ModTime()) {
		return errors.New("it changed meanwhile")
	}
	return removeSynced(f.path)
}

// removeSynced deletes path, nil when it is not there.
func removeSynced(path string) error {
	if err := os.Remove(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	// A deletion the disk forgets only leaves an older file to move again.
	_ = fsutil.SyncDir(filepath.Dir(path))
	return nil
}

func (i Item) oldPath() string { return filepath.Join(i.Dir, i.Kind.FileName(i.AccountID)) }

func (i Item) lockPath() string { return i.oldPath() + ".lock" }

// load is Load on b, moving the old file if there is one.
func (i Item) load(b Backend) ([]byte, error) {
	f, err := readOldFile(i.oldPath())
	if err != nil {
		return i.loadRow(b, err)
	}
	unlock, ok, err := fsutil.TryLockFile(i.lockPath())
	if err != nil || !ok {
		// Busy, often by this very process: change nothing.
		value, updatedAt, err := b.Get(i.Dir, i.Kind, i.AccountID)
		if err != nil || f.newerThan(updatedAt) {
			return f.value, nil
		}
		return value, nil
	}
	defer unlock()
	// Another process may have moved or replaced it before this lock.
	f, err = readOldFile(i.oldPath())
	if err != nil {
		return i.loadRow(b, err)
	}
	value, err := i.move(b, f)
	if errors.Is(err, errReadBack) {
		log.Printf("sign-ins: the %s file of account %d stays: %v", i.Kind, i.AccountID, err)
	}
	return value, nil
}

// loadRow is load when the old file could not be read (fileErr).
func (i Item) loadRow(b Backend, fileErr error) ([]byte, error) {
	value, _, err := b.Get(i.Dir, i.Kind, i.AccountID)
	if errors.Is(err, fs.ErrNotExist) && !errors.Is(fileErr, fs.ErrNotExist) {
		// There is a sign-in, only not a readable one.
		return nil, fmt.Errorf("%w: reading the old file of the %s sign-in of account %d: %s",
			ErrUnavailable, i.Kind, i.AccountID, fileErr.Error())
	}
	return value, err
}

// move saves f's value in the backend, unless the row there is newer, and
// then deletes the file. value is the sign-in to use, whatever happened; an
// error says why the file stays. The caller holds the lock.
func (i Item) move(b Backend, f oldFile) (value []byte, err error) {
	stored, err := b.Put(i.Dir, i.Kind, i.AccountID, f.value, f.info.ModTime())
	if err != nil {
		return f.value, err
	}
	putBy := time.Now()
	row, updatedAt, err := b.Get(i.Dir, i.Kind, i.AccountID)
	if !stored && errors.Is(err, ErrSignInAgain) {
		// The newer row's key is lost: the file is the only readable copy.
		if _, err := b.Put(i.Dir, i.Kind, i.AccountID, f.value, time.Time{}); err != nil {
			return f.value, err
		}
		stored, putBy = true, time.Now()
		row, updatedAt, err = b.Get(i.Dir, i.Kind, i.AccountID)
	}
	if err != nil {
		return f.value, err
	}
	// A row written after this Put is a sign-in made meanwhile: it wins.
	if stored && !bytes.Equal(row, f.value) && !updatedAt.After(putBy) {
		return f.value, errReadBack
	}
	return row, f.remove()
}

// dropOldFile deletes the old file of a value that was just saved. The row
// is newer, so a file that stays never wins; the next Load tries again.
func (i Item) dropOldFile() {
	if err := removeSynced(i.oldPath()); err != nil {
		log.Printf("sign-ins: the old %s file of account %d stays: %v", i.Kind, i.AccountID, err)
	}
}

// oldFileExists reports whether the old file is there, readable or not.
func (i Item) oldFileExists() (bool, error) {
	_, err := os.Lstat(i.oldPath())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: looking up the old file of the %s sign-in of account %d: %s",
			ErrUnavailable, i.Kind, i.AccountID, err.Error())
	}
	return true, nil
}

// ImportFile moves the sign-in in path, a file of another name than this
// item's own, into the store and deletes it. A saved value newer than the
// file wins. On an error path is still there; fs.ErrNotExist when it never
// was. The caller holds the lock.
func (i Item) ImportFile(path string) error {
	b, err := current()
	if err != nil {
		return err
	}
	f, err := readOldFile(path)
	if err != nil {
		return fmt.Errorf("reading the old sign-in file: %w", err)
	}
	_, err = i.move(b, f)
	if err != nil {
		return fmt.Errorf("moving %s into the %s sign-in of account %d: %w", filepath.Base(path), i.Kind, i.AccountID, err)
	}
	return nil
}

var oldFileName = regexp.MustCompile(`^([a-z_]+)_(\d+)\.json$`)

// parseOldFileName is Kind.FileName's reverse.
func parseOldFileName(name string) (k Kind, id int64, ok bool) {
	m := oldFileName.FindStringSubmatch(name)
	if m == nil {
		return "", 0, false
	}
	id, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return "", 0, false
	}
	for _, k := range Kinds() {
		if string(k) == m[1] && k.FileName(id) == name {
			return k, id, true
		}
	}
	return "", 0, false
}

// MoveAll moves every old file in dir, an account's or an orphan's, so that
// none waits for its first Load. It returns how many are gone; logf gets one
// line for each that stays, never a value.
func MoveAll(dir string, logf func(format string, args ...any)) (moved int) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil {
		logf("sign-ins: looking for old files: %v", err)
		return 0
	}
	for _, e := range entries {
		k, id, ok := parseOldFileName(e.Name())
		if !ok {
			continue
		}
		i := Item{Dir: dir, Kind: k, AccountID: id}
		if err := i.moveNow(); err != nil {
			logf("sign-ins: the old %s file of account %d stays: %v", k, id, err)
			continue
		}
		moved++
	}
	return moved
}

// moveNow moves i's old file; an error when it stays.
func (i Item) moveNow() error {
	b, err := current()
	if err != nil {
		return err
	}
	unlock, ok, err := fsutil.TryLockFile(i.lockPath())
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("it is in use now")
	}
	defer unlock()
	f, err := readOldFile(i.oldPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = i.move(b, f)
	return err
}
