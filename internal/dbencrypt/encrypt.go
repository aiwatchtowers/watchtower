package dbencrypt

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/dbfile"
	"watchtower/internal/dbkey"
	"watchtower/internal/fsutil"
	"watchtower/internal/sqlcipher"
)

// Options configures CheckDir and Run.
type Options struct {
	// Store gives the workspace's key. It must be the key source installed
	// with db.SetKeySource (cmd's root installs it): the failure counter in
	// an encrypted watchtower.db is written through internal/db's openers,
	// which key through the installed source.
	Store *dbkey.Store
	// Version is the CLI build version, for the failure cap and the
	// restore marker.
	Version string
	// Force runs even after the failure cap gave up under Version.
	Force bool
	// KeepLostKey is for a run nobody asked for (a Linux daemon's start): it
	// neither replaces a key that does not load nor goes back from a swap
	// whose key is gone. The key error comes back and every file stays.
	KeepLostKey bool
	// Phase, when set, is told "encrypt" before the first export.
	Phase func(string)
}

// Result is the outcome of Run, printed by `db encrypt --json`.
type Result struct {
	// Encrypted: at least one file was finished (exported and swapped, or a
	// crashed run's swap retired) by this run.
	Encrypted bool `json:"encrypted"`
	// Files are the databases this run finished, in order.
	Files []string `json:"files,omitempty"`
	// KeyID is the key dbkey.json names, set when Files is not empty.
	KeyID string `json:"key_id,omitempty"`
	// Skipped: not_due, restored, busy, in_use, disk, interrupted,
	// unsupported_fs or gave_up (no_keychain is in older answers only).
	Skipped string `json:"skipped,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// Error is the failure's sentence, for a failure that is not a skip.
	Error      string `json:"error,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	// Failures is the counted failures under Version after this run's
	// failure (or, with Skipped gave_up, the count that stopped it).
	Failures int `json:"failures,omitempty"`
	// GaveUp: this run's failure was the one that reached the cap.
	GaveUp bool `json:"gave_up,omitempty"`
	// PlaintextCopies are the older unencrypted copies beside the
	// database, listed after the last file (spec §9).
	PlaintextCopies []Copy `json:"plaintext_copies,omitempty"`
}

// The outcomes the command maps to exits and `skipped` (spec §6.6).
var (
	ErrBusy          = errors.New("another database encryption is running")
	ErrInUse         = errors.New("another process has the database open")
	ErrDisk          = errors.New("not enough free disk space to encrypt the database")
	ErrInterrupted   = errors.New("the database encryption was interrupted")
	ErrUnsupportedFS = errors.New("the disk the database is on can't swap files safely")
	// ErrNoKeychain: no run returns it any more, a build with no Keychain
	// makes a key file. Its name stays in the answer format the app parses.
	ErrNoKeychain = errors.New("no Keychain to create the database key on")
	ErrGaveUp     = errors.New("the database encryption failed too often under this version")
	// ErrRestoreUnfinished: a restore of the unencrypted copy is under way
	// (a "restoring" marker); the run never encrypts, retires or rolls back
	// then. Finishing it is the restore's resume (resumeRestore).
	ErrRestoreUnfinished = errors.New("a restore of the unencrypted copy is unfinished")
)

// skippedNames maps each skip outcome to Result.Skipped.
var skippedNames = []struct {
	err  error
	name string
}{
	{ErrBusy, "busy"},
	{ErrInUse, "in_use"},
	{ErrDisk, "disk"},
	{ErrInterrupted, "interrupted"},
	{ErrUnsupportedFS, "unsupported_fs"},
	{ErrNoKeychain, "no_keychain"},
	{ErrGaveUp, "gave_up"},
}

func skippedName(err error) string {
	for _, s := range skippedNames {
		if errors.Is(err, s.err) {
			return s.name
		}
	}
	return ""
}

