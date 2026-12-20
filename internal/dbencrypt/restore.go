package dbencrypt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/fsutil"
	"watchtower/internal/sqlcipher"
)

// RestoreResult is the outcome of RestorePlaintext, printed by
// `db encrypt --restore-plaintext --json`.
type RestoreResult struct {
	// Restored: the restore finished in this call (the marker reads
	// "restored").
	Restored bool `json:"restored"`
	// Files are the databases whose encrypted file this call set aside,
	// their unencrypted copy back under their name.
	Files []string `json:"files"`
	// SetAside are the names this call gave the files it set aside, in
	// order.
	SetAside []string `json:"set_aside"`
}

// The restore's refusals (spec §6.3.1); ErrBusy and ErrInUse are the run's.
var (
	// ErrNotNeeded: no file is encrypted beside its plaintext original.
	ErrNotNeeded = errors.New("there is no unencrypted copy to restore")
	// ErrCopyDamaged: the plaintext original fails quick_check.
	ErrCopyDamaged = errors.New("the unencrypted copy is damaged")
	// ErrKeyWorks: the key opens the encrypted file; the run finishes the
	// encryption instead.
	ErrKeyWorks = errors.New("the database opens with its key")
	// ErrKeyUnavailable: the key fails to load for a reason that may pass
	// (a locked Keychain, an OSStatus); nothing is proven gone.
	ErrKeyUnavailable = errors.New("the database key can't be read right now")
)

// restoreNow stamps the set-aside names; a test seam.
var restoreNow = time.Now

// Restore stages, for hook (crash points of the restore).
const (
	// stageRestoreProve: a file's -shm lock is held, before its key proof.
	stageRestoreProve stage = "restore_prove"
	// stageRestoreMarked: the "restoring" marker is written, before any
	// file moves.
	stageRestoreMarked stage = "restore_marked"
	// stageRestoreWALAside: the encrypted file's -wal is set aside, before
	// the swap back.
	stageRestoreWALAside stage = "restore_wal_aside"
	// stageRestoreSwapped: the plaintext has its name back.
	stageRestoreSwapped stage = "restore_swapped"
	// stageRestoreSetAside: the encrypted file is set aside.
	stageRestoreSetAside stage = "restore_set_aside"
	// stageRestoreKeysAside: the key files are set aside, before the marker
	// reads "restored".
	stageRestoreKeysAside stage = "restore_keys_aside"
)

func init() {
	resumeRestore = resumeRestoreForRun
}

// RestorePlaintext is `db encrypt --restore-plaintext` (spec §6.3.1): under
// dbencrypt.lock it finishes an unfinished restore (a "restoring" marker), or
// else, in the swapped state (a file encrypted beside its plaintext original
// at the temp) and only on positive proof that the key is gone for good,
// swaps each such file back and sets the encrypted one aside as
// <name>.unreadable-<stamp>, never deleting it. The refusals change nothing:
// ErrBusy, ErrNotNeeded, ErrKeyWorks, ErrKeyUnavailable, ErrInUse,
// ErrCopyDamaged. The daemon and agent refusals are the command's.
func RestorePlaintext(ctx context.Context, dir string, opts Options) (RestoreResult, error) {
	res := RestoreResult{Files: []string{}, SetAside: []string{}}
	if opts.Store == nil {
		return res, errors.New("dbencrypt: no key store")
	}
	if opts.Version == "" {
		return res, errors.New("dbencrypt: no version for the restore marker")
	}
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(dir, LockFile))
	if err != nil {
		return res, fmt.Errorf("dbencrypt: lock: %w", err)
	}
	if !ok {
		return res, ErrBusy
	}
	defer unlock()
	rs := &restorer{ctx: ctx, dir: dir, opts: opts, res: &res}
	// run fills res through rs.res: call it before res is read.
	err = rs.run()
	return res, err
}

