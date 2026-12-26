package dbencrypt

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/fsutil"
)

// retire is spec §6.2 step 6 for a file this run just swapped: the
// plaintext, now at name's temp, is still under the source connection's
// exclusive lock. Its first page is zeroed and the file truncated to that
// page and fsynced, so a process that opened it before the swap and waited
// for the lock reads a file that is not a database (SQLITE_NOTADB) and never
// writes into it; then the source closes (releasing the lock) and the file
// is unlinked.
func (r *run) retire(name string, pageSize int64, closeSource func()) error {
	tmp := r.path(name) + SuffixEncrypting
	if err := runHook(stageRetire, name); err != nil {
		return err
	}
	// Closing this descriptor drops every POSIX lock this process holds on
	// the file, the source connection's included: it closes only once the
	// first page is zeroes.
	if err := zeroFirstPage(tmp, pageSize); err != nil {
		return err
	}
	if err := runHook(stageZeroed, name); err != nil {
		return err
	}
	closeSource()
	return r.unlinkRetired(name)
}

// zeroFirstPage overwrites path's first page with zeroes, truncates the
// file to that page and fsyncs it. An empty file would not do: SQLite
// treats it as a new database.
func zeroFirstPage(path string, pageSize int64) error {
	if pageSize <= 0 {
		return fmt.Errorf("dbencrypt: retire %s: page size %d", filepath.Base(path), pageSize)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("dbencrypt: retire: %w", err)
	}
	_, err = f.WriteAt(make([]byte, pageSize), 0)
	if err == nil {
		err = f.Truncate(pageSize)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("dbencrypt: retire %s: %w", filepath.Base(path), err)
	}
	return nil
}

// unlinkRetired removes name's retired temp with its companions and fsyncs
// the directory.
func (r *run) unlinkRetired(name string) error {
	tmp := r.path(name) + SuffixEncrypting
	for _, p := range withCompanions(tmp) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("dbencrypt: retire: %w", err)
		}
	}
	if err := fsutil.SyncDir(r.dir); err != nil {
		return fmt.Errorf("dbencrypt: retire: sync directory: %w", err)
	}
	return runHook(stageUnlinked, name)
}

// errNoKeyFiles: neither dbkey.json nor dbkey.json.pending exists, read
// under dbkey.lock, the second positive proof that a swapped file's key is
// gone (spec §6.3).
var errNoKeyFiles = errors.New("dbencrypt: no dbkey.json and no dbkey.json.pending")

// finishSwapped is spec §6.3's swapped rows for name (encrypted, beside its
// plaintext original at the temp). The key that names the file — dbkey.json's,
// else the pending key, resumed — must open it (db.VerifyKey): then the key
// is committed and the plaintext retired. Only positive proof that the key
// does not open it — ErrWrongKey from a key that loaded, or no key file at
// all — rolls the swap back, and only once the proof holds again under F's
// -shm lock (rollback). Any other failure, a key that does not load
// included, changes nothing and is returned: a load failure is never read
// as "the key is gone". With KeepLostKey the proof is returned as an error too
// (lostSwapKey).
func (r *run) finishSwapped(name string) error {
	key, pending, gone, err := r.proveSwapped(name, verifyKey)
	if err != nil {
		return err
	}
	if gone && r.opts.KeepLostKey {
		return r.lostSwapKey(name)
	}
	if gone {
		var done bool
		if key, pending, done, err = r.rollback(name); err != nil || done {
			return err
		}
	}
	defer clear(key)
	if pending != nil {
		if err := runHook(stageCommit, name); err != nil {
			return err
		}
		if err := pending.Commit(); err != nil {
			return err
		}
	}
	if err := r.retireLeftover(name); err != nil {
		// Counted as the in-run retire is (O12 (a)): the key is verified and
		// committed, so this is the retire failing, not a key or a lock.
		if errors.Is(err, ErrInUse) {
			return err
		}
		return r.counted(err)
	}
	r.res.Files = append(r.res.Files, name)
	r.did = true
	return nil
}