// Test seams. Tests mutate them; no t.Parallel.
var (
	// hook, nil in production, runs at each stage of a file; an error it
	// returns is the error of that stage (an export failure at
	// stageExported, a verification failure at stageVerified, …). A test
	// simulates a crash by panicking in it: the run then cleans nothing up.
	hook func(at stage, name string) error
	// inUseBusy bounds each wait for another process's lock.
	inUseBusy = 2 * time.Second
	// swapFiles exchanges two names atomically.
	swapFiles = fsutil.SwapFiles
	// verifyKey proves a key opens a file.
	verifyKey = db.VerifyKey
	// verifySwapped is a rollback's proof under F's -shm lock: immutable,
	// so it never opens (and, closing, unlocks) the -shm.
	verifySwapped = verifyKeyImmutable
	// statFile reads a name's inode after a failed swap.
	statFile = os.Stat
	// resumeRestore finishes a restore of the unencrypted copy that a
	// "restoring" marker says is under way (spec §6.3.1); restore.go
	// installs resumeRestoreForRun. ErrKeyWorks from it means the restore
	// was given up (its marker removed): the run goes on the normal way.
	resumeRestore = func(context.Context, string, Options) (Result, error) {
		return Result{}, ErrRestoreUnfinished
	}
)

// stage names a point in a file's encryption, for hook.
type stage string

const (
	// stageDeleteMode: the source left WAL for DELETE, before its
	// exclusive lock.
	stageDeleteMode stage = "delete_mode"
	// stageExported: the export is written (the plan's exportHook).
	stageExported stage = "exported"
	// stageVerified: the copy is verified, recorded and closed, before the
	// swap.
	stageVerified stage = "verified"
	// stageSwapped: the copy has the database's name (afterSwapHook).
	stageSwapped stage = "swapped"
	// stageCommit: before the pending key is committed.
	stageCommit stage = "commit"
	// stageRetire: the key opened the new file; before the plaintext is
	// zeroed (beforeRetireHook). It runs once per retire.
	stageRetire stage = "retire"
	// stageZeroed: the plaintext's first page is zeroes, before its
	// connection closes and it is unlinked.
	stageZeroed stage = "zeroed"
	// stageUnlinked: the plaintext is gone.
	stageUnlinked stage = "unlinked"
	// stageRollbackProve: a swapped file's -shm lock is held, before the
	// rollback's proof under it.
	stageRollbackProve stage = "rollback_prove"
)

func runHook(at stage, name string) error {
	if hook == nil {
		return nil
	}
	return hook(at, name)
}

// probeNames are the two empty files the swap probe exchanges.
var probeNames = [2]string{"dbencrypt.probe-a", "dbencrypt.probe-b"}

// Run encrypts the workspace's plaintext databases in dir in place (spec
// §6.1–6.4): under dbencrypt.lock, it first repairs what a crashed run left
// (§6.3), then exports each plaintext file to an encrypted copy, verifies
// it, swaps it in and retires the plaintext. Skips come back as their
// sentinel (ErrBusy, ErrInUse, ErrDisk, ErrInterrupted, ErrUnsupportedFS,
// ErrGaveUp) with Result.Skipped set; a dbkey error is
// returned as it is; any other failure fills Result.Error, and the ones
// spec O12 (a) counts fill Failures and GaveUp.
func Run(ctx context.Context, dir string, opts Options) (res Result, err error) {
	start := time.Now()
	r := &run{ctx: ctx, dir: dir, opts: opts, res: &res}
	defer func() {
		res.DurationMS = time.Since(start).Milliseconds()
		res.Encrypted = len(res.Files) > 0
		if err == nil {
			return
		}
		if s := skippedName(err); s != "" {
			res.Skipped = s
		} else {
			res.Error = err.Error()
		}
	}()
	if opts.Store == nil {
		return res, errors.New("dbencrypt: no key store")
	}
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(dir, LockFile))
	if err != nil {
		return res, fmt.Errorf("dbencrypt: lock: %w", err)
	}
	if !ok {
		return res, ErrBusy
	}
	defer unlock()
	defer r.finish()
	// run fills res through r.res: call it before res is read.
	err = r.run()
	return res, err
}

// run is one Run's state.
type run struct {
	ctx  context.Context
	dir  string
	opts Options
	res  *Result
	// did: a repair or a file was done, so the run was due.
	did bool
	// pending is a minted or resumed key not yet committed.
	pending *dbkey.Pending
}

func (r *run) path(name string) string { return filepath.Join(r.dir, name) }