// resumeRestoreForRun is Run's resume (installed into resumeRestore): Run
// holds dbencrypt.lock and met a "restoring" marker, so the restore is
// finished before anything else. Finished, the run reports skipped
// "restored". ErrKeyWorks means the restore was given up (the marker is
// gone, the key opens the file): Run goes on the normal way.
func resumeRestoreForRun(ctx context.Context, dir string, opts Options) (Result, error) {
	if opts.Version == "" {
		return Result{}, errors.New("dbencrypt: no version for the restore marker")
	}
	res := RestoreResult{Files: []string{}, SetAside: []string{}}
	rs := &restorer{ctx: ctx, dir: dir, opts: opts, res: &res}
	if err := rs.run(); err != nil {
		return Result{}, err
	}
	return Result{Skipped: "restored"}, nil
}

// restorer is one restore, under dbencrypt.lock.
type restorer struct {
	ctx   context.Context
	dir   string
	opts  Options
	res   *RestoreResult
	stamp string
}

func (rs *restorer) path(name string) string { return filepath.Join(rs.dir, name) }

func (rs *restorer) run() error {
	marker, err := ReadRestore(rs.dir)
	if err != nil {
		// A torn marker is never read as none: the encrypted file it was
		// keeping could be deleted as a leftover.
		return err
	}
	states, err := Inspect(rs.dir)
	if err != nil {
		return err
	}
	if marker != nil && marker.State == RestoreRestoring {
		rs.stamp = marker.Stamp
		return rs.resume(states)
	}
	swapped := swappedFiles(states)
	if len(swapped) == 0 {
		return ErrNotNeeded
	}
	rs.stamp = restoreNow().UTC().Format(dbkey.SetAsideStampLayout)
	return rs.restore(swapped, false)
}

// swappedFiles are the files encrypted beside their plaintext original.
func swappedFiles(states []FileState) []string {
	var out []string
	for _, s := range states {
		if s.Main == dbfile.Encrypted && s.Temp == dbfile.Plaintext {
			out = append(out, s.Name)
		}
	}
	return out
}

// resume finishes a restore a "restoring" marker says is under way, from
// the files (spec §6.3.1's last paragraph). A file whose swap back is done
// (plaintext, the encrypted file at the temp) has its encrypted file set
// aside first. A file whose swap is not done gets back the -wal the
// restore set aside before its swap, so it is whole again, and runs steps
// 2–3 again before its swap. A database with no temp beside it, encrypted
// or plaintext, is left alone: only the marker is finished (an encrypted
// Stage 2 watchtower.db beside a restored agentlog.db is never touched).
func (rs *restorer) resume(states []FileState) error {
	var pending []string
	for _, s := range states {
		switch {
		case !s.TempExists:
		case s.Main == dbfile.Plaintext && s.Temp == dbfile.Encrypted:
			if err := rs.setAside(s.Name); err != nil {
				return err
			}
		case s.Main == dbfile.Encrypted && s.Temp == dbfile.Plaintext:
			if err := rs.companionsBack(s.Name); err != nil {
				return err
			}
			pending = append(pending, s.Name)
		default:
			// Not a state a restore leaves: stop with nothing touched.
			return fmt.Errorf("dbencrypt: restore: %s is %v beside a %v %s%s; not a state a restore leaves",
				s.Name, s.Main, s.Temp, s.Name, SuffixEncrypting)
		}
	}
	return rs.restore(pending, true)
}

