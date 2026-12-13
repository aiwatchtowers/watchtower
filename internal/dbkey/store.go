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

// Store reads and creates workspace keys. It caches one copy of each loaded
// key per directory for the process's life.
type Store struct {
	kc       Keychain
	rand     io.Reader
	now      func() time.Time
	lockWait time.Duration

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
		cache:    map[string]cachedKey{},
	}
}

// Capability is the kind a new key gets: KindMac with an access group,
// KindDev without the entitlement, ErrUnsupported with no Keychain.
func (s *Store) Capability() (Kind, error) {
	kind, _, err := s.capability()
	return kind, err
}

func (s *Store) capability() (Kind, string, error) {
	if s.kc == nil {
		return "", "", ErrUnsupported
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
// call. It takes no lock and never creates anything.
func (s *Store) Existing(dir string) ([]byte, error) {
	sc, err := ReadSidecar(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: encrypted database without %s", ErrKeyMissing, SidecarFile)
	}
	if err != nil {
		return nil, err
	}
	return s.keyFor(dir, sc)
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
		return nil, ErrNoEntitlement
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

// ForNew returns the key a new database in dir gets, creating it under the
// lock when the workspace has none. With no Keychain on this platform it
// returns nil, nil (plaintext) and writes nothing.
func (s *Store) ForNew(dir string) ([]byte, error) {
	if s.kc == nil {
		return nil, nil
	}
	unlock, err := s.lock(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	sc, err := ReadSidecar(dir)
	switch {
	case err == nil:
		key, kerr := s.keyFor(dir, sc)
		if kerr == nil {
			return key, nil
		}
		return s.replaceStale(dir, kerr)
	case errors.Is(err, fs.ErrNotExist):
		return s.recoverOrMint(dir)
	case errors.Is(err, ErrSidecarCorrupt):
		return s.replaceStale(dir, err)
	}
	return nil, err
}

// replaceStale handles a sidecar whose key failed with cause. Key loss or a
// damaged sidecar with no database in dir sets the sidecar (and a recovery
// file) aside and mints afresh; with a database it is ErrKeyMissing; any
// other cause is returned as is.
func (s *Store) replaceStale(dir string, cause error) ([]byte, error) {
	if !errors.Is(cause, ErrKeyMissing) && !errors.Is(cause, ErrSidecarCorrupt) {
		return nil, cause
	}
	present, err := databasePresent(dir)
	if err != nil {
		return nil, err
	}
	if present {
		if errors.Is(cause, ErrKeyMissing) {
			return nil, cause
		}
		return nil, fmt.Errorf("%w: %w", ErrKeyMissing, cause)
	}
	stamp := s.now().UTC().Format(SetAsideStampLayout)
	if err := os.Rename(filepath.Join(dir, SidecarFile), filepath.Join(dir, SidecarFile+".stale-"+stamp)); err != nil {
		return nil, fmt.Errorf("dbkey: set aside %s: %w", SidecarFile, err)
	}
	// The recovery file and a dev key file go with it: a set-aside sidecar
	// may come back, and the re-mint would overwrite dbkey.dev.
	for _, name := range []string{RecoveryFile, DevKeyFile} {
		err := os.Rename(filepath.Join(dir, name), filepath.Join(dir, name+".stale-"+stamp))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("dbkey: set aside %s: %w", name, err)
		}
	}
	if err := syncDir(dir); err != nil {
		return nil, err
	}
	return s.recoverOrMint(dir)
}

// recoverOrMint runs with the lock held and no sidecar: it promotes a pending
// key that loads, clears a pending key that is gone when no encrypted file
// needs it, and otherwise mints.
func (s *Store) recoverOrMint(dir string) ([]byte, error) {
	pendingPath := filepath.Join(dir, PendingFile)
	p, err := readSidecarFile(pendingPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// No sidecar and no pending key beside an encrypted watchtower.db:
		// its key is lost, and a new key would never open it.
		state, cerr := dbfile.Classify(filepath.Join(dir, mainDatabaseFile))
		if cerr != nil {
			return nil, cerr
		}
		if state == dbfile.Encrypted {
			return nil, fmt.Errorf("%w: %s is encrypted and %s has no key for it",
				ErrKeyMissing, mainDatabaseFile, SidecarFile)
		}
		return s.mintAndCommit(dir)
	case errors.Is(err, ErrSidecarCorrupt):
		// A torn pending file: written before any Keychain item, so
		// nothing stands behind it.
		if err := s.dropPending(dir, nil); err != nil {
			return nil, err
		}
		return s.mintAndCommit(dir)
	case err != nil:
		return nil, err
	}

	key, err := s.load(dir, p)
	switch {
	case err == nil:
		pending := &Pending{store: s, dir: dir, sc: p, key: key}
		if err := pending.Commit(); err != nil {
			clear(key)
			return nil, err
		}
		return key, nil
	case errors.Is(err, ErrKeyMissing):
		if err := s.dropPending(dir, &p); err != nil {
			return nil, err
		}
		return s.mintAndCommit(dir)
	}
	return nil, err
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
	if sc != nil && sc.Kind == KindMac {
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

func (s *Store) mintAndCommit(dir string) ([]byte, error) {
	p, err := s.mintLocked(dir)
	if err != nil {
		return nil, err
	}
	if err := p.Commit(); err != nil {
		clear(p.key)
		return nil, err
	}
	return p.key, nil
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
func (p *Pending) Commit() error {
	if err := os.Rename(filepath.Join(p.dir, PendingFile), filepath.Join(p.dir, SidecarFile)); err != nil {
		return fmt.Errorf("dbkey: commit %s: %w", PendingFile, err)
	}
	if err := syncDir(p.dir); err != nil {
		return err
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
// at any step leaves a pending file that recoverOrMint resolves.
func (s *Store) mintLocked(dir string) (*Pending, error) {
	switch _, err := os.Stat(filepath.Join(dir, SidecarFile)); {
	case err == nil:
		return nil, fmt.Errorf("dbkey: %s: %w", SidecarFile, fs.ErrExist)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("dbkey: stat %s: %w", SidecarFile, err)
	}
	kind, group, err := s.capability()
	if err != nil {
		return nil, err
	}
	var id [16]byte
	if _, err := io.ReadFull(s.rand, id[:]); err != nil {
		return nil, fmt.Errorf("dbkey: random key id: %w", err)
	}
	sc := Sidecar{Format: SidecarFormat, KeyID: hex.EncodeToString(id[:]), Kind: kind,
		CreatedAt: s.now().UTC().Format(time.RFC3339)}
	data, err := json.Marshal(sc)
	if err != nil {
		return nil, fmt.Errorf("dbkey: encode sidecar: %w", err)
	}
	if err := writeNewFile(filepath.Join(dir, PendingFile), data); err != nil {
		return nil, err
	}

	tag := SETagPrefix + sc.KeyID
	if kind == KindMac {
		if err := s.kc.CreateSEKey(group, tag); err != nil {
			return nil, err
		}
	}
	key := make([]byte, KeyLen)
	if _, err := io.ReadFull(s.rand, key); err != nil {
		return nil, fmt.Errorf("dbkey: random key: %w", err)
	}
	if kind == KindMac {
		err = s.wrapAndStore(group, tag, sc.KeyID, key)
	} else {
		err = writeDevKey(dir, key)
	}
	if err != nil {
		clear(key)
		return nil, err
	}
	return &Pending{store: s, dir: dir, sc: sc, key: key}, nil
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
		_, _, cerr := s.capability()
		st.Keychain = keychainState(cerr)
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

// databasePresent: any database file in dir that is not absent.
func databasePresent(dir string) (bool, error) {
	for _, main := range mainDatabaseFiles {
		for _, name := range []string{main, main + "-wal"} {
			state, err := dbfile.Classify(filepath.Join(dir, name))
			if err != nil {
				return false, err
			}
			if state != dbfile.Absent {
				return true, nil
			}
		}
	}
	return false, nil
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
