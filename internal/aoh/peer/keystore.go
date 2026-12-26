package peer

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/fsutil"
)

// KeyRingFileName is the workspace key ring's file in the hub dir
// (<data root>/.hub, hub.DefaultDir); keyRingLockName serialises its writers.
// The ring never goes into a database.
const (
	KeyRingFileName = "aoh-keys.json"
	keyRingLockName = "aoh-keys.lock"
	ringFormat      = 1
	// maxRingFileBytes bounds what Load reads: a ring of maxEpochs keys is
	// far below it.
	maxRingFileBytes = 1 << 20
	maxEpochs        = 4096
	// maxRotatedFor bounds rotated_for: RotateFor refuses past it, and
	// ForgetRotated prunes the requests gone from the zone.
	maxRotatedFor = 1024
)

var (
	// ErrInsecureMode: the ring file is a symlink, not a regular file, or
	// has any group or other permission bit. It is refused, never read or
	// repaired: a looser mode means someone else may have read the keys, which
	// a chmod cannot undo (the owner removes the file and relinks).
	ErrInsecureMode = errors.New("peer: workspace key ring file permissions are looser than 0600")
	// ErrCorrupt: the ring file does not parse as a ring. It never names a
	// byte of the file.
	ErrCorrupt = errors.New("peer: workspace key ring file is malformed")
	// ErrEpochConflict: Add met another key under an epoch the ring holds.
	ErrEpochConflict = errors.New("peer: the key ring holds another key under this epoch")
	// ErrDropCurrent: Drop was asked for the current epoch.
	ErrDropCurrent = errors.New("peer: the current epoch cannot leave the key ring")
	// ErrNotDurable: the new ring file is in place but the hub dir did not
	// sync, so a power loss may still roll the rename back. The caller must
	// not act on the change yet (no keybox for a new epoch) and retries the
	// same call; see Rotate.
	ErrNotDurable = errors.New("peer: key ring written, durability not confirmed")
)

// EpochInfo is one epoch the ring holds: when a later epoch replaced it as
// current (zero for the current one). The 30-day retention rule (§6.5)
// counts from SupersededAt.
type EpochInfo struct {
	Epoch        uint32
	SupersededAt time.Time
}

// KeyStore is the workspace key ring on disk: one 0600 JSON file in the hub
// dir, written atomically (temp file, fsync, rename, dir fsync). Its writers
// — the primary creating and rotating epochs, the AOH adding the epochs its
// keyboxes bring — are serialised in-process by a mutex and across processes
// by an flock on keyRingLockName; every write reloads the file under the
// lock first, so two processes on one host never lose each other's epochs.
// Reads (Key, Current, Epochs) stat the file and reload it when it changed
// (inode, size, mtime, mode or ctime), so another process's Rotate, Add,
// Drop or wipe, and a chmod repair, are seen without a restart; a reload
// that fails keeps the ring last read, and the next write surfaces the
// error. It is a KeyRing.
type KeyStore struct {
	dir, path string

	mu   sync.Mutex
	ring map[uint32]ringEntry
	// rotated is the file's rotated_for list (RotateFor): the requests the
	// primary rotated for, so a restart does not rotate for them again.
	rotated []string
	// stamp is the file this store holds: written by it, or loaded from
	// another writer after the dir was synced. When bad, badStamp is a file
	// that is corrupt or insecure, so reads do not re-read and re-log it
	// until it changes; an operational read error is never memoised.
	stamp, badStamp fileStamp
	bad             bool
	// warnedAt is the file the last refresh warning was about (warned set),
	// so a failure that repeats on every read is logged once per file.
	warnedAt fileStamp
	warned   bool
	// unconfirmed: this store's last write placed the file but its dir sync
	// failed (ErrNotDurable); the next update rewrites and syncs even when
	// it has nothing to change.
	unconfirmed bool
	// rotating is the epoch the running update's Rotate made or confirms (0
	// in any other update); pendingRotation is that epoch when its write
	// ended in ErrNotDurable, and 0 after any other outcome of a write.
	rotating, pendingRotation uint32

	now      func() time.Time
	rename   func(oldpath, newpath string) error
	remove   func(path string) error
	openRing func(path string) (*os.File, error)
	lstat    func(path string) (fs.FileInfo, error)
	syncDir  func(dir string) error
	readDir  func(dir string) ([]fs.DirEntry, error)
}