// restore runs spec §6.3.1 steps 2–8 for the swapped files (none: only the
// key files and the marker). marked: the "restoring" marker is already
// written (a resume). Per file, the -shm lock and the key proof under it.
// A first restore runs quick_check of every plaintext temp before them (it
// needs neither, and it keeps the locked window short); a resume runs it
// after them, so a key that works again gives the restore up even beside a
// damaged spare copy, instead of ErrCopyDamaged at every launch. Any
// refusal up to the marker changes nothing: a -shm this call created is
// removed before its lock is released. Under a marker, ErrKeyWorks also
// removes the marker, as the restore is given up and the run's own §6.3
// rows finish the encryption.
func (rs *restorer) restore(swapped []string, marked bool) error {
	if !marked {
		if err := rs.quickCheckAll(swapped); err != nil {
			return err
		}
	}
	locks := map[string]*shmLock{}
	written := false
	defer func() {
		for _, l := range locks {
			if written {
				l.unlock()
			} else {
				l.discard()
			}
		}
	}()
	for _, name := range swapped {
		l, err := rs.prepare(name, locks)
		if err != nil {
			if marked && errors.Is(err, ErrKeyWorks) {
				for _, l := range locks {
					l.discard()
				}
				return errors.Join(err, rs.dropMarker())
			}
			return err
		}
		locks[name] = l
	}
	if marked {
		if err := rs.quickCheckAll(swapped); err != nil {
			return err
		}
	}
	if err := rs.namesFree(swapped); err != nil {
		return err
	}
	if !marked {
		if err := rs.writeMarker(RestoreRestoring); err != nil {
			return err
		}
		if err := runHook(stageRestoreMarked, ""); err != nil {
			return err
		}
	}
	written = true
	for _, name := range swapped {
		if err := rs.swapBack(name, locks[name]); err != nil {
			return err
		}
		if err := rs.setAside(name); err != nil {
			return err
		}
	}
	return rs.finish()
}

// prepare is spec §6.3.1 step 2 for one swapped file: the -shm lock first,
// then the key proof under it, so no connection can open the file between
// the proof and the swap back. The lock is put in locks as soon as it is
// taken, so a refusal of the proof releases it. The proof's connection is
// immutable: it never opens the -shm, whose POSIX lock closing a descriptor
// on it would drop.
func (rs *restorer) prepare(name string, locks map[string]*shmLock) (*shmLock, error) {
	l, err := lockSHMDeadMan(rs.path(name))
	if err != nil {
		return nil, err
	}
	locks[name] = l
	if err := runHook(stageRestoreProve, name); err != nil {
		return nil, err
	}
	if err := proveKeyGone(rs.dir, rs.opts.Store, name, true); err != nil {
		return nil, err
	}
	return l, nil
}

// restoreKey classifies a key's load and verify for the restore.
type restoreKey int

const (
	// keyWorks: the key loaded and opened the file.
	keyWorks restoreKey = iota
	// permanent: the key is gone for good; the restore may run.
	permanent
	// transient: the key may load a moment later; the restore is refused.
	transient
)

// classifyRestoreKey is spec §6.3.1 step 2's rule on the error of loading
// the key and verifying it on the file: nil is keyWorks; ErrKeyMissing,
// db.ErrWrongKey (and no key file at all, which LoadPending reports as
// ErrKeyMissing) are permanent; every other error is transient, unknown ones
// and a damaged dbkey.json included. The transient sentinels are checked
// first, so one wrapped together with ErrKeyMissing is never read as key
// loss.
func classifyRestoreKey(err error) restoreKey {
	var status *dbkey.OSStatusError
	switch {
	case err == nil:
		return keyWorks
	case errors.Is(err, dbkey.ErrLocked), errors.Is(err, dbkey.ErrKeychain), errors.As(err, &status),
		errors.Is(err, dbkey.ErrNoEntitlement), errors.Is(err, dbkey.ErrCreateBusy):
		return transient
	case errors.Is(err, dbkey.ErrKeyMissing), errors.Is(err, db.ErrWrongKey):
		return permanent
	}
	return transient
}

// loadPending reads the workspace's key without promoting it; a test seam.
var loadPending = (*dbkey.Store).LoadPending

// proveKeyGone loads the key that names the file (dbkey.json's, else the
// pending key; nothing promoted) and verifies it on the file
// (verifyKeyImmutable). Only a permanent failure is nil; a key that opens
// the file is ErrKeyWorks; any other failure is ErrKeyUnavailable wrapping
// it.
//
// The load must not race another process promoting the pending key: read
// between the two renames' views, LoadPending can find neither dbkey.json
// nor dbkey.json.pending and report ErrKeyMissing for a key that is there.
// locked (the restore) loads under dbkey.lock, where no promotion runs; a
// lock that cannot be had in time is ErrCreateBusy, transient. Unlocked
// (RestoreOffered, a check that takes no lock), an ErrKeyMissing is read
// once more: a promotion between the reads leaves dbkey.json for the second.
func proveKeyGone(dir string, store *dbkey.Store, name string, locked bool) error {
	key, err := loadProofKey(dir, store, locked)
	if err == nil {
		err = verifyKeyImmutable(filepath.Join(dir, name), key)
		clear(key)
	}
	switch classifyRestoreKey(err) {
	case keyWorks:
		return fmt.Errorf("%w: %s", ErrKeyWorks, name)
	case transient:
		return fmt.Errorf("%w: %w", ErrKeyUnavailable, err)
	case permanent:
	}
	return nil
}