// finish lists the plaintext copies and the key id after a run that
// finished a file, even an interrupted one.
func (r *run) finish() {
	if len(r.res.Files) == 0 {
		return
	}
	if sc, err := dbkey.ReadSidecar(r.dir); err == nil {
		r.res.KeyID = sc.KeyID
	} else {
		slog.Warn("dbencrypt: reading the key id", "err", err)
	}
	copies, err := FindCopies(r.dir)
	if err != nil {
		// The copies are a notice, not the step: an unreadable file in the
		// workspace leaves the list unknown and the encryption done.
		slog.Warn("dbencrypt: listing plaintext copies", "err", err)
		return
	}
	r.res.PlaintextCopies = copies
}

func (r *run) run() error {
	states, err := Inspect(r.dir)
	if err != nil {
		// ErrOrphanTemp included: the temp is the only copy of the data, and
		// nothing here touches it.
		return err
	}
	if states[0].Restoring {
		res, err := resumeRestore(r.ctx, r.dir, r.opts)
		if !errors.Is(err, ErrKeyWorks) {
			*r.res = res
			return err
		}
		// The key opens the file: the restore was given up and its marker
		// removed, so the run finishes the encryption the normal way. A
		// marker still there (its removal failed) keeps the files the
		// restore's.
		var ierr error
		if states, ierr = Inspect(r.dir); ierr != nil {
			return ierr
		}
		if states[0].Restoring {
			return err
		}
	}
	marker, err := ReadRestore(r.dir)
	if err != nil {
		return err
	}
	if marker != nil && marker.State == RestoreRestored && marker.Version == r.opts.Version {
		r.res.Skipped = "restored"
		return nil
	}

	if err := refuseTwoPlaintext(states); err != nil {
		return err
	}
	if err := r.repair(states); err != nil {
		return err
	}
	if states, err = Inspect(r.dir); err != nil {
		return err
	}
	if err := refuseTwoPlaintext(states); err != nil {
		return err
	}
	var todo []string
	for _, s := range states {
		if s.Main == dbfile.Plaintext {
			todo = append(todo, s.Name)
		}
	}
	if len(todo) == 0 {
		if !r.did {
			r.res.Skipped = "not_due"
		}
		return nil
	}
	return r.encrypt(todo)
}

// repair handles what a crashed run left, per file in Files' order (spec
// §6.3): a temp that is not plaintext beside a plaintext file is deleted (run
// has refused a plaintext one); a swapped file is
// retired, or rolled back on positive proof; a non-plaintext temp beside an
// encrypted file is deleted once the key opens the file; a pending sidecar
// beside an encrypted watchtower.db is committed.
func (r *run) repair(states []FileState) error {
	for _, s := range states {
		var err error
		switch s.Action() {
		case ActionCleanThenEncrypt:
			err = r.removeTemp(s.Name)
		case ActionRetire:
			err = r.finishSwapped(s.Name)
		case ActionCleanTemp:
			err = r.cleanTemp(s.Name)
		case ActionRefuse:
			err = &TwoPlaintextError{Name: s.Name}
		case ActionNone, ActionEncrypt, ActionFinishRestore:
		}
		if err != nil {
			return err
		}
	}
	// Read again: a rollback above may have made it plaintext.
	if main, err := dbfile.Classify(r.path(Files[0])); err != nil || main != dbfile.Encrypted {
		return err
	}
	sidecar, pending, err := keyFiles(r.dir)
	if err != nil || sidecar || !pending {
		return err
	}
	// Every opener commits it too (spec §6.3's last row).
	key, err := r.opts.Store.Existing(r.dir)
	clear(key)
	if err != nil {
		return err
	}
	r.did = true
	return nil
}

// betweenKeyFileStats runs between keyFiles' two reads; a test seam.
var betweenKeyFileStats = func(string) {}

// keyFiles reports whether dbkey.json and dbkey.json.pending exist. It
// takes no lock. The pending file is read first: a promotion
// (Pending.Commit) only renames it to dbkey.json, so one landing between
// the two reads makes the second find dbkey.json, never both read absent.
// A mint or a Start fresh still moves key files under dbkey.lock, so
// "neither" read here is no proof on its own (swappedKey reads it again
// under the lock).
func keyFiles(dir string) (sidecar, pending bool, err error) {
	if pending, err = exists(filepath.Join(dir, dbkey.PendingFile)); err != nil {
		return false, false, err
	}
	betweenKeyFileStats(dir)
	sidecar, err = exists(filepath.Join(dir, dbkey.SidecarFile))
	return sidecar, pending, err
}