// fileStamp tells whether the ring file changed since it was read: every
// write renames a new inode into place, and a chmod or chown (a repaired
// mode) moves mode and ctime.
type fileStamp struct {
	exists bool
	ino    uint64
	size   int64
	mtime  time.Time
	mode   fs.FileMode
	ctime  int64 // ns
}

func stampOf(fi fs.FileInfo) fileStamp {
	st := fileStamp{exists: true, size: fi.Size(), mtime: fi.ModTime(), mode: fi.Mode()}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		st.ino = sys.Ino
		st.ctime = ctimeNs(sys)
	}
	return st
}

// FileStamp is the change stamp the key ring is re-read on (inode, size,
// mtime, mode, ctime) as a string, for another reader of the hub dir's
// files to tell a change by the same rule (the daemon's lease gate).
func FileStamp(fi fs.FileInfo) string {
	st := stampOf(fi)
	return fmt.Sprintf("%d:%d:%d:%v:%d", st.ino, st.size, st.mtime.UnixNano(), st.mode, st.ctime)
}

type ringEntry struct {
	key          WorkspaceKey
	supersededAt time.Time
}

// OpenKeyStore loads the ring from hubDir (the hub's dir, hub.DefaultDir in
// production). A missing file is an empty ring; nothing is written until
// the first Rotate or Add. A crash's leftover temp files (each holds every
// secret of the ring it was writing) are removed when no writer holds the
// lock (a failure there is logged; the next update retries it and fails on
// it); every update removes them too. The hub dir is synced before a file
// found on disk is used, since its last writer's rename may not be durable
// yet; a failed sync is ErrNotDurable.
func OpenKeyStore(hubDir string) (*KeyStore, error) {
	return openKeyStore(hubDir)
}

// openKeyStore is OpenKeyStore with test hooks applied before the first
// read.
func openKeyStore(hubDir string, hooks ...func(*KeyStore)) (*KeyStore, error) {
	s := &KeyStore{
		dir:      hubDir,
		path:     filepath.Join(hubDir, KeyRingFileName),
		now:      time.Now,
		rename:   os.Rename,
		remove:   os.Remove,
		openRing: openRing,
		lstat:    os.Lstat,
		syncDir:  syncDir,
		readDir:  os.ReadDir,
	}
	for _, h := range hooks {
		h(s)
	}
	if err := s.sweepOnOpen(); err != nil {
		log.Printf("aoh peer: leftover key ring temp files not swept: %v", err)
	}
	ring, rotated, stamp, err := s.load()
	if err != nil {
		return nil, err
	}
	if stamp.exists {
		if err := s.syncDir(hubDir); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotDurable, err)
		}
	}
	s.ring, s.rotated, s.stamp = ring, rotated, stamp
	return s, nil
}

// Key is the ring's key of epoch.
func (s *KeyStore) Key(epoch uint32) (WorkspaceKey, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	e, ok := s.ring[epoch]
	return e.key, ok
}

// Current is the highest epoch's key: the one new records are sealed under.
func (s *KeyStore) Current() (WorkspaceKey, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	return current(s.ring)
}

// Epochs lists the ring's epochs, oldest first.
func (s *KeyStore) Epochs() []EpochInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	out := make([]EpochInfo, 0, len(s.ring))
	for _, e := range s.ring {
		out = append(out, EpochInfo{Epoch: e.key.Epoch, SupersededAt: e.supersededAt})
	}
	slices.SortFunc(out, func(a, b EpochInfo) int { return cmpEpoch(a.Epoch, b.Epoch) })
	return out
}

