package dbkey

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/dbfile"
)

// mainDatabaseFiles are the workspace's databases (dbkey cannot import
// internal/db, which names them too).
var mainDatabaseFiles = []string{"watchtower.db", "agentlog.db"}

// setAsidePrefixes name the set-aside sidecars whose keys Status marks
// (Start fresh sets a pending sidecar aside too).
var setAsidePrefixes = []string{SidecarFile + ".unreadable-", SidecarFile + ".stale-", PendingFile + ".unreadable-"}

// SetAsideStampLayout is the UTC stamp on a set-aside file
// (dbkey.json.stale-<stamp>; Start fresh's <name>.unreadable-<stamp> uses it
// too).
const SetAsideStampLayout = "20060102T150405Z"

// SetAsideName is name's set-aside name: <name>.unreadable-<stamp>, except
// that a database's WAL and shared-memory files keep SQLite's pairing with
// their main file, <main>.unreadable-<stamp>-wal and -shm, so renaming the
// set-aside main file back brings its WAL with it. Start fresh and the
// restore of the unencrypted copy name what they set aside with it.
func SetAsideName(name, stamp string) string {
	for _, suffix := range []string{"-wal", "-shm"} {
		if main, ok := strings.CutSuffix(name, suffix); ok && strings.HasSuffix(main, ".db") {
			return main + ".unreadable-" + stamp + suffix
		}
	}
	return name + ".unreadable-" + stamp
}

// Store reads and creates workspace keys. It caches one copy of each loaded
// key per directory for the process's life.
type Store struct {
	kc       Keychain
	rand     io.Reader
	now      func() time.Time
	lockWait time.Duration
	// readBack reads a dbkey.dev just written, as an opener will: a disk
	// that keeps no file permissions shows there. Tests replace it.
	readBack func(dir string) ([]byte, error)

	mu    sync.Mutex
	cache map[string]cachedKey
}

type cachedKey struct {
	keyID string
	key   []byte
}

// NewStore builds a store on kc; nil means a platform with no Keychain.
func NewStore(kc Keychain) *Store {
	return &Store{
		kc:       kc,
		rand:     rand.Reader,
		now:      time.Now,
		lockWait: 10 * time.Second,
		readBack: readDevKey,
		cache:    map[string]cachedKey{},
	}
}

// Capability is the kind a new key gets: KindMac with an access group,
// KindDev without the entitlement or with no Keychain.
func (s *Store) Capability() (Kind, error) {
	kind, _, err := s.capability()
	return kind, err
}

func (s *Store) capability() (Kind, string, error) {
	if s.kc == nil {
		return KindDev, "", nil
	}
	group, err := s.kc.AccessGroup()
	switch {
	case err == nil:
		return KindMac, group, nil
	case errors.Is(err, ErrNoEntitlement):
		return KindDev, "", nil
	}
	return "", "", err
}

// Existing returns the key of the workspace in dir: a fresh copy on every
// call. It never creates a key, and takes the lock only to finish a pending
// sidecar beside an encrypted database (a run that crashed between its swap
// and its commit): that key, when it loads, is committed and returned.
func (s *Store) Existing(dir string) ([]byte, error) {
	sc, err := ReadSidecar(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return s.existingPending(dir)
	}
	if err != nil {
		return nil, err
	}
	return s.keyFor(dir, sc)
}

// existingPending is Existing with no dbkey.json. Only key loss reads as
// ErrKeyMissing; any other failure (a locked Keychain, an OSStatus) comes
// back as it is, so no caller offers Start fresh for it.
func (s *Store) existingPending(dir string) ([]byte, error) {
	state, stateErr := dbfile.Classify(filepath.Join(dir, mainDatabaseFile))
	missing := fmt.Errorf("%w: no %s", ErrKeyMissing, SidecarFile)
	if state == dbfile.Encrypted {
		missing = fmt.Errorf("%w: encrypted database without %s", ErrKeyMissing, SidecarFile)
	}
	switch _, err := os.Lstat(filepath.Join(dir, PendingFile)); {
	case errors.Is(err, fs.ErrNotExist):
		return nil, missing
	case err != nil:
		return nil, fmt.Errorf("dbkey: stat %s: %w", PendingFile, err)
	}
	if stateErr != nil {
		return nil, stateErr
	}
	if state != dbfile.Encrypted {
		// A plaintext watchtower.db: Stage 3 is mid-run, and its pending
		// key is the run's to commit.
		return nil, missing
	}
	key, err := s.promotePending(dir)
	if errors.Is(err, ErrKeyMissing) {
		return nil, fmt.Errorf("%w: %w", missing, err)
	}
	return key, err
}