// keyFilesLocked is keyFiles under dbkey.lock, where no promotion, mint or
// Start fresh runs. A lock that cannot be had in time is ErrCreateBusy.
func keyFilesLocked(dir string, store *dbkey.Store) (sidecar, pending bool, err error) {
	unlock, err := store.Lock(dir)
	if err != nil {
		return false, false, err
	}
	defer unlock()
	return keyFiles(dir)
}

func exists(path string) (bool, error) {
	switch _, err := os.Lstat(path); {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("dbencrypt: stat %s: %w", filepath.Base(path), err)
	}
}

// encrypt runs the steps for the plaintext files in todo (spec §6.2).
func (r *run) encrypt(todo []string) error {
	if !r.opts.Force {
		failures, gaveUp, read, err := readFailures(r.dir, r.opts.Store, r.opts.Version)
		if err != nil {
			return err
		}
		if gaveUp {
			r.res.Failures = failures
			return ErrGaveUp
		}
		// Unread beside a -wal or a -journal (an unclean shutdown leaves one):
		// the run may write, so read it again on a read-write handle before
		// anything is written (no probe, no key), so the cap holds (O12 (a)).
		if !read {
			if err := r.recheckCapRW(); err != nil {
				return err
			}
		}
	}
	if err := probeSwap(r.dir); err != nil {
		return err
	}
	if err := r.checkDisk(todo); err != nil {
		return err
	}
	key, err := r.key()
	if err != nil {
		return err
	}
	defer clear(key)
	if r.opts.Phase != nil {
		r.opts.Phase("encrypt")
	}
	for i, name := range todo {
		if r.ctx.Err() != nil {
			return ErrInterrupted
		}
		if err := r.encryptFile(name, key, i == 0); err != nil {
			return err
		}
	}
	return nil
}

// recheckCapRW reads the failure counter through internal/db's read-write
// opener (keyed by the installed source when the file is encrypted), whose
// open recovers a leftover -wal and whose close checkpoints it; the file
// stays in WAL, as openSource expects. Past the cap it is ErrGaveUp. The
// handle is closed before any source is taken.
func (r *run) recheckCapRW() error {
	path := r.path(Files[0])
	if ok, err := exists(path); err != nil || !ok {
		return err
	}
	d, err := db.OpenExistingRW(path, counterBusy)
	if err != nil {
		return inUse(err)
	}
	defer d.Close()
	failures, err := db.EncryptFailures(d, r.opts.Version)
	if err != nil {
		return fmt.Errorf("dbencrypt: reading the failure counter: %w", err)
	}
	if failures >= db.EncryptMaxFailures {
		r.res.Failures = failures
		return ErrGaveUp
	}
	return nil
}

// probeSwap swaps two empty files in dir, so a disk without an atomic swap
// is found before any key or copy exists (spec §6.1, R6).
func probeSwap(dir string) error {
	a, b := filepath.Join(dir, probeNames[0]), filepath.Join(dir, probeNames[1])
	defer func() {
		for _, p := range []string{a, b} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("dbencrypt: removing the swap probe", "err", err)
			}
		}
	}()
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			return fmt.Errorf("dbencrypt: swap probe: %w", err)
		}
	}
	err := swapFiles(a, b)
	if errors.Is(err, fsutil.ErrSwapUnsupported) {
		return fmt.Errorf("%w: %w", ErrUnsupportedFS, err)
	}
	if err != nil {
		return fmt.Errorf("dbencrypt: swap probe: %w", err)
	}
	return nil
}

// checkDisk asks for 2 × (db + wal) free, summed over todo (R10).
func (r *run) checkDisk(todo []string) error {
	var need int64
	for _, name := range todo {
		for _, p := range []string{r.path(name), r.path(name) + "-wal"} {
			n, err := fileSize(p)
			if err != nil {
				return err
			}
			need += 2 * n
		}
	}
	free, err := db.FreeDiskBytes(r.dir)
	if err != nil {
		return fmt.Errorf("dbencrypt: free disk space: %w", err)
	}
	if free < need {
		return fmt.Errorf("%w: it needs %d bytes, %d available", ErrDisk, need, free)
	}
	return nil
}

// fileSize is path's size; a missing file is 0.
func fileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("dbencrypt: %w", err)
	}
	return info.Size(), nil
}