// sweepOnOpen removes leftover temp files when no writer holds the lock.
func (s *KeyStore) sweepOnOpen() error {
	entries, err := s.readDir(s.dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	}
	if !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return isTemp(e.Name()) }) {
		return nil
	}
	unlock, ok, err := fsutil.TryLockFile(filepath.Join(s.dir, keyRingLockName))
	if err != nil || !ok {
		return err
	}
	defer unlock()
	return s.sweepTemps()
}

// refresh reloads the ring when the file changed since this store read or
// wrote it (another process wrote it), syncing the hub dir first so the
// store never seals under an epoch a power loss could still roll back. A
// corrupt or insecure file is skipped until it changes; an operational
// error (a failed stat, open or read) is retried on every read. Failures
// are logged once per file stamp; a failed sync leaves the ring as it was.
// Called with mu held.
func (s *KeyStore) refresh() {
	var st fileStamp
	fi, err := s.lstat(s.path)
	switch {
	case err == nil:
		st = stampOf(fi)
		if s.warned && s.warnedAt == (fileStamp{}) {
			s.warned = false // the stat failure is over; a new one logs again
		}
	case !errors.Is(err, fs.ErrNotExist):
		s.warnOnce(fileStamp{}, "aoh peer: key ring not re-read: %v", err)
		return
	}
	if st == s.stamp || (s.bad && st == s.badStamp) {
		return
	}
	ring, rotated, stamp, err := s.load()
	if err != nil {
		if errors.Is(err, ErrCorrupt) || errors.Is(err, ErrInsecureMode) {
			s.bad, s.badStamp = true, st
		}
		s.warnOnce(st, "aoh peer: key ring not re-read: %v", err)
		return
	}
	if stamp.exists {
		if err := s.syncDir(s.dir); err != nil {
			s.warnOnce(stamp, "aoh peer: key ring not re-read, hub dir not synced: %v", err)
			return
		}
	}
	// A missing file (a wipe) adopts the empty ring: the keys stop serving.
	s.ring, s.rotated, s.stamp = ring, rotated, stamp
	s.bad, s.warned = false, false
}

// warnOnce logs a refresh failure once per file stamp. Called with mu held.
func (s *KeyStore) warnOnce(st fileStamp, format string, args ...any) {
	if s.warned && s.warnedAt == st {
		return
	}
	s.warned, s.warnedAt = true, st
	log.Printf(format, args...)
}

// Rotate is the primary's: it creates epoch 1 on an empty ring, otherwise
// the epoch after the current one, and makes it current.
//
// Retry after ErrNotDurable: the new epoch is in the file but may still be
// rolled back by a power loss, so the caller publishes no keybox for it and
// calls Rotate again on the same store. While that epoch is still the
// ring's current one, the retry does not mint the next epoch: it rewrites
// and syncs the ring and returns the epoch it made. Only Rotate's own
// ErrNotDurable arms this: after an Add or Drop that ended so, after a
// retry whose write failed otherwise, or after Confirm, Rotate mints. If
// another writer moved the ring on meanwhile, the retry mints as usual. A
// store opened after a restart has no such memory and mints the next
// epoch: the unconfirmed one never got a keybox, so nothing was sealed
// under it, and it leaves the ring by the usual 30-day rule.
func (s *KeyStore) Rotate(ctx context.Context) (WorkspaceKey, error) {
	var made WorkspaceKey
	err := s.update(ctx, func(ring map[uint32]ringEntry) error {
		if cur, ok := current(ring); ok && s.pendingRotation != 0 && s.pendingRotation == cur.Epoch {
			made = cur
			s.rotating = cur.Epoch
			return errNoChange // s.unconfirmed is set, so update rewrites to confirm
		}
		if len(ring) >= maxEpochs {
			return fmt.Errorf("peer: key ring holds %d epochs, the most it keeps", len(ring))
		}
		cur, ok := current(ring)
		if !ok {
			made = NewWorkspaceKey()
		} else {
			if cur.Epoch == ^uint32(0) {
				return errors.New("peer: workspace key epochs exhausted")
			}
			made = cur.next()
		}
		add(ring, made, s.now())
		s.rotating = made.Epoch
		return nil
	})
	if err != nil {
		return WorkspaceKey{}, err
	}
	log.Printf("aoh peer: workspace key rotated to epoch %d (%d epochs held)", made.Epoch, s.heldCount())
	return made, nil
}

