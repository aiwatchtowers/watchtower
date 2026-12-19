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
// all — rolls the swap back. Any other failure, a key that does not load
// included, changes nothing and is returned: a load failure is never read
// as "the key is gone".
func (r *run) finishSwapped(name string) error {
	key, pending, err := r.swappedKey()
	if errors.Is(err, errNoKeyFiles) {
		return r.rollback(name, nil)
	}
	if err != nil {
		return err
	}
	defer clear(key)
	switch err := verifyKey(r.path(name), key); {
	case err == nil:
	case errors.Is(err, db.ErrWrongKey):
		return r.rollback(name, pending)
	default:
		return err
	}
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

// rollback swaps a swapped file back on positive proof that its key is gone
// (spec §6.3): the encrypted file's own -wal/-shm are removed first (they
// must never pair with the plaintext under the database's name), the names
// are swapped back, the encrypted file now at the temp is removed, and a
// pending key that names it is cleared through DropPending. The plaintext is
// as it was, and the run goes on as a fresh one.
func (r *run) rollback(name string, pending *dbkey.Pending) error {
	path, tmp := r.path(name), r.path(name)+SuffixEncrypting
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("dbencrypt: rollback: %w", err)
		}
	}
	if err := swapFiles(path, tmp); err != nil {
		return fmt.Errorf("dbencrypt: rollback: %w", err)
	}
	for _, p := range withCompanions(tmp) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("dbencrypt: rollback: %w", err)
		}
	}
	if err := fsutil.SyncDir(r.dir); err != nil {
		return fmt.Errorf("dbencrypt: rollback: sync directory: %w", err)
	}
	slog.Warn("dbencrypt: the key does not open the encrypted file; went back to the plaintext", "file", name)
	if pending != nil {
		r.dropPending(pending.Sidecar().KeyID)
	}
	r.did = true
	return nil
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