// key is spec §6.2 step 0, for a workspace with no swapped file: dbkey.json's
// key; else the pending key a crashed run minted, resumed; else a new key. A
// lost key is replaced while no database is encrypted, by the rule a new
// sign-in follows (Store.ForEncryption); with KeepLostKey its error comes back
// instead. A minted or resumed key is kept uncommitted in r.pending until the
// first swap.
func (r *run) key() ([]byte, error) {
	load := r.opts.Store.ForEncryption
	if r.opts.KeepLostKey {
		if err := r.refuseLostSignIns(); err != nil {
			return nil, err
		}
		load = r.opts.Store.ForEncryptionKeepingKey
	}
	key, pending, err := load(r.dir)
	if err != nil {
		return nil, err
	}
	if pending != nil {
		r.pending = pending
		return pending.Key(), nil
	}
	return key, nil
}

// refuseLostSignIns is ErrKeyMissing when dir has no key file and
// watchtower.db holds a sign-in: it was sealed under a key that is gone, and
// may come back, so a new key must not take its place. A sign-in saved after
// this read makes a dbkey.json, which the key load then finds. The handle is
// closed before any source is taken.
func (r *run) refuseLostSignIns() error {
	sidecar, pending, err := keyFiles(r.dir)
	if err != nil || sidecar || pending {
		return err
	}
	path := r.path(Files[0])
	state, err := dbfile.Classify(path)
	if err != nil || state != dbfile.Plaintext {
		return err
	}
	d, err := db.OpenExistingRW(path, inUseBusy)
	if err != nil {
		return inUse(err)
	}
	defer d.Close()
	// A database older than the table has no sign-in.
	if ok, err := d.HasColumns("account_secrets", "kind"); err != nil || !ok {
		return inUse(err)
	}
	var signedIn bool
	if err := d.QueryRowContext(r.ctx, `SELECT EXISTS (SELECT 1 FROM account_secrets)`).Scan(&signedIn); err != nil {
		if r.ctx.Err() != nil {
			return ErrInterrupted
		}
		return inUse(fmt.Errorf("dbencrypt: reading the sign-ins: %w", err))
	}
	if signedIn {
		return fmt.Errorf("%w: %s holds sign-ins and there is no key file", dbkey.ErrKeyMissing, Files[0])
	}
	return nil
}

// source is the plaintext database's connection while its file is
// encrypted: one *sql.Conn of its own handle.
type source struct {
	d    *db.DB
	conn *sql.Conn
	// deleteMode: the file was switched to journal_mode=DELETE, so an abort
	// sets WAL back.
	deleteMode bool
	pageSize   int64
}

func (s *source) close() {
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
	if s.d != nil {
		_ = s.d.Close()
		s.d = nil
	}
}

// openSource opens path and takes it for the run (spec §6.1, §6.2 step 1):
// WAL checkpointed and left for DELETE — which needs every other connection
// gone, else ErrInUse within inUseBusy — then locking_mode=EXCLUSIVE and an
// empty write transaction, so the connection holds SQLite's exclusive lock
// until it closes. On error the returned source still needs abortSource.
func (r *run) openSource(name string) (*source, error) {
	d, err := db.OpenExistingRW(r.path(name), inUseBusy)
	if err != nil {
		return nil, inUse(err)
	}
	s := &source{d: d}
	if s.conn, err = d.Conn(r.ctx); err != nil {
		return s, inUse(err)
	}
	ctx := r.ctx
	if _, err := s.conn.ExecContext(ctx, `PRAGMA temp_store = FILE`); err != nil {
		return s, fmt.Errorf("dbencrypt: temp_store: %w", err)
	}
	var busy, logFrames, checkpointed int64
	if err := s.conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return s, inUse(fmt.Errorf("dbencrypt: wal checkpoint: %w", err))
	}
	if busy != 0 {
		return s, fmt.Errorf("%w: a reader holds %s's WAL", ErrInUse, name)
	}
	var mode string
	if err := s.conn.QueryRowContext(ctx, `PRAGMA journal_mode = DELETE`).Scan(&mode); err != nil {
		return s, inUse(fmt.Errorf("dbencrypt: journal_mode: %w", err))
	}
	if mode != "delete" {
		return s, fmt.Errorf("%w: %s stays in journal_mode %s", ErrInUse, name, mode)
	}
	s.deleteMode = true
	if err := runHook(stageDeleteMode, name); err != nil {
		return s, err
	}
	if err := s.conn.QueryRowContext(ctx, `PRAGMA locking_mode = EXCLUSIVE`).Scan(&mode); err != nil {
		return s, fmt.Errorf("dbencrypt: locking_mode: %w", err)
	}
	tx, err := s.conn.BeginTx(ctx, nil)
	if err != nil {
		return s, inUse(fmt.Errorf("dbencrypt: taking the exclusive lock: %w", err))
	}
	if err := tx.Commit(); err != nil {
		return s, inUse(fmt.Errorf("dbencrypt: taking the exclusive lock: %w", err))
	}
	// Under the lock now: another process may have set WAL back between the
	// switch and the lock, and the export must not run beside a WAL that
	// others can still write.
	if err := s.conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		return s, inUse(fmt.Errorf("dbencrypt: journal_mode: %w", err))
	}
	if mode != "delete" {
		return s, fmt.Errorf("%w: %s went back to journal_mode %s before the lock", ErrInUse, name, mode)
	}
	if err := s.conn.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&s.pageSize); err != nil {
		return s, fmt.Errorf("dbencrypt: page_size: %w", err)
	}
	return s, nil
}