// RotateFor is the primary's rotation on requests (§6.5: a rotate/<phone>
// record, a purge/<tag>/<host> record, a hub key epoch): names not yet in
// rotated_for mint the next epoch and join the list in the same write, so
// a restart never rotates twice for one request and a crash before the
// write rotates on the next call. Names all in the list already: no
// rotation, rotated false. An empty ring is refused (the link creates
// epoch 1). After ErrNotDurable the names are in the file: the retry
// finds them there and does not mint again; the epoch it made stays
// current, and the caller's keyboxes for it follow on the next tick.
func (s *KeyStore) RotateFor(ctx context.Context, names []string) (made WorkspaceKey, rotated bool, err error) {
	var fresh []string
	err = s.updateAll(ctx, func(ring map[uint32]ringEntry, done *[]string) error {
		fresh = fresh[:0]
		for _, n := range names {
			if !slices.Contains(*done, n) && !slices.Contains(fresh, n) {
				fresh = append(fresh, n)
			}
		}
		if len(fresh) == 0 {
			return errNoChange
		}
		if len(*done)+len(fresh) > maxRotatedFor {
			return fmt.Errorf("peer: key ring records %d rotation requests, the most it keeps", len(*done))
		}
		cur, ok := current(ring)
		switch {
		case !ok:
			return errors.New("peer: no workspace key to rotate from")
		case len(ring) >= maxEpochs:
			return fmt.Errorf("peer: key ring holds %d epochs, the most it keeps", len(ring))
		case cur.Epoch == ^uint32(0):
			return errors.New("peer: workspace key epochs exhausted")
		}
		made = cur.next()
		add(ring, made, s.now())
		*done = append(*done, fresh...)
		rotated = true
		return nil
	})
	if err != nil && !errors.Is(err, ErrNotDurable) {
		return WorkspaceKey{}, false, err
	}
	if rotated {
		log.Printf("aoh peer: workspace key rotated to epoch %d on %d request(s) (%d epochs held)", made.Epoch, len(fresh), s.heldCount())
	}
	return made, rotated, err
}

// Confirm makes the ring durable after an update of this store ended in
// ErrNotDurable (an Add, a Drop, a rotation): it rewrites the file and
// syncs the dir. While the store stays unconfirmed (the sync, the write or
// the lock failed) it answers an error wrapping ErrNotDurable, whatever
// went wrong. A confirmed store returns at once: a file another process
// wrote is synced when this store reads it (refresh). A caller that seals
// under the current key calls it first: a retried Add finds its key held
// and is never made, so without Confirm the unconfirmed epoch would be
// sealed under. Confirm disarms Rotate's retry: a confirmed Rotate epoch is
// done, and a later Rotate mints the next one.
func (s *KeyStore) Confirm(ctx context.Context) error {
	s.mu.Lock()
	unconfirmed := s.unconfirmed
	s.mu.Unlock()
	if !unconfirmed {
		return nil
	}
	err := s.update(ctx, func(map[uint32]ringEntry) error { return errNoChange })
	s.mu.Lock()
	unconfirmed = s.unconfirmed
	s.mu.Unlock()
	if err != nil && unconfirmed && !errors.Is(err, ErrNotDurable) {
		return fmt.Errorf("%w: %w", ErrNotDurable, err)
	}
	return err
}

// RotatedFor is the rotated_for list: the requests RotateFor rotated for.
func (s *KeyStore) RotatedFor() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refresh()
	return slices.Clone(s.rotated)
}

