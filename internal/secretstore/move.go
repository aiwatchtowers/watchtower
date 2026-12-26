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

var (
	// errReadBack: the backend gave back something else than was just saved.
	errReadBack = fmt.Errorf("%w: it reads back differently", ErrUnavailable)
	// errNotRemoved: the value is saved, only its old file is still there.
	errNotRemoved = errors.New("it is saved, but the file could not be deleted")
	// errChanged: the file is not the one that was read any more.
	errChanged = errors.New("it changed meanwhile")
)

// oldFile is what one of those files held when it was read.
type oldFile struct {
	path  string
	value []byte
	info  os.FileInfo
}

// readOldFile reads path; fs.ErrNotExist when there is none. Anything but a
// regular file is an error: reading a named pipe would wait for a writer.
func readOldFile(path string) (oldFile, error) {
	info, err := os.Stat(path)
	if err != nil {
		return oldFile{}, err
	}
	if !info.Mode().IsRegular() {
		return oldFile{}, errors.New("it is not a regular file")
	}
	value, err := os.ReadFile(path)
	if err != nil {
		return oldFile{}, err
	}
	return oldFile{path: path, value: value, info: info}, nil
}

// time is when the file was written, in the row's precision.
func (f oldFile) time() time.Time { return f.info.ModTime().UTC().Truncate(time.Millisecond) }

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
		return errChanged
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

// lockPath is the account's lock. A client record is under the lock of the
// sign-in it serves, which a removal and a purge hold over both.
func (i Item) lockPath() string {
	switch i.Kind {
	case GoogleCredentials:
		i.Kind = GoogleToken
	case JiraClient:
		i.Kind = JiraToken
	case LinearClient:
		i.Kind = LinearToken
	case OutlookClient:
		i.Kind = IMAPCredentials
	case SlackToken, GoogleToken, JiraToken, LinearToken, IMAPCredentials, CalDAVCredentials, MCPSecret:
	}
	return i.oldPath() + ".lock"
}

// load is Load on b, moving the old file if there is one.
func (i Item) load(b Backend) ([]byte, error) {
	f, err := readOldFile(i.oldPath())
	if err != nil {
		value, _, err := i.loadRow(b, err)
		return value, err
	}
	unlock, ok, err := fsutil.TryLockFile(i.lockPath())
	if err != nil || !ok {
		// Busy, often by this very process: change nothing.
		return i.choose(b, f)
	}
	defer unlock()
	// Another process may have moved or replaced it before this lock.
	f, err = readOldFile(i.oldPath())
	if err != nil {
		value, _, err := i.loadRow(b, err)
		return value, err
	}
	value, err := i.move(b, f)
	switch {
	case err == nil:
		return value, nil
	case errors.Is(err, errReadBack):
		log.Printf("sign-ins: the %s file of account %d stays: %v", i.Kind, i.AccountID, err)
		return f.value, nil
	case errors.Is(err, errChanged):
		// An older Watchtower saved during the move: f is a sign-in that was
		// replaced, and using it can sign the account out.
		if f, err = readOldFile(i.oldPath()); err != nil {
			value, _, err := i.loadRow(b, err)
			return value, err
		}
	}
	return i.choose(b, f)
}

// loadRow reads the row; fileErr is why the old file was not read.
func (i Item) loadRow(b Backend, fileErr error) ([]byte, time.Time, error) {
	value, updatedAt, err := b.Get(i.Dir, i.Kind, i.AccountID)
	if errors.Is(err, fs.ErrNotExist) && fileErr != nil && !errors.Is(fileErr, fs.ErrNotExist) {
		// There is a sign-in, only not a readable one.
		return nil, time.Time{}, fmt.Errorf("%w: reading the old file of the %s sign-in of account %d: %s",
			ErrUnavailable, i.Kind, i.AccountID, fileErr.Error())
	}
	return value, updatedAt, err
}

// choose is the sign-in to use while f stays; it changes nothing. The newer
// of f and the row wins. f also stands in for a row that can never be read
// again, but not for a newer one that cannot be read now: f is then a sign-in
// that was replaced, and using it can sign the account out.
func (i Item) choose(b Backend, f oldFile) ([]byte, error) {
	value, updatedAt, err := b.Get(i.Dir, i.Kind, i.AccountID)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, ErrSignInAgain):
		return f.value, nil
	case err != nil && (updatedAt.IsZero() || updatedAt.After(f.time())):
		return nil, err
	case err != nil || updatedAt.Before(f.time()):
		return f.value, nil //nolint:nilerr // an older row that cannot be read is no reason not to use the newer file
	}
	return value, nil
}

// move saves f's value in the backend, unless the row there is newer, and
// then deletes the file. The row gets the file's own time: what an older
// Watchtower writes to the file meanwhile is newer than the row and moves
// next time. On an error the file stays. The caller holds the lock.
func (i Item) move(b Backend, f oldFile) (value []byte, err error) {
	row, err := i.copyIn(b, f)
	if err != nil {
		return nil, err
	}
	if err := f.remove(); err != nil {
		return nil, fmt.Errorf("%w: %w", errNotRemoved, err)
	}
	return row, nil
}