// inUse marks a busy or locked error as ErrInUse.
func inUse(err error) error {
	if db.IsBusy(err) {
		return fmt.Errorf("%w: %w", ErrInUse, err)
	}
	return err
}

// encryptFile runs spec §6.2 steps 1–6 for one plaintext file. Before the
// swap every error aborts (abort): the copy is removed and the source is
// back in WAL. From the swap on, a SIGTERM (ctx) is held to the end of the
// file, and an error leaves the swapped state for the next run (§6.3).
func (r *run) encryptFile(name string, key []byte, first bool) (err error) {
	path, tmp := r.path(name), r.path(name)+SuffixEncrypting
	size, err := fileSize(path)
	if err != nil {
		return err
	}
	src, err := r.openSource(name)
	if err != nil {
		// A SIGTERM while the source is taken (the checkpoint, the lock
		// wait) is an interrupt, as in the export; nothing here is counted.
		return r.abort(name, src, r.classify(err, false))
	}
	defer src.close()
	srcInfo, err := os.Stat(path)
	if err != nil {
		return r.abort(name, src, fmt.Errorf("dbencrypt: %w", err))
	}

	err = db.ExportEncrypted(r.ctx, src.conn, tmp, key)
	if err == nil {
		err = runHook(stageExported, name)
	}
	if err != nil {
		return r.abort(name, src, r.classify(fmt.Errorf("dbencrypt: export %s: %w", name, err), true))
	}
	if err := r.verifyCopy(name, src.conn, key); err != nil {
		return r.abort(name, src, r.classify(err, true))
	}
	if err := runHook(stageVerified, name); err != nil {
		return r.abort(name, src, r.classify(err, true))
	}

	// From the swap to the end of the retire a SIGTERM is held (R5).
	held := r.ctx
	r.ctx = context.WithoutCancel(r.ctx)
	defer func() { r.ctx = held }()

	if err := swapFiles(path, tmp); err != nil {
		return r.swapFailed(name, src, srcInfo, err, first)
	}
	r.did = true
	if err := runHook(stageSwapped, name); err != nil {
		return r.counted(err)
	}
	if r.pending != nil {
		if err := runHook(stageCommit, name); err != nil {
			return r.counted(err)
		}
		if err := r.pending.Commit(); err != nil {
			return r.counted(err)
		}
		r.pending = nil
	}
	if err := verifyKey(path, key); err != nil {
		return r.counted(err)
	}
	if err := r.retire(name, src.pageSize, src.close); err != nil {
		return r.counted(err)
	}
	r.res.Files = append(r.res.Files, name)
	r.res.Bytes += size
	if held.Err() != nil {
		return fmt.Errorf("%w after %s", ErrInterrupted, name)
	}
	return nil
}

// classify maps an export or verification error: an interrupt to
// ErrInterrupted, SQLITE_FULL to ErrDisk; any other error is counted when
// countable.
func (r *run) classify(err error, countable bool) error {
	var se sqlcipher.Error
	switch {
	case r.ctx.Err() != nil:
		return fmt.Errorf("%w: %w", ErrInterrupted, err)
	case errors.As(err, &se) && se.Code == sqlcipher.ErrFull:
		return fmt.Errorf("%w: %w", ErrDisk, err)
	case countable:
		return countedError{err}
	}
	return err
}