// loadProofKey is proveKeyGone's key load, under dbkey.lock when locked,
// and read twice on ErrKeyMissing either way.
func loadProofKey(dir string, store *dbkey.Store, locked bool) ([]byte, error) {
	if locked {
		unlock, err := store.Lock(dir)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	key, err := loadPending(store, dir)
	if errors.Is(err, dbkey.ErrKeyMissing) {
		key, err = loadPending(store, dir)
	}
	return key, err
}

// verifyKeyImmutable is db.VerifyKey on a read-only, immutable private
// connection: it reads sqlite_master with key and maps SQLITE_NOTADB to
// db.ErrWrongKey. Unlike db.VerifyKey it creates no -wal/-shm beside a WAL
// file and takes no lock, so the proof changes nothing (a refusal leaves
// the files as they were, and CheckDir writes nothing), and it never opens
// the -shm whose lock the restore holds.
func verifyKeyImmutable(path string, key []byte) (err error) {
	d := openPrivate(path, "mode=ro&_query_only=1&immutable=1", key)
	defer func() {
		if cerr := d.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("dbencrypt: close %s: %w", filepath.Base(path), cerr)
		}
	}()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil {
		var se sqlcipher.Error
		if errors.As(err, &se) && se.Code == sqlcipher.ErrNotADB {
			return fmt.Errorf("verifying the key of %s: %w (%w)", filepath.Base(path), db.ErrWrongKey, err)
		}
		return fmt.Errorf("verifying the key of %s: %w", filepath.Base(path), err)
	}
	return nil
}

// RestoreOffered is spec §6.3.1 step 2's proof without the lock: true when
// some file is encrypted beside its plaintext original and, for every such
// file, the key fails permanently. It takes no lock and writes nothing
// (LoadPending, verifyKeyImmutable); CheckDir reports it as
// restore_offered, and the command proves it again under the lock.
func RestoreOffered(dir string, store *dbkey.Store) (bool, error) {
	if store == nil {
		return false, errors.New("dbencrypt: no key store")
	}
	states, err := Inspect(dir)
	if err != nil {
		return false, err
	}
	// A key that works or may load later is no offer, not a failure of the
	// check: every refusal of the proof reads as false.
	swapped := swappedFiles(states)
	offered := len(swapped) > 0
	for _, name := range swapped {
		offered = offered && proveKeyGone(dir, store, name, false) == nil
	}
	return offered, nil
}

// shmDeadManByte is the dead-man switch byte of SQLite's unix VFS in a
// -shm file (UNIX_SHM_DMS: (22+8)*4 + 8): every connection holds a shared
// lock on it while it has the WAL index open.
const shmDeadManByte = 128

// shmLock is the restore's lock on a database's -shm.
type shmLock struct {
	f    *os.File
	path string
	// created: this call created the -shm (there was none).
	created bool
	once    sync.Once
}

// unlock releases the lock (closing its descriptor); a second call does
// nothing.
func (l *shmLock) unlock() { l.once.Do(func() { _ = l.f.Close() }) }

// discard is unlock for a refusal: a -shm this call created is removed
// first, so the refusal leaves the files as they were. It is called only
// while the lock is held, so no connection can have the -shm open: a
// lock that could not be taken is only unlocked.
func (l *shmLock) discard() {
	l.once.Do(func() {
		if l.created {
			if err := os.Remove(l.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("dbencrypt: removing the -shm the restore created", "file", filepath.Base(l.path), "err", err)
			}
		}
		_ = l.f.Close()
	})
}