// lostSwapKey is the error for a swapped file whose key is proven gone, in a
// run that keeps it: the encrypted file may hold rows written after the swap,
// so nothing goes back and nothing changes. No key file is ErrKeyFileMissing;
// a key that loads and does not open the file is ErrWrongKey.
func (r *run) lostSwapKey(name string) error {
	sidecar, pending, err := keyFiles(r.dir)
	switch {
	case err != nil:
		return err
	case sidecar || pending:
		return fmt.Errorf("dbencrypt: %s is encrypted with another key: %w", name, db.ErrWrongKey)
	}
	return fmt.Errorf("%w: %s is encrypted and there is no %s", dbkey.ErrKeyFileMissing, name, dbkey.SidecarFile)
}

// proveSwapped loads the key that names name (swappedKey) and verifies it
// on the file with verify. gone is the positive proof that the key does not
// open it: no key file, or ErrWrongKey from a key that loaded (its pending
// key, if any, is returned for DropPending). Otherwise the key opens the
// file and is returned with its pending key; any other failure is err.
func (r *run) proveSwapped(name string, verify func(string, []byte) error) (key []byte, pending *dbkey.Pending, gone bool, err error) {
	key, pending, err = r.swappedKey()
	if errors.Is(err, errNoKeyFiles) {
		return nil, nil, true, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	switch err := verify(r.path(name), key); {
	case err == nil:
		return key, pending, false, nil
	case errors.Is(err, db.ErrWrongKey):
		clear(key)
		return nil, pending, true, nil
	default:
		clear(key)
		return nil, nil, false, err
	}
}

// swappedKey loads the key that names a swapped file, writing nothing:
// dbkey.json's key, else the pending key (resumed, uncommitted), else
// errNoKeyFiles. "Neither file" is read again under dbkey.lock before it
// counts (as the restore's loadProofKey loads its key): an opener
// promoting the pending key, a mint or a Start fresh moves the key files
// only under that lock.
func (r *run) swappedKey() ([]byte, *dbkey.Pending, error) {
	sidecar, pending, err := keyFiles(r.dir)
	if err == nil && !sidecar && !pending {
		sidecar, pending, err = keyFilesLocked(r.dir, r.opts.Store)
	}
	switch {
	case err != nil:
		return nil, nil, err
	case sidecar:
		key, err := r.opts.Store.Existing(r.dir)
		return key, nil, err
	case pending:
		p, err := r.opts.Store.Resume(r.dir)
		if errors.Is(err, fs.ErrExist) {
			// Another process committed it meanwhile.
			key, err := r.opts.Store.Existing(r.dir)
			return key, nil, err
		}
		if err != nil {
			return nil, nil, err
		}
		return p.Key(), p, nil
	}
	return nil, nil, errNoKeyFiles
}

// retireLeftover retires the plaintext a crashed run left at name's temp
// after its swap: opened as a SQLite file under locking_mode=EXCLUSIVE with
// an empty write transaction — waiting up to inUseBusy, so a process that
// was waiting on the crashed run's lock finishes or fails first (busy:
// ErrInUse, nothing changed) — then zeroed, closed and unlinked as in
// retire.
func (r *run) retireLeftover(name string) (err error) {
	tmp := r.path(name) + SuffixEncrypting
	// Keep the temp's descriptor (dbfile.Classify) before SQLite opens it,
	// so no later header read in this process closes a descriptor on it
	// and drops the exclusive lock before zeroFirstPage. The kept
	// descriptor holds one page: retire truncates the file first.
	if _, err := dbfile.Classify(tmp); err != nil {
		return fmt.Errorf("dbencrypt: retire: %w", err)
	}
	d := openPrivate(tmp, "mode=rw&_txlock=immediate", nil)
	closed := false
	closeDB := func() {
		if !closed {
			closed = true
			_ = d.Close()
		}
	}
	defer closeDB()
	ctx := context.Background()
	c, err := d.Conn(ctx)
	if err != nil {
		return inUse(fmt.Errorf("dbencrypt: open %s: %w", filepath.Base(tmp), err))
	}
	defer func() { _ = c.Close() }()
	var mode string
	if err := c.QueryRowContext(ctx, `PRAGMA locking_mode = EXCLUSIVE`).Scan(&mode); err != nil {
		return fmt.Errorf("dbencrypt: locking_mode: %w", err)
	}
	tx, err := c.BeginTx(ctx, nil)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return inUse(fmt.Errorf("dbencrypt: lock %s: %w", filepath.Base(tmp), err))
	}
	var pageSize int64
	if err := c.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&pageSize); err != nil {
		return fmt.Errorf("dbencrypt: page_size: %w", err)
	}
	return r.retire(name, pageSize, func() {
		_ = c.Close()
		closeDB()
	})
}