// promotePending commits the pending key under the lock, after re-reading
// the files: another process may have promoted it already. When this
// process already holds dir's lock (Start fresh's check, an unlock open the
// database under it) waiting would only time out on itself, so it loads the
// pending key and leaves the commit to the next opener; that key is not
// cached, so each such call loads it again.
func (s *Store) promotePending(dir string) ([]byte, error) {
	if lockHeldHere(dir) {
		_, key, err := s.pendingKey(dir)
		return key, err
	}
	unlock, err := s.lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	switch sc, err := ReadSidecar(dir); {
	case err == nil:
		return s.keyFor(dir, sc)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	sc, key, err := s.pendingKey(dir)
	if err != nil {
		return nil, err
	}
	p := &Pending{store: s, dir: dir, sc: sc, key: key}
	if err := p.Commit(); err != nil {
		clear(key)
		return nil, err
	}
	return key, nil
}

// pendingKey loads the key dbkey.json.pending names, writing nothing. No
// pending file, or a torn one (written before any key material), is
// ErrKeyMissing.
func (s *Store) pendingKey(dir string) (Sidecar, []byte, error) {
	sc, err := readSidecarFile(filepath.Join(dir, PendingFile))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrSidecarCorrupt) {
		return Sidecar{}, nil, fmt.Errorf("%w: %w", ErrKeyMissing, err)
	}
	if err != nil {
		return Sidecar{}, nil, err
	}
	key, err := s.load(dir, sc)
	if err != nil {
		return Sidecar{}, nil, err
	}
	return sc, key, nil
}