// afterSHMOpen runs between the -shm's open and its lock; a test seam.
var afterSHMOpen = func(string) {}

// lockSHMDeadMan takes a non-blocking exclusive fcntl lock on the dead-man
// byte of path's -shm, created (0600) when there is none: held elsewhere —
// a connection has the database open — it is ErrInUse. Held, it keeps every
// new connection out (SQLite's open takes a lock on that byte and fails
// busy), until unlock. The -shm stays where it is: the first connection
// after the swap back takes the byte exclusively and reinitialises it. The
// lock is POSIX: it does not see this process's own SQLite connections, and
// closing any descriptor this process holds on the -shm drops it, so no
// SQLite handle on the file may be open in this process until unlock.
func lockSHMDeadMan(path string) (*shmLock, error) {
	shm := path + "-shm"
	f, err := os.OpenFile(shm, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	created := err == nil
	if errors.Is(err, fs.ErrExist) {
		f, err = os.OpenFile(shm, os.O_RDWR, 0)
	}
	if err != nil {
		return nil, fmt.Errorf("dbencrypt: open %s: %w", filepath.Base(shm), err)
	}
	l := &shmLock{f: f, path: shm, created: created}
	afterSHMOpen(shm)
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Start: shmDeadManByte, Len: 1}
	for {
		err = unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		// Close only, never unlink, even a -shm this call created: between
		// the create and the lock another process may have opened the
		// database, initialised this very -shm and taken the byte; an
		// unlink would split its WAL index across two inodes.
		l.unlock()
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
			return nil, fmt.Errorf("%w: %s", ErrInUse, filepath.Base(path))
		}
		return nil, fmt.Errorf("dbencrypt: lock %s: %w", filepath.Base(shm), err)
	}
	return l, nil
}

// quickCheckAll runs quickCheck on each file's temp.
func (rs *restorer) quickCheckAll(names []string) error {
	for _, name := range names {
		if err := rs.quickCheck(name); err != nil {
			return err
		}
	}
	return nil
}

// quickCheck is spec §6.3.1 step 3: PRAGMA quick_check on the plaintext at
// name's temp, on a read-only connection with no key. Anything but a single
// "ok", or a corrupt or not-a-database error, is ErrCopyDamaged.
func (rs *restorer) quickCheck(name string) (err error) {
	tmp := rs.path(name) + SuffixEncrypting
	d := openPrivate(tmp, "mode=ro", nil)
	defer func() {
		if cerr := d.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("dbencrypt: close %s: %w", filepath.Base(tmp), cerr)
		}
	}()
	rows, err := d.QueryContext(rs.ctx, `PRAGMA quick_check`)
	if err != nil {
		return damaged(name, err)
	}
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return damaged(name, err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return damaged(name, err)
	}
	if len(lines) != 1 || lines[0] != "ok" {
		return fmt.Errorf("%w: %s%s: %q", ErrCopyDamaged, name, SuffixEncrypting, lines)
	}
	return nil
}

// damaged marks a corrupt or not-a-database error as ErrCopyDamaged; any
// other error (busy, I/O) is returned as it is.
func damaged(name string, err error) error {
	var se sqlcipher.Error
	if errors.As(err, &se) && (se.Code == sqlcipher.ErrCorrupt || se.Code == sqlcipher.ErrNotADB) {
		return fmt.Errorf("%w: %s%s: %w", ErrCopyDamaged, name, SuffixEncrypting, err)
	}
	return fmt.Errorf("dbencrypt: quick_check %s%s: %w", name, SuffixEncrypting, err)
}

// keysGoAside reports whether the key files are set aside once the swapped
// files are restored: when no other database is left encrypted.
func (rs *restorer) keysGoAside(swapped []string) (bool, error) {
	for _, name := range Files {
		if slices.Contains(swapped, name) {
			continue
		}
		state, err := dbfile.Classify(rs.path(name))
		if err != nil {
			return false, err
		}
		if state == dbfile.Encrypted {
			return false, nil
		}
	}
	return true, nil
}