// NoteRotated adds names to rotated_for without a rotation: requests that
// need none (the first hub key epoch the primary sees, which the link's
// epoch already covers). Names in the list already: no write.
func (s *KeyStore) NoteRotated(ctx context.Context, names []string) error {
	return s.updateAll(ctx, func(_ map[uint32]ringEntry, done *[]string) error {
		n := len(*done)
		for _, name := range names {
			if !slices.Contains(*done, name) {
				*done = append(*done, name)
			}
		}
		switch {
		case len(*done) == n:
			return errNoChange
		case len(*done) > maxRotatedFor:
			return fmt.Errorf("peer: key ring records %d rotation requests, the most it keeps", n)
		}
		return nil
	})
}

// ForgetRotated removes from rotated_for every request keep refuses (one
// gone from the zone, so it cannot ask again). Nothing to remove: no write.
func (s *KeyStore) ForgetRotated(ctx context.Context, keep func(name string) bool) error {
	return s.updateAll(ctx, func(_ map[uint32]ringEntry, done *[]string) error {
		kept := slices.DeleteFunc(slices.Clone(*done), func(n string) bool { return !keep(n) })
		if len(kept) == len(*done) {
			return errNoChange
		}
		*done = kept
		return nil
	})
}

// Add is the AOH's (and a phone-pairing host's) on opening a keybox: it
// stores k; the highest epoch held is current. The same key again is a
// no-op (the id compared as parsed, not as spelled); another key under a
// held epoch is ErrEpochConflict. After ErrNotDurable the caller retries
// Add; the retry confirms the key already placed.
func (s *KeyStore) Add(ctx context.Context, k WorkspaceKey) error {
	if err := k.validate(); err != nil {
		return err
	}
	added := false
	err := s.update(ctx, func(ring map[uint32]ringEntry) error {
		if held, ok := ring[k.Epoch]; ok {
			if !sameKey(held.key, k) {
				return fmt.Errorf("%w: epoch %d", ErrEpochConflict, k.Epoch)
			}
			return errNoChange
		}
		if len(ring) >= maxEpochs {
			return fmt.Errorf("peer: key ring holds %d epochs, the most it keeps", len(ring))
		}
		add(ring, k, s.now())
		added = true
		return nil
	})
	if err != nil {
		return err
	}
	if added {
		log.Printf("aoh peer: workspace key epoch %d added (%d epochs held)", k.Epoch, s.heldCount())
	}
	return nil
}

// Drop removes epoch from the ring (an absent epoch is a no-op). The current
// epoch is refused with ErrDropCurrent. When an epoch may leave (§6.5: 30
// days past current and no long-lived record names it) is the caller's rule.
func (s *KeyStore) Drop(ctx context.Context, epoch uint32) error {
	dropped := false
	err := s.update(ctx, func(ring map[uint32]ringEntry) error {
		if _, ok := ring[epoch]; !ok {
			return errNoChange
		}
		if cur, _ := current(ring); cur.Epoch == epoch {
			return fmt.Errorf("%w: epoch %d", ErrDropCurrent, epoch)
		}
		delete(ring, epoch)
		dropped = true
		return nil
	})
	if err != nil {
		return err
	}
	if dropped {
		log.Printf("aoh peer: workspace key epoch %d dropped (%d epochs held)", epoch, s.heldCount())
	}
	return nil
}

// errNoChange ends an update that has nothing to write.
var errNoChange = errors.New("peer: no change")

// heldCount is the number of epochs this store holds in memory.
func (s *KeyStore) heldCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.ring)
}

// update runs change on the ring as on disk, under the in-process mutex and
// the cross-process flock, writes the result and only then adopts it in
// memory: a failed write leaves the file and this store's ring as they were.
// A write that placed the file but could not sync the dir (ErrNotDurable)
// is adopted, since the file holds it, and marks the store unconfirmed: the
// next update rewrites and syncs even when change has nothing to do. When
// change has nothing to do with a file another writer placed, the dir is
// synced before the update reports success (an Add finding its key present
// must not report a key a power loss could roll back).
func (s *KeyStore) update(ctx context.Context, change func(map[uint32]ringEntry) error) error {
	return s.updateAll(ctx, func(ring map[uint32]ringEntry, _ *[]string) error { return change(ring) })
}