// LoadPending returns the workspace's key without promoting anything:
// dbkey.json's key, else the pending key. It takes no lock and writes
// nothing, for a check that must only read. Neither file is ErrKeyMissing
// wrapping fs.ErrNotExist.
func (s *Store) LoadPending(dir string) ([]byte, error) {
	sc, err := ReadSidecar(dir)
	switch {
	case err == nil:
		return s.keyFor(dir, sc)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	_, key, err := s.pendingKey(dir)
	return key, err
}

// Resume returns, under the lock and uncommitted, the pending key a crashed
// run minted. A dbkey.json is fs.ErrExist (the caller uses Existing). No
// pending key is fs.ErrNotExist (the caller mints); so is a torn pending
// file or a pending key that is lost (lostKey), once its leftovers are
// deleted. Any other failure is returned with nothing deleted.
func (s *Store) Resume(dir string) (*Pending, error) {
	unlock, err := s.lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	switch _, err := os.Lstat(filepath.Join(dir, SidecarFile)); {
	case err == nil:
		return nil, fmt.Errorf("dbkey: %s: %w", SidecarFile, fs.ErrExist)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("dbkey: stat %s: %w", SidecarFile, err)
	}
	pending, err := s.takePending(dir)
	if err == nil && pending == nil {
		return nil, fmt.Errorf("dbkey: no %s with a key: %w", PendingFile, fs.ErrNotExist)
	}
	return pending, err
}

// DropPending clears the pending key keyID under the lock: its SE key and
// wrapped item (already gone is fine) and dbkey.json.pending. No pending
// file is nil (nothing to clear). It refuses beside a dbkey.json
// (fs.ErrExist), a pending file that names another key, and while an
// encrypted watchtower.db or agentlog.db exists (ErrPendingInUse): data may
// need that key.
func (s *Store) DropPending(dir, keyID string) error {
	unlock, err := s.lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	switch _, err := os.Lstat(filepath.Join(dir, SidecarFile)); {
	case err == nil:
		return fmt.Errorf("dbkey: drop %s: %s exists: %w", PendingFile, SidecarFile, fs.ErrExist)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("dbkey: stat %s: %w", SidecarFile, err)
	}
	sc, err := readSidecarFile(filepath.Join(dir, PendingFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case sc.KeyID != keyID:
		return fmt.Errorf("dbkey: drop %s: it names key %s, not %s", PendingFile, sc.KeyID, keyID)
	}
	encrypted, err := encryptedPresent(dir)
	if err != nil {
		return err
	}
	if encrypted {
		return fmt.Errorf("%w: drop %s for key %s", ErrPendingInUse, PendingFile, keyID)
	}
	return s.dropPending(dir, &sc)
}

// keyFor returns a copy of sc's key, from the cache or loaded and cached.
// Only a success is cached.
func (s *Store) keyFor(dir string, sc Sidecar) ([]byte, error) {
	if key := s.cached(dir, sc.KeyID); key != nil {
		return key, nil
	}
	key, err := s.load(dir, sc)
	if err != nil {
		return nil, err
	}
	s.remember(dir, sc.KeyID, key)
	return key, nil
}

// cached returns a copy of dir's cached key when it is keyID's, else nil.
// The copy is made under the lock: remember zeroes a replaced entry.
func (s *Store) cached(dir, keyID string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.cache[cacheKey(dir)]; ok && c.keyID == keyID {
		return slices.Clone(c.key)
	}
	return nil
}

// remember caches a copy of key for dir. An entry for the same key id is
// kept as is (concurrent misses load the same key); an entry for another
// key id is zeroed and replaced.
func (s *Store) remember(dir, keyID string, key []byte) {
	dir = cacheKey(dir)
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.cache[dir]; ok {
		if old.keyID == keyID {
			return
		}
		clear(old.key)
	}
	s.cache[dir] = cachedKey{keyID: keyID, key: slices.Clone(key)}
}

// cacheKey is dir as an absolute path, so every spelling of one workspace
// shares one cache entry.
func cacheKey(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		return abs
	}
	return filepath.Clean(dir)
}

// load reads sc's key from its provider.
func (s *Store) load(dir string, sc Sidecar) ([]byte, error) {
	if sc.Kind == KindDev {
		return readDevKey(dir)
	}
	if s.kc == nil {
		return nil, ErrOtherPlatform
	}
	group, err := s.kc.AccessGroup()
	if err != nil {
		if errors.Is(err, ErrNoEntitlement) {
			return nil, err
		}
		return nil, fmt.Errorf("%w (%w)", ErrNoEntitlement, err)
	}
	blob, err := s.kc.GetWrapped(group, sc.KeyID)
	if err != nil {
		return nil, err
	}
	defer clear(blob)
	key, err := s.kc.Unwrap(group, SETagPrefix+sc.KeyID, blob)
	if err != nil {
		switch {
		case errors.Is(err, ErrLocked), errors.Is(err, ErrNoEntitlement), errors.Is(err, ErrKeyMissing):
			return nil, err
		case errors.Is(err, ErrUnwrapRejected):
			// A present blob that does not open: it was wrapped on another
			// Secure Enclave or by a replaced SE key.
			return nil, fmt.Errorf("%w: unwrap: %w", ErrKeyMissing, err)
		case errors.Is(err, ErrKeychain):
			return nil, err
		}
		// An unknown failure is never key loss.
		return nil, fmt.Errorf("%w: unwrap: %w", ErrKeychain, err)
	}
	if len(key) != KeyLen {
		clear(key)
		return nil, fmt.Errorf("%w: the wrapped key is %d bytes, want %d", ErrKeychain, len(key), KeyLen)
	}
	return key, nil
}

// ForNew returns the key a new database or sign-in in dir gets, creating it
// under the lock when the workspace has none or its key is lost (lostKey). It
// never returns a nil key without an error.
func (s *Store) ForNew(dir string) ([]byte, error) {
	unlock, err := s.lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	key, pending, err := s.currentOrNew(dir)
	if err != nil || pending == nil {
		return key, err
	}
	if err := pending.Commit(); err != nil {
		pending.discard()
		return nil, err
	}
	return pending.key, nil
}

// ForEncryption is ForNew for a run that encrypts dir's databases: a key that
// dbkey.json does not name yet (minted now, or left by a crashed run) comes
// back uncommitted, for the caller to commit at its first swap. Exactly one of
// the key and the pending key is set when err is nil.
func (s *Store) ForEncryption(dir string) ([]byte, *Pending, error) {
	unlock, err := s.lock(dir)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	return s.currentOrNew(dir)
}

// ForEncryptionKeepingKey is ForEncryption for a run nobody asked for: it
// never replaces a key, so no key file is moved, dropped or written over. It
// makes a new key only when dir has none of dbkey.json, dbkey.json.pending and
// dbkey.dev and no encrypted database. A key that does not load is its load
// error; files that leave no key to load are ErrKeyMissing. Every file is then
// in place.
func (s *Store) ForEncryptionKeepingKey(dir string) ([]byte, *Pending, error) {
	unlock, err := s.lock(dir)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	sc, err := ReadSidecar(dir)
	switch {
	case err == nil:
		key, err := s.keyFor(dir, sc)
		return key, nil, err
	case !errors.Is(err, fs.ErrNotExist):
		return nil, nil, err
	}
	// Lstat, not the read's error: a dev key file that is gone may carry
	// fs.ErrNotExist too.
	switch _, err := os.Lstat(filepath.Join(dir, PendingFile)); {
	case err == nil:
		sc, key, err := s.pendingKey(dir)
		if err != nil {
			return nil, nil, err
		}
		return nil, &Pending{store: s, dir: dir, sc: sc, key: key}, nil
	case !errors.Is(err, fs.ErrNotExist):
		return nil, nil, fmt.Errorf("dbkey: stat %s: %w", PendingFile, err)
	}
	switch _, err := os.Lstat(filepath.Join(dir, DevKeyFile)); {
	case err == nil:
		return nil, nil, fmt.Errorf("%w: %s without %s", ErrKeyMissing, DevKeyFile, SidecarFile)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, nil, fmt.Errorf("dbkey: stat %s: %w", DevKeyFile, err)
	}
	encrypted, err := encryptedPresent(dir)
	if err != nil {
		return nil, nil, err
	}
	if encrypted {
		return nil, nil, fmt.Errorf("%w: an encrypted database exists and there is no %s", ErrKeyMissing, SidecarFile)
	}
	pending, err := s.mintLocked(dir)
	return nil, pending, err
}

// currentOrNew runs with the lock held: the key dbkey.json names, or, when
// there is none or it is lost, a pending key that is not committed yet.
func (s *Store) currentOrNew(dir string) (key []byte, pending *Pending, err error) {
	sc, err := ReadSidecar(dir)
	if errors.Is(err, fs.ErrNotExist) {
		pending, err = s.recoverOrMint(dir)
		return nil, pending, err
	}
	if err == nil {
		// Its error may carry fs.ErrNotExist too (a dev key file that is gone).
		if key, err = s.keyFor(dir, sc); err == nil {
			return key, nil, nil
		}
	}
	pending, err = s.replaceStale(dir, err)
	return nil, pending, err
}

// replaceStale handles a sidecar whose key failed with cause. A lost key
// (lostKey) sets the sidecar (a recovery file and a dev key file with it)
// aside, then uses a pending key that loads or mints: only sign-ins sealed
// under the lost key go with it. Any other cause, a pending key that cannot
// be read now, and a taken set-aside name (fs.ErrExist) are returned with
// every file in place.
func (s *Store) replaceStale(dir string, cause error) (*Pending, error) {
	if err := lostKey(dir, cause); err != nil {
		return nil, err
	}
	// Before any rename: a dev pending key is read from dbkey.dev.
	pending, err := s.takePending(dir)
	if err != nil {
		return nil, err
	}
	// The recovery file and a dev key file go with the sidecar: a set-aside
	// sidecar may come back, and the re-mint would overwrite dbkey.dev.
	aside := []string{SidecarFile, RecoveryFile, DevKeyFile}
	if pending != nil && pending.sc.Kind == KindDev {
		aside = aside[:2] // dbkey.dev is the pending key's
	}
	stamp := s.now().UTC().Format(SetAsideStampLayout)
	// All names before the first rename: one replacement in the same second
	// must not overwrite another's files.
	for _, name := range aside {
		if err := requireAbsent(filepath.Join(dir, name+".stale-"+stamp)); err != nil {
			pending.discard()
			return nil, fmt.Errorf("dbkey: set aside %s: %w", name, err)
		}
	}
	for _, name := range aside {
		err := os.Rename(filepath.Join(dir, name), filepath.Join(dir, name+".stale-"+stamp))
		if err != nil && (name == SidecarFile || !errors.Is(err, fs.ErrNotExist)) {
			pending.discard()
			return nil, fmt.Errorf("dbkey: set aside %s: %w", name, err)
		}
	}
	if err := syncDir(dir); err != nil {
		pending.discard()
		return nil, err
	}
	return s.pendingOrMint(dir, pending)
}

// recoverOrMint runs with the lock held and no sidecar: it takes a pending
// key that loads and otherwise mints, unless an encrypted database is there:
// its key is lost, and a new key would never open it.
func (s *Store) recoverOrMint(dir string) (*Pending, error) {
	pending, err := s.takePending(dir)
	if err != nil {
		return nil, err
	}
	if pending == nil {
		encrypted, err := encryptedPresent(dir)
		if err != nil {
			return nil, err
		}
		if encrypted {
			return nil, fmt.Errorf("%w: an encrypted database exists and %s has no key for it",
				ErrKeyMissing, SidecarFile)
		}
	}
	return s.pendingOrMint(dir, pending)
}

// lostKey decides what cause, a failed load of dir's sidecar or pending key,
// means: nil when the key is gone and may be replaced, else the error to
// return with every file in place. A key is gone when it is missing or
// damaged, or a Mac's where there is no Keychain, and only while no encrypted
// database needs it.
func lostKey(dir string, cause error) error {
	if !errors.Is(cause, ErrKeyMissing) && !errors.Is(cause, ErrSidecarCorrupt) && !errors.Is(cause, ErrOtherPlatform) {
		return cause
	}
	encrypted, err := encryptedPresent(dir)
	switch {
	case err != nil:
		return err
	case !encrypted:
		return nil
	case errors.Is(cause, ErrSidecarCorrupt) && !errors.Is(cause, ErrKeyMissing):
		return fmt.Errorf("%w: %w", ErrKeyMissing, cause)
	}
	return cause
}

// takePending is dir's pending key with its key loaded, not committed yet;
// nil when there is none. A torn pending file and a pending key that is lost
// (lostKey) are dropped; one that fails for any other reason is the error,
// and nothing changes.
func (s *Store) takePending(dir string) (*Pending, error) {
	sc, err := readSidecarFile(filepath.Join(dir, PendingFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case errors.Is(err, ErrSidecarCorrupt):
		// A torn pending file: written before any Keychain item, so nothing
		// stands behind it.
		return nil, s.dropPending(dir, nil)
	case err != nil:
		return nil, err
	}
	key, err := s.load(dir, sc)
	if err == nil {
		return &Pending{store: s, dir: dir, sc: sc, key: key}, nil
	}
	if err := lostKey(dir, err); err != nil {
		return nil, err
	}
	return nil, s.dropPending(dir, &sc)
}

// pendingOrMint is pending, or a new key when pending is nil.
func (s *Store) pendingOrMint(dir string, pending *Pending) (*Pending, error) {
	if pending != nil {
		return pending, nil
	}
	return s.mintLocked(dir)
}

// discard zeroes the key of a pending that is not used; nil is fine.
func (p *Pending) discard() {
	if p != nil {
		clear(p.key)
	}
}

// dropPending deletes what a pending key that never finished left behind
// (sc nil: a torn pending file, nothing to delete) and the pending file. It
// refuses while an encrypted database exists: data may need that key.
func (s *Store) dropPending(dir string, sc *Sidecar) error {
	encrypted, err := encryptedPresent(dir)
	if err != nil {
		return err
	}
	if encrypted {
		return fmt.Errorf("%w: %s names a key that is gone, and an encrypted database exists",
			ErrKeyMissing, PendingFile)
	}
	// With no Keychain here, a Mac's key is not on this machine to delete.
	if sc != nil && sc.Kind == KindMac && s.kc != nil {
		group, err := s.kc.AccessGroup()
		if err != nil {
			return err
		}
		if err := s.kc.DeleteSEKey(group, SETagPrefix+sc.KeyID); err != nil && !errors.Is(err, ErrKeyMissing) {
			return err
		}
		if err := s.kc.DeleteWrapped(group, sc.KeyID); err != nil && !errors.Is(err, ErrKeyMissing) {
			return err
		}
	}
	if err := os.Remove(filepath.Join(dir, PendingFile)); err != nil {
		return fmt.Errorf("dbkey: remove %s: %w", PendingFile, err)
	}
	return syncDir(dir)
}

// Pending is a minted key whose sidecar is still dbkey.json.pending.
type Pending struct {
	store *Store
	dir   string
	sc    Sidecar
	key   []byte
}

// Key returns a copy of the minted key.
func (p *Pending) Key() []byte { return slices.Clone(p.key) }

// Sidecar is the sidecar Commit makes current.
func (p *Pending) Sidecar() Sidecar { return p.sc }

// Commit renames the pending file to dbkey.json and fsyncs the directory.
// With the pending file gone and dbkey.json naming this key, another
// process promoted it first, and Commit is nil; any other dbkey.json is an
// error naming both key ids.
func (p *Pending) Commit() error {
	err := os.Rename(filepath.Join(p.dir, PendingFile), filepath.Join(p.dir, SidecarFile))
	if errors.Is(err, fs.ErrNotExist) {
		return p.promotedElsewhere(err)
	}
	if err != nil {
		return fmt.Errorf("dbkey: commit %s: %w", PendingFile, err)
	}
	if err := syncDir(p.dir); err != nil {
		return err
	}
	p.store.remember(p.dir, p.sc.KeyID, p.key)
	return nil
}

// promotedElsewhere is Commit with no pending file (renameErr): nil when
// dbkey.json already names p's key.
func (p *Pending) promotedElsewhere(renameErr error) error {
	sc, err := ReadSidecar(p.dir)
	if err != nil {
		return fmt.Errorf("dbkey: commit %s: %w (%s: %w)", PendingFile, renameErr, SidecarFile, err)
	}
	if sc.KeyID != p.sc.KeyID {
		return fmt.Errorf("dbkey: commit %s: it is gone and %s names key %s, not %s",
			PendingFile, SidecarFile, sc.KeyID, p.sc.KeyID)
	}
	p.store.remember(p.dir, p.sc.KeyID, p.key)
	return nil
}

// Mint creates a new key under the lock and leaves its sidecar pending
// until Commit. It refuses a workspace that already has a sidecar or a
// pending file (fs.ErrExist).
func (s *Store) Mint(dir string) (*Pending, error) {
	unlock, err := s.lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return s.mintLocked(dir)
}

// mintLocked writes the pending file first, then the key material: a crash
// at any step leaves a pending file that recoverOrMint resolves. A dbkey.dev
// that is there with no sidecar is set aside before anything is written, and
// stays so when a later step fails.
func (s *Store) mintLocked(dir string) (*Pending, error) {
	switch _, err := os.Stat(filepath.Join(dir, SidecarFile)); {
	case err == nil:
		return nil, fmt.Errorf("dbkey: %s: %w", SidecarFile, fs.ErrExist)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("dbkey: stat %s: %w", SidecarFile, err)
	}
	if err := requireAbsent(filepath.Join(dir, PendingFile)); err != nil {
		return nil, err // dbkey.dev may be the pending key's
	}
	kind, group, err := s.capability()
	if err != nil {
		return nil, err
	}
	var id [16]byte
	if _, err := io.ReadFull(s.rand, id[:]); err != nil {
		return nil, fmt.Errorf("dbkey: random key id: %w", err)
	}
	now := s.now().UTC()
	sc := Sidecar{Format: SidecarFormat, KeyID: hex.EncodeToString(id[:]), Kind: kind,
		CreatedAt: now.Format(time.RFC3339)}
	data, err := json.Marshal(sc)
	if err != nil {
		return nil, fmt.Errorf("dbkey: encode sidecar: %w", err)
	}
	if kind == KindDev {
		if err := setAsideLoneDevKey(dir, now.Format(SetAsideStampLayout)); err != nil {
			return nil, err
		}
	}
	key := make([]byte, KeyLen)
	if _, err := io.ReadFull(s.rand, key); err != nil {
		return nil, fmt.Errorf("dbkey: random key: %w", err)
	}
	if err := writeNewFile(filepath.Join(dir, PendingFile), data); err != nil {
		clear(key)
		return nil, err
	}

	tag := SETagPrefix + sc.KeyID
	if kind == KindMac {
		if err = s.kc.CreateSEKey(group, tag); err == nil {
			err = s.wrapAndStore(group, tag, sc.KeyID, key)
		}
	} else {
		err = s.makeDevKey(dir, key)
	}
	if err != nil {
		clear(key)
		return nil, err
	}
	return &Pending{store: s, dir: dir, sc: sc, key: key}, nil
}

// makeDevKey writes dbkey.dev and reads it back as an opener will. On a disk
// that keeps no file permissions no opener would take it. When either fails,
// dbkey.dev and the pending file, both this mint's, go again: a pending file
// without its key would read as a lost key at every later start.
func (s *Store) makeDevKey(dir string, key []byte) error {
	made := []string{PendingFile} // writeDevKey removes its own on an error
	err := writeDevKey(dir, key)
	if err == nil {
		var back []byte
		back, err = s.readBack(dir)
		clear(back)
		if err == nil {
			return nil
		}
		made = []string{DevKeyFile, PendingFile}
	}
	for _, name := range made {
		err = errors.Join(err, removeMade(filepath.Join(dir, name)))
	}
	return errors.Join(err, syncDir(dir))
}

func (s *Store) wrapAndStore(group, tag, keyID string, key []byte) error {
	blob, err := s.kc.Wrap(group, tag, key)
	if err != nil {
		return err
	}
	defer clear(blob)
	return s.kc.AddWrapped(group, keyID, blob)
}

// Status reports the workspace's key without ever returning it.
func (s *Store) Status(dir string) Status {
	st := Status{Kind: "none"}
	ownID := ""
	sc, err := ReadSidecar(dir)
	switch {
	case err == nil:
		st.Kind, st.KeyID, st.CreatedAt, ownID = string(sc.Kind), sc.KeyID, sc.CreatedAt, sc.KeyID
		st.RestoredAt = sc.RestoredAt
		key, kerr := s.keyFor(dir, sc)
		clear(key)
		st.Keychain = keychainState(kerr)
	case errors.Is(err, fs.ErrNotExist):
		if p, perr := readSidecarFile(filepath.Join(dir, PendingFile)); perr == nil {
			ownID = p.KeyID
		}
		if _, _, cerr := s.capability(); s.kc == nil {
			st.Keychain = keychainState(ErrUnsupported)
		} else {
			st.Keychain = keychainState(cerr)
		}
	default:
		st.Keychain = keychainState(err)
	}
	st.OtherKeys = s.otherKeys(dir, ownID)
	st.Recovery, st.RecoveryCreatedAt = recoveryState(dir, st.KeyID)
	return st
}

// keychainState maps an error to Status.Keychain. The order matters: a
// damaged sidecar beside a database is ErrKeyMissing wrapping
// ErrSidecarCorrupt and reports missing, so ErrKeyMissing is tested before
// ErrSidecarCorrupt.
func keychainState(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrLocked):
		return "locked"
	case errors.Is(err, ErrNoEntitlement):
		return "no_entitlement"
	case errors.Is(err, ErrKeyMissing):
		return "missing"
	case errors.Is(err, ErrUnsupported):
		return "unsupported"
	case errors.Is(err, ErrSidecarCorrupt):
		return "corrupt"
	}
	return "error"
}