// namesFree checks, before anything moves, that no set-aside name the
// restore will use for a file present now is taken: a taken one stops the
// restore with nothing renamed, and a later run (a later stamp) finishes it.
func (rs *restorer) namesFree(swapped []string) error {
	var names []string
	for _, name := range swapped {
		names = append(names, name, name+"-wal")
	}
	aside, err := rs.keysGoAside(swapped)
	if err != nil {
		return err
	}
	if aside {
		names = append(names, dbkey.SidecarFile, dbkey.PendingFile)
	}
	for _, name := range names {
		if ok, err := exists(rs.path(name)); err != nil {
			return err
		} else if !ok {
			continue
		}
		if err := rs.free(dbkey.SetAsideName(name, rs.stamp)); err != nil {
			return err
		}
	}
	return nil
}

// free fails when name exists in the workspace.
func (rs *restorer) free(name string) error {
	ok, err := exists(rs.path(name))
	if err != nil {
		return err
	}
	if ok {
		return fmt.Errorf("dbencrypt: restore: %s already exists", name)
	}
	return nil
}

// moveAside renames the workspace file from as to, never over an
// existing name. A missing from is (false, nil).
func (rs *restorer) moveAside(from, to string) (bool, error) {
	if ok, err := exists(rs.path(from)); err != nil || !ok {
		return false, err
	}
	if err := rs.free(to); err != nil {
		return false, err
	}
	if err := os.Rename(rs.path(from), rs.path(to)); err != nil {
		return false, fmt.Errorf("dbencrypt: restore: %w", err)
	}
	return true, nil
}

// swapBack is spec §6.3.1 step 5 for one file, under its -shm lock: the
// encrypted file's -wal is set aside first under the paired name
// (<name>.unreadable-<stamp>-wal), so its frames never sit beside the
// plaintext under the database's name, where SQLite would read them into
// it; then the names are swapped back and the directory fsynced. A -wal
// that appeared meanwhile (a connection refused by the lock creates an
// empty one) is cleared the same way before the lock is released. The -shm
// stays.
func (rs *restorer) swapBack(name string, l *shmLock) error {
	defer l.unlock()
	if err := rs.clearWAL(name); err != nil {
		return err
	}
	if err := runHook(stageRestoreWALAside, name); err != nil {
		return err
	}
	if err := swapFiles(rs.path(name), rs.path(name)+SuffixEncrypting); err != nil {
		return fmt.Errorf("dbencrypt: restore: swap %s back: %w", name, err)
	}
	if err := fsutil.SyncDir(rs.dir); err != nil {
		return fmt.Errorf("dbencrypt: restore: sync directory: %w", err)
	}
	if err := rs.clearWAL(name); err != nil {
		return err
	}
	l.unlock()
	return runHook(stageRestoreSwapped, name)
}

// clearWAL leaves no -wal under name: an empty one (no frames) is removed,
// one with frames is set aside as <name>.unreadable-<stamp>-wal, never over
// an existing name; then the directory is fsynced.
func (rs *restorer) clearWAL(name string) error {
	wal := name + "-wal"
	if ok, err := exists(rs.path(wal)); err != nil || !ok {
		return err
	}
	size, err := fileSize(rs.path(wal))
	if err != nil {
		return err
	}
	if size == 0 {
		if err := os.Remove(rs.path(wal)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("dbencrypt: restore: %w", err)
		}
	} else {
		to := dbkey.SetAsideName(wal, rs.stamp)
		if _, err := rs.moveAside(wal, to); err != nil {
			return err
		}
		rs.res.SetAside = append(rs.res.SetAside, to)
	}
	if err := fsutil.SyncDir(rs.dir); err != nil {
		return fmt.Errorf("dbencrypt: restore: sync directory: %w", err)
	}
	return nil
}