// updateAll is update with the rotated_for list too: change may edit it in
// place, and it is written and adopted with the ring.
func (s *KeyStore) updateAll(ctx context.Context, change func(map[uint32]ringEntry, *[]string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := privateDir(s.dir); err != nil {
		return err
	}
	unlock, err := fsutil.LockFile(ctx, filepath.Join(s.dir, keyRingLockName))
	if err != nil {
		return fmt.Errorf("peer: locking the key ring: %w", err)
	}
	defer unlock()
	if err := s.sweepTemps(); err != nil { // no writer is mid-write while we hold the lock
		return fmt.Errorf("peer: sweeping leftover key ring temp files: %w", err)
	}
	ring, rotated, stamp, err := s.load()
	if err != nil {
		return err
	}
	s.rotating = 0
	switch err := change(ring, &rotated); {
	case errors.Is(err, errNoChange) && !s.unconfirmed:
		if stamp != s.stamp && stamp.exists {
			if err := s.syncDir(s.dir); err != nil {
				return fmt.Errorf("%w: %w", ErrNotDurable, err)
			}
		}
		s.ring, s.rotated, s.stamp, s.bad = ring, rotated, stamp, false
		return nil
	case err != nil && !errors.Is(err, errNoChange):
		return err
	}
	stamp, err = s.write(ring, rotated)
	switch {
	case errors.Is(err, ErrNotDurable):
		s.ring, s.rotated, s.stamp, s.unconfirmed = ring, rotated, stamp, true
		s.pendingRotation = s.rotating
		return err
	case err != nil:
		s.pendingRotation = 0
		return err
	}
	s.ring, s.rotated, s.stamp, s.unconfirmed, s.pendingRotation = ring, rotated, stamp, false, 0
	return nil
}

// tempPrefix and tempSuffix name write's temp files.
const (
	tempPrefix = ".aoh-keys-"
	tempSuffix = ".tmp"
)

func isTemp(name string) bool {
	return strings.HasPrefix(name, tempPrefix) && strings.HasSuffix(name, tempSuffix)
}

// sweepTemps removes the temp files a crashed write left: each holds every
// secret of a ring, and nothing ever reads one. A failed listing is
// returned; a failed removal does not stop the others, and the first one is
// returned at the end. Called under the lock only.
func (s *KeyStore) sweepTemps() error {
	entries, err := s.readDir(s.dir)
	if err != nil {
		return err
	}
	var first error
	for _, e := range entries {
		if !isTemp(e.Name()) {
			continue
		}
		if err := s.remove(filepath.Join(s.dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = err
		}
	}
	return first
}

func current(ring map[uint32]ringEntry) (WorkspaceKey, bool) {
	var best WorkspaceKey
	found := false
	for epoch, e := range ring {
		if !found || epoch > best.Epoch {
			best, found = e.key, true
		}
	}
	return best, found
}

// add puts k in the ring; when it becomes current, the previous current
// epoch is marked superseded at now.
func add(ring map[uint32]ringEntry, k WorkspaceKey, now time.Time) {
	cur, ok := current(ring)
	ring[k.Epoch] = ringEntry{key: k}
	if !ok {
		return
	}
	if k.Epoch > cur.Epoch {
		e := ring[cur.Epoch]
		e.supersededAt = now
		ring[cur.Epoch] = e
	} else {
		ring[k.Epoch] = ringEntry{key: k, supersededAt: now} // an older epoch arrives late
	}
}

func cmpEpoch(a, b uint32) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// The file: {"format":1,"keys":[{"id":…,"epoch":…,"secret":<base64>,"superseded_at":…}]}.
type ringFile struct {
	Format     int           `json:"format"`
	Keys       []ringFileKey `json:"keys"`
	RotatedFor []string      `json:"rotated_for,omitempty"`
}

type ringFileKey struct {
	ID           string    `json:"id"`
	Epoch        uint32    `json:"epoch"`
	Secret       []byte    `json:"secret"`
	SupersededAt time.Time `json:"superseded_at,omitzero"`
}

// load reads the ring file: missing = empty ring; a symlink, anything but
// a regular file (checked on the open fd, which O_NONBLOCK keeps a FIFO from
// blocking on) or a loose mode is ErrInsecureMode; anything that is not a
// valid ring is ErrCorrupt.
func (s *KeyStore) load() (map[uint32]ringEntry, []string, fileStamp, error) {
	f, err := s.openRing(s.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return map[uint32]ringEntry{}, nil, fileStamp{}, nil
	case errors.Is(err, syscall.ELOOP):
		return nil, nil, fileStamp{}, ErrInsecureMode
	case err != nil:
		return nil, nil, fileStamp{}, fmt.Errorf("peer: opening the key ring: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, fileStamp{}, fmt.Errorf("peer: reading the key ring: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return nil, nil, fileStamp{}, ErrInsecureMode
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxRingFileBytes+1))
	defer clear(buf)
	if err != nil {
		return nil, nil, fileStamp{}, fmt.Errorf("peer: reading the key ring: %w", err)
	}
	if len(buf) > maxRingFileBytes {
		return nil, nil, fileStamp{}, fmt.Errorf("%w: over %d bytes", ErrCorrupt, maxRingFileBytes)
	}
	ring, rotated, err := decodeRing(buf)
	if err != nil {
		return nil, nil, fileStamp{}, err
	}
	return ring, rotated, stampOf(fi), nil
}

func decodeRing(buf []byte) (map[uint32]ringEntry, []string, error) {
	var rf ringFile
	dec := json.NewDecoder(bytes.NewReader(buf))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rf); err != nil {
		return nil, nil, ErrCorrupt // the decoder's text may quote the file
	}
	defer func() {
		for _, k := range rf.Keys {
			clear(k.Secret)
		}
	}()
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("%w: data after the ring", ErrCorrupt)
	}
	if rf.Format != ringFormat {
		return nil, nil, fmt.Errorf("%w: format %d", ErrCorrupt, rf.Format)
	}
	if len(rf.Keys) > maxEpochs {
		return nil, nil, fmt.Errorf("%w: %d epochs", ErrCorrupt, len(rf.Keys))
	}
	ring := make(map[uint32]ringEntry, len(rf.Keys))
	for i, fk := range rf.Keys {
		k := WorkspaceKey{ID: fk.ID, Epoch: fk.Epoch}
		if len(fk.Secret) != len(k.Secret) {
			return nil, nil, fmt.Errorf("%w: key %d", ErrCorrupt, i)
		}
		copy(k.Secret[:], fk.Secret)
		if k.validate() != nil {
			clear(k.Secret[:])
			return nil, nil, fmt.Errorf("%w: key %d", ErrCorrupt, i)
		}
		if _, dup := ring[fk.Epoch]; dup {
			return nil, nil, fmt.Errorf("%w: epoch %d twice", ErrCorrupt, fk.Epoch)
		}
		ring[fk.Epoch] = ringEntry{key: k, supersededAt: fk.SupersededAt}
	}
	if len(rf.RotatedFor) > maxRotatedFor {
		return nil, nil, fmt.Errorf("%w: %d rotation requests", ErrCorrupt, len(rf.RotatedFor))
	}
	return ring, rf.RotatedFor, nil
}