// rollback swaps a swapped file back on positive proof that its key is
// gone (spec §6.3), with the restore's discipline (prepare, swapBack): F's
// -shm lock is taken first (held: a process has F open, ErrInUse, nothing
// changed), and the proof runs again under it, on an immutable connection
// that never opens the -shm (closing one would drop the lock). So no
// process can open F between the proof and the swap back, and none that
// keyed it earlier still has it open. A key that opens F under the lock (a
// promotion landed meanwhile) is no proof: the lock is released and the
// key returned for the retire (done false). Otherwise, under the lock, the
// encrypted file's -wal is removed (it must never pair with the plaintext
// under the database's name; the key that reads its frames is gone), the
// names are swapped back, a -wal a refused connection left is removed
// again, and the encrypted file now at the temp is removed with its
// companions. The -shm stays: its dead-man byte is held here, and the first
// connection to the plaintext reinitialises it. A pending key that names
// the file is cleared through DropPending. The plaintext is as it was, and
// the run goes on as a fresh one.
func (r *run) rollback(name string) (key []byte, pending *dbkey.Pending, done bool, err error) {
	path, tmp := r.path(name), r.path(name)+SuffixEncrypting
	l, err := lockSHMDeadMan(path)
	if err != nil {
		return nil, nil, false, err
	}
	// A refusal, or a key that works, leaves the files as they were: a -shm
	// this call created goes, and the lock is released before the retire
	// opens SQLite.
	defer l.discard()
	if err := runHook(stageRollbackProve, name); err != nil {
		return nil, nil, false, err
	}
	key, pending, gone, err := r.proveSwapped(name, verifySwapped)
	if err != nil || !gone {
		return key, pending, false, err
	}
	removeWAL := func() error {
		if err := os.Remove(path + "-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("dbencrypt: rollback: %w", err)
		}
		return nil
	}
	if err := removeWAL(); err != nil {
		return nil, nil, false, err
	}
	if err := swapFiles(path, tmp); err != nil {
		return nil, nil, false, fmt.Errorf("dbencrypt: rollback: %w", err)
	}
	if err := removeWAL(); err != nil {
		return nil, nil, false, err
	}
	for _, p := range withCompanions(tmp) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, false, fmt.Errorf("dbencrypt: rollback: %w", err)
		}
	}
	if err := fsutil.SyncDir(r.dir); err != nil {
		return nil, nil, false, fmt.Errorf("dbencrypt: rollback: sync directory: %w", err)
	}
	l.unlock()
	slog.Warn("dbencrypt: the key does not open the encrypted file; went back to the plaintext", "file", name)
	if pending != nil {
		r.dropPending(pending.Sidecar().KeyID)
	}
	r.did = true
	return nil, nil, true, nil
}

// cleanTemp removes a non-plaintext temp beside an encrypted file (a crash
// during the retire, spec §6.3) once the workspace's key opens the file;
// otherwise nothing changes.
func (r *run) cleanTemp(name string) error {
	key, err := r.opts.Store.Existing(r.dir)
	if err != nil {
		return err
	}
	defer clear(key)
	if err := verifyKey(r.path(name), key); err != nil {
		return err
	}
	return r.removeTemp(name)
}