// otherKeys lists the group's wrapped keys other than ownID, from item
// attributes only. Any failure leaves it empty.
func (s *Store) otherKeys(dir, ownID string) []OtherKey {
	if s.kc == nil {
		return nil
	}
	group, err := s.kc.AccessGroup()
	if err != nil {
		return nil
	}
	ids, err := s.kc.ListWrapped(group)
	if err != nil {
		return nil
	}
	setAside := setAsideKeyIDs(dir)
	var out []OtherKey
	for _, id := range ids {
		if id != ownID {
			out = append(out, OtherKey{KeyID: id, SetAside: setAside[id]})
		}
	}
	slices.SortFunc(out, func(a, b OtherKey) int { return strings.Compare(a.KeyID, b.KeyID) })
	return out
}

// setAsideKeyIDs are the key ids the set-aside sidecars in dir name.
func setAsideKeyIDs(dir string) map[string]bool {
	ids := map[string]bool{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ids
	}
	for _, e := range entries {
		if !slices.ContainsFunc(setAsidePrefixes, func(p string) bool { return strings.HasPrefix(e.Name(), p) }) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var named struct {
			KeyID string `json:"key_id"`
		}
		if json.Unmarshal(data, &named) == nil && named.KeyID != "" {
			ids[named.KeyID] = true
		}
	}
	return ids
}

// encryptedPresent: an encrypted watchtower.db or agentlog.db in dir.
func encryptedPresent(dir string) (bool, error) {
	for _, name := range mainDatabaseFiles {
		state, err := dbfile.Classify(filepath.Join(dir, name))
		if err != nil {
			return false, err
		}
		if state == dbfile.Encrypted {
			return true, nil
		}
	}
	return false, nil
}