// countedError marks a failure O12 (a) counts; abort counts it once the
// source is closed.
type countedError struct{ error }

func (e countedError) Unwrap() error { return e.error }

// verifyCopy is spec §6.2 step 3 on the copy at name's temp: opened keyed on
// its own handle, checked against the source, recorded (watchtower.db),
// switched to WAL and closed — which checkpoints its WAL and removes the
// temp's -wal/-shm — then fsynced.
func (r *run) verifyCopy(name string, src *sql.Conn, key []byte) error {
	tmp := r.path(name) + SuffixEncrypting
	if err := r.checkCopy(name, src, key); err != nil {
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return fmt.Errorf("dbencrypt: open the copy: %w", err)
	}
	serr := f.Sync()
	if cerr := f.Close(); serr == nil {
		serr = cerr
	}
	if serr != nil {
		return fmt.Errorf("dbencrypt: fsync the copy: %w", serr)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if ok, err := exists(tmp + suffix); err != nil {
			return err
		} else if ok {
			return fmt.Errorf("dbencrypt: %s%s is still there after the copy closed", filepath.Base(tmp), suffix)
		}
	}
	return nil
}

func (r *run) checkCopy(name string, src *sql.Conn, key []byte) (err error) {
	copyDB := openPrivate(r.path(name)+SuffixEncrypting, "mode=rw", key)
	defer func() {
		if cerr := copyDB.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("dbencrypt: close the copy: %w", cerr)
		}
	}()
	c, err := copyDB.Conn(r.ctx)
	if err != nil {
		return fmt.Errorf("dbencrypt: open the copy: %w", err)
	}
	defer func() { _ = c.Close() }()
	if err := db.VerifyCopy(r.ctx, src, c); err != nil {
		return fmt.Errorf("dbencrypt: verify %s: %w", name, err)
	}
	if name == Files[0] {
		if err := db.WriteCopyRecord(r.ctx, c); err != nil {
			return fmt.Errorf("dbencrypt: %w", err)
		}
	}
	var mode string
	if err := c.QueryRowContext(r.ctx, `PRAGMA journal_mode = WAL`).Scan(&mode); err != nil {
		return fmt.Errorf("dbencrypt: copy journal_mode: %w", err)
	}
	if mode != "wal" {
		return fmt.Errorf("dbencrypt: the copy stays in journal_mode %s", mode)
	}
	return nil
}

// swapFailed handles a failed swap. An unsupported disk aborts with
// ErrUnsupportedFS (and drops a key minted for this run when it is the first
// file): the kernel renamed nothing. Any other failure aborts, counted, only
// when the name still holds the source's inode, which proves the swap did
// not happen. When that cannot be proven (the stat fails) or the name holds
// another inode (the exchange happened and only the directory fsync failed),
// both files stay for the next run's Inspect: removing the temp then could
// delete the only plaintext. The source is closed without setting WAL back:
// its connection may now point at the temp, and a WAL it made would carry
// the live name. The failure is counted. Whether the swap happened is read
// with a stat, never by opening the source file: closing any descriptor on
// it would drop the source connection's lock.
func (r *run) swapFailed(name string, src *source, srcInfo os.FileInfo, err error, first bool) error {
	if errors.Is(err, fsutil.ErrSwapUnsupported) {
		aerr := r.abort(name, src, fmt.Errorf("%w: %w", ErrUnsupportedFS, err))
		// Dropping the pending key leaves dbkey.dev alone, which a run with
		// KeepLostKey never replaces: it keeps the key for the next start.
		if first && r.pending != nil && !r.opts.KeepLostKey {
			r.dropPending(r.pending.Sidecar().KeyID)
			r.pending = nil
		}
		return aerr
	}
	cause := fmt.Errorf("dbencrypt: swap %s: %w", name, err)
	now, serr := statFile(r.path(name))
	if serr == nil && os.SameFile(now, srcInfo) {
		return r.abort(name, src, countedError{cause})
	}
	if serr != nil {
		cause = errors.Join(cause, fmt.Errorf("dbencrypt: whether the swap happened is unknown: %w", serr))
	}
	r.did = true
	src.close()
	return r.counted(cause)
}