// companionsBack gives a file back the -wal the restore set aside when a
// crash came before its swap back, so the encrypted file is whole again
// before the proof runs anew. An empty live -wal holds no frame (a
// connection the -shm lock refused creates one, see swapBack) and is
// removed first; a live -wal with frames beside a set-aside one is an
// error: neither is overwritten.
func (rs *restorer) companionsBack(name string) error {
	wal := name + "-wal"
	aside := dbkey.SetAsideName(wal, rs.stamp)
	if ok, err := exists(rs.path(aside)); err != nil || !ok {
		return err
	}
	switch size, err := fileSize(rs.path(wal)); {
	case err != nil:
		return err
	case size == 0:
		// fileSize reads a missing -wal as 0 too: nothing to remove.
		if err := os.Remove(rs.path(wal)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("dbencrypt: restore: %w", err)
		}
	}
	if err := rs.free(wal); err != nil {
		return fmt.Errorf("%w beside %s", err, aside)
	}
	if err := os.Rename(rs.path(aside), rs.path(wal)); err != nil {
		return fmt.Errorf("dbencrypt: restore: %w", err)
	}
	if err := fsutil.SyncDir(rs.dir); err != nil {
		return fmt.Errorf("dbencrypt: restore: sync directory: %w", err)
	}
	return nil
}

// setAside is spec §6.3.1 step 6: the encrypted file, now at name's temp,
// becomes <name>.unreadable-<stamp> (its -wal was set aside before the
// swap); never deleted.
func (rs *restorer) setAside(name string) error {
	to := dbkey.SetAsideName(name, rs.stamp)
	moved, err := rs.moveAside(name+SuffixEncrypting, to)
	if err != nil {
		return err
	}
	if !moved {
		return fmt.Errorf("dbencrypt: restore: %s%s is gone", name, SuffixEncrypting)
	}
	if err := fsutil.SyncDir(rs.dir); err != nil {
		return fmt.Errorf("dbencrypt: restore: sync directory: %w", err)
	}
	rs.res.Files = append(rs.res.Files, name)
	rs.res.SetAside = append(rs.res.SetAside, to)
	return runHook(stageRestoreSetAside, name)
}

// finish is spec §6.3.1 steps 7–8: with no encrypted database left, the key
// files are set aside (the Keychain item stays); then the marker reads
// "restored" under this version.
func (rs *restorer) finish() error {
	aside, err := rs.keysGoAside(nil)
	if err != nil {
		return err
	}
	if aside {
		for _, name := range []string{dbkey.SidecarFile, dbkey.PendingFile} {
			to := dbkey.SetAsideName(name, rs.stamp)
			moved, err := rs.moveAside(name, to)
			if err != nil {
				return err
			}
			if moved {
				rs.res.SetAside = append(rs.res.SetAside, to)
			}
		}
		if err := fsutil.SyncDir(rs.dir); err != nil {
			return fmt.Errorf("dbencrypt: restore: sync directory: %w", err)
		}
		if err := runHook(stageRestoreKeysAside, ""); err != nil {
			return err
		}
	}
	if err := rs.writeMarker(RestoreRestored); err != nil {
		return err
	}
	rs.res.Restored = true
	return nil
}

// writeMarker writes the marker in state through a temp file, fsync and
// rename, then fsyncs the directory. Version and stamp are always set:
// ReadRestore reads a marker without them as torn.
func (rs *restorer) writeMarker(state string) error {
	data, err := json.Marshal(Restore{State: state, Version: rs.opts.Version, Stamp: rs.stamp})
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(rs.path(RestoreMarker), data, 0o600); err != nil {
		return fmt.Errorf("dbencrypt: restore marker: %w", err)
	}
	if err := fsutil.SyncDir(rs.dir); err != nil {
		return fmt.Errorf("dbencrypt: restore marker: sync directory: %w", err)
	}
	return nil
}

// dropMarker removes a "restoring" marker when the restore is given up
// before any swap back of the files still to do.
func (rs *restorer) dropMarker() error {
	if err := os.Remove(rs.path(RestoreMarker)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("dbencrypt: restore marker: %w", err)
	}
	if err := fsutil.SyncDir(rs.dir); err != nil {
		return fmt.Errorf("dbencrypt: restore marker: sync directory: %w", err)
	}
	return nil
}