// copyIn is move without the delete.
func (i Item) copyIn(b Backend, f oldFile) (value []byte, err error) {
	at := f.time()
	stored, err := b.Put(i.Dir, i.Kind, i.AccountID, f.value, at)
	if err != nil {
		return nil, err
	}
	row, updatedAt, err := b.Get(i.Dir, i.Kind, i.AccountID)
	if !stored && errors.Is(err, ErrSignInAgain) {
		// The newer row's key is lost: the file is the only readable copy. It
		// goes over that row, not over a sign-in saved since.
		at = justAfter(updatedAt)
		if stored, err = b.Put(i.Dir, i.Kind, i.AccountID, f.value, at); err != nil {
			return nil, err
		}
		row, updatedAt, err = b.Get(i.Dir, i.Kind, i.AccountID)
	}
	if err != nil {
		return nil, err
	}
	// A row of another time is a sign-in saved since this Put: it wins.
	if stored && updatedAt.Equal(at) && !bytes.Equal(row, f.value) {
		return nil, errReadBack
	}
	return row, nil
}

// justAfter is the time that replaces a row of time t and none saved later.
func justAfter(t time.Time) time.Time { return t.Add(time.Millisecond) }

// checkWritable is CheckWritable on b.
func (i Item) checkWritable(b Backend) error {
	f, fileErr := readOldFile(i.oldPath())
	if fileErr == nil {
		if _, err := i.move(b, f); err != nil && !errors.Is(err, errNotRemoved) {
			return err
		}
	}
	value, updatedAt, err := i.loadRow(b, fileErr)
	if err != nil {
		return err
	}
	// Not as of now: a file written meanwhile stays the newer one.
	_, err = b.Put(i.Dir, i.Kind, i.AccountID, value, justAfter(updatedAt))
	return err
}

// dropOldFile deletes the old file of a value that was just saved. A file
// that stays is older than the row, unless an older Watchtower writes it
// again; the next Load compares them.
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
func (i Item) ImportFile(path string) error { return i.takeFile(path, i.move) }

// CopyFile is ImportFile for a caller that deletes the file itself, with
// others and in an order that matters.
func (i Item) CopyFile(path string) error { return i.takeFile(path, i.copyIn) }

func (i Item) takeFile(path string, take func(Backend, oldFile) ([]byte, error)) error {
	b, err := current()
	if err != nil {
		return err
	}
	f, err := readOldFile(path)
	if err != nil {
		return fmt.Errorf("reading the old sign-in file: %w", err)
	}
	if _, err := take(b, f); err != nil {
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

// An older Watchtower's save wrote <file name>.tmp or .tmp-<digits> first and
// renamed it. One that stopped in between left it, with a sign-in anyone can
// read. It is deleted, never taken for a sign-in: that save did not finish.
var stagingFileName = regexp.MustCompile(`^(.+\.json)\.tmp(-\d+)?$`)

// parseStagingFileName is parseOldFileName for a staging file.
func parseStagingFileName(name string) (k Kind, id int64, ok bool) {
	m := stagingFileName.FindStringSubmatch(name)
	if m == nil {
		return "", 0, false
	}
	return parseOldFileName(m[1])
}

// removeStaging deletes i's staging files. The caller holds the lock.
func (i Item) removeStaging() error {
	entries, err := os.ReadDir(i.Dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var errs []error
	for _, e := range entries {
		if k, id, ok := parseStagingFileName(e.Name()); ok && k == i.Kind && id == i.AccountID {
			errs = append(errs, removeSynced(filepath.Join(i.Dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// MoveAll moves every old file in dir, an account's or an orphan's, so that
// none waits for its first Load, and deletes the staging files. It returns how
// many old files are gone; logf gets one line for each file that stays, never
// a value.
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
		if k, id, ok := parseStagingFileName(e.Name()); ok {
			i := Item{Dir: dir, Kind: k, AccountID: id}
			if err := i.dropStaging(e.Name()); err != nil {
				logf("sign-ins: a half-written %s file of account %d stays: %v", k, id, err)
			}
			continue
		}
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
	unlock, err := i.tryLock()
	if err != nil {
		return err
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

// dropStaging deletes i's staging file name; an error when it stays.
func (i Item) dropStaging(name string) error {
	if _, err := current(); err != nil {
		return err
	}
	unlock, err := i.tryLock()
	if err != nil {
		return err
	}
	defer unlock()
	return removeSynced(filepath.Join(i.Dir, name))
}

// tryLock takes the account's lock, or is an error at once.
func (i Item) tryLock() (unlock func(), err error) {
	unlock, ok, err := fsutil.TryLockFile(i.lockPath())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("it is in use now")
	}
	return unlock, nil
}