// abort undoes a file's steps before its swap (spec §6.1, R11): the copy and
// its -wal/-shm are removed, the source goes back to journal_mode=WAL when it
// was switched (a failure there is logged; cause is returned), the source is
// closed, and a counted cause is counted. A plaintext temp is not the run's
// copy (it appeared after run looked): it stays, and the error is
// ErrTwoPlaintext, not counted.
func (r *run) abort(name string, src *source, cause error) error {
	switch err := r.keepPlaintextTemp(name); {
	case err == nil:
		removeWithCompanions(r.path(name) + SuffixEncrypting)
	case errors.Is(err, ErrTwoPlaintext):
		cause = err
	default:
		slog.Warn("dbencrypt: the copy stays, it cannot be read", "file", name+SuffixEncrypting, "err", err)
	}
	if src != nil {
		if src.deleteMode && src.conn != nil {
			if err := backToWAL(src.conn); err != nil {
				slog.Warn("dbencrypt: setting journal_mode=WAL back", "file", name, "err", err)
			}
		}
		src.close()
	}
	var counted countedError
	if errors.As(cause, &counted) {
		return r.counted(counted.error)
	}
	return cause
}

// backToWAL leaves the exclusive locking mode and sets WAL back. It runs on
// an uncancelled context: an interrupt must not leave the file in DELETE.
func backToWAL(c *sql.Conn) error {
	ctx := context.Background()
	var mode string
	if err := c.QueryRowContext(ctx, `PRAGMA locking_mode = NORMAL`).Scan(&mode); err != nil {
		return err
	}
	if err := c.QueryRowContext(ctx, `PRAGMA journal_mode = WAL`).Scan(&mode); err != nil {
		return err
	}
	if mode != "wal" {
		return fmt.Errorf("journal_mode is %s", mode)
	}
	return nil
}

// counted counts cause toward the cap (O12 (a)) and returns it, joined
// with the counter's own error if that failed too.
func (r *run) counted(cause error) error {
	failures, err := countFailure(r.dir, r.opts.Version)
	if err != nil {
		slog.Warn("dbencrypt: counting the failure", "err", err)
		return errors.Join(cause, fmt.Errorf("dbencrypt: counting the failure: %w", err))
	}
	r.res.Failures = failures
	r.res.GaveUp = failures >= db.EncryptMaxFailures
	return cause
}

// dropPending clears a pending key this run minted or resumed and that no
// file needs. A refusal (dbkey.json exists, an encrypted file may need it)
// leaves it; the next run's step 0 decides.
func (r *run) dropPending(keyID string) {
	err := r.opts.Store.DropPending(r.dir, keyID)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrExist), errors.Is(err, dbkey.ErrPendingInUse):
		slog.Info("dbencrypt: the pending key stays", "reason", err)
	default:
		slog.Warn("dbencrypt: dropping the pending key", "err", err)
	}
}

// removeTemp removes name's temp and its companions: a copy a crash left
// before the swap (spec §6.3 row 1). It refuses a plaintext temp.
func (r *run) removeTemp(name string) error {
	if err := r.keepPlaintextTemp(name); err != nil {
		return err
	}
	tmp := r.path(name) + SuffixEncrypting
	for _, p := range withCompanions(tmp) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("dbencrypt: remove %s: %w", filepath.Base(p), err)
		}
	}
	r.did = true
	return fsutil.SyncDir(r.dir)
}

// keepPlaintextTemp is a *TwoPlaintextError when name's temp is plaintext now,
// read right before a removal. A temp that cannot be read is an error too: its
// removal waits for a run that can tell what it is.
func (r *run) keepPlaintextTemp(name string) error {
	state, err := dbfile.ClassifyTransient(r.path(name) + SuffixEncrypting)
	if err != nil {
		return fmt.Errorf("dbencrypt: %w", err)
	}
	if state == dbfile.Plaintext {
		return &TwoPlaintextError{Name: name}
	}
	return nil
}

// withCompanions is path with its -wal, -shm and -journal.
func withCompanions(path string) []string {
	out := []string{path}
	for _, c := range companions {
		out = append(out, path+c)
	}
	return out
}

// removeWithCompanions removes path and its companions, logging a failure:
// for an abort, whose own error is the one returned.
func removeWithCompanions(path string) {
	for _, p := range withCompanions(path) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("dbencrypt: removing the copy", "file", filepath.Base(p), "err", err)
		}
	}
}