// write replaces the ring file atomically: a 0600 temp file in the hub dir,
// synced, renamed over the old one, then the dir synced. A crash at any
// point leaves the old file or the new one, never a mix; a leftover temp
// file is never read, and the next update or open removes it. A failed dir
// sync after the rename is ErrNotDurable (the file is in place, the stamp
// returned is the new file's).
func (s *KeyStore) write(ring map[uint32]ringEntry, rotated []string) (_ fileStamp, err error) {
	rf := ringFile{Format: ringFormat, Keys: make([]ringFileKey, 0, len(ring)), RotatedFor: rotated}
	for _, e := range ring {
		rf.Keys = append(rf.Keys, ringFileKey{ID: e.key.ID, Epoch: e.key.Epoch, Secret: bytes.Clone(e.key.Secret[:]), SupersededAt: e.supersededAt})
	}
	defer func() {
		for _, k := range rf.Keys {
			clear(k.Secret)
		}
	}()
	slices.SortFunc(rf.Keys, func(a, b ringFileKey) int { return cmpEpoch(a.Epoch, b.Epoch) })
	buf, err := json.Marshal(rf)
	if err != nil {
		return fileStamp{}, fmt.Errorf("peer: encoding the key ring: %w", err)
	}
	defer clear(buf)

	tmp, err := os.CreateTemp(s.dir, tempPrefix+"*"+tempSuffix)
	if err != nil {
		return fileStamp{}, fmt.Errorf("peer: creating the key ring file: %w", err)
	}
	placed := false
	defer func() {
		if !placed {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return fileStamp{}, fmt.Errorf("peer: securing the key ring file: %w", err)
	}
	if _, err := tmp.Write(buf); err != nil {
		return fileStamp{}, fmt.Errorf("peer: writing the key ring file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fileStamp{}, fmt.Errorf("peer: syncing the key ring file: %w", err)
	}
	fi, err := tmp.Stat()
	if err != nil {
		return fileStamp{}, fmt.Errorf("peer: reading the key ring file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fileStamp{}, fmt.Errorf("peer: closing the key ring file: %w", err)
	}
	if err := s.rename(tmp.Name(), s.path); err != nil {
		return fileStamp{}, fmt.Errorf("peer: placing the key ring file: %w", err)
	}
	placed = true
	// The rename moves ctime, so the stamp is read off the placed file (we
	// hold the lock: it is ours); the temp file's is the fallback.
	pfi, perr := s.lstat(s.path)
	stamp := placedStamp(stampOf(fi), pfi, perr)
	if err := s.syncDir(s.dir); err != nil {
		return stamp, fmt.Errorf("%w: %w", ErrNotDurable, err)
	}
	return stamp, nil
}

// placedStamp is the stamp write caches for the file it placed: the
// placed file's (the rename moved its ctime) when it is the same inode as
// the temp file; otherwise, or when the stat failed, the temp's, which
// matches nothing on disk, so the next read re-reads whatever an outside
// writer put there without the lock.
func placedStamp(tmp fileStamp, placed fs.FileInfo, err error) fileStamp {
	if err != nil {
		return tmp
	}
	if st := stampOf(placed); st.ino == tmp.ino {
		return st
	}
	return tmp
}

// openRing opens the ring file without following a symlink and without
// blocking on a FIFO.
func openRing(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// privateDir makes the hub dir 0700 (created, or tightened when looser), as
// the hub's identity store does.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("peer: creating the hub dir: %w", err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("peer: reading the hub dir: %w", err)
	}
	if !fi.IsDir() {
		return errors.New("peer: the hub dir is not a directory")
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("peer: tightening the hub dir: %w", err)
		}
	}
	return nil
}

// validate is what a workspace key must be to enter the ring, from Add or
// from the file: an epoch, a parseable id, a secret that is not all zero.
func (k WorkspaceKey) validate() error {
	if k.Epoch == 0 {
		return errors.New("peer: workspace key without an epoch")
	}
	if _, err := k.keyID(); err != nil {
		return fmt.Errorf("peer: workspace key of epoch %d has a malformed id", k.Epoch)
	}
	if k.Secret == ([32]byte{}) {
		return fmt.Errorf("peer: workspace key of epoch %d has an empty secret", k.Epoch)
	}
	return nil
}

// sameKey compares two valid keys by epoch, parsed id and secret.
func sameKey(a, b WorkspaceKey) bool {
	ida, erra := a.keyID()
	idb, errb := b.keyID()
	return a.Epoch == b.Epoch && erra == nil && errb == nil && ida == idb &&
		subtle.ConstantTimeCompare(a.Secret[:], b.Secret[:]) == 1
}
