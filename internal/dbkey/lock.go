package dbkey

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// lockPoll is how often a waiter retries dbkey.lock.
const lockPoll = 20 * time.Millisecond

// heldHere counts, per workspace directory, the dbkey.lock holds this
// process has: a flock is per open file, so a second take in one process
// waits on the first.
var (
	heldMu   sync.Mutex
	heldHere = map[string]int{}
)

// lockHeldHere reports whether this process holds dir's dbkey.lock.
func lockHeldHere(dir string) bool {
	heldMu.Lock()
	defer heldMu.Unlock()
	return heldHere[cacheKey(dir)] > 0
}

// Lock takes dir's dbkey.lock, the lock a key's creation runs under, so a
// caller that moves the workspace's key files (Start fresh) never races a
// ForNew minting one. It waits as ForNew does; past the wait, ErrCreateBusy.
// The returned func releases it (a second call does nothing). It works on any store, a nil Keychain's too.
func (s *Store) Lock(dir string) (unlock func(), err error) { return s.lock(dir) }

// lock takes the exclusive flock on dir/dbkey.lock, retrying up to
// s.lockWait; past it, ErrCreateBusy. The returned func releases it.
func (s *Store) lock(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, LockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("dbkey: open %s: %w", LockFile, err)
	}
	deadline := time.Now().Add(s.lockWait)
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			held := cacheKey(dir)
			heldMu.Lock()
			heldHere[held]++
			heldMu.Unlock()
			// Once: a second unlock must not release another holder's count.
			var once sync.Once
			return func() {
				once.Do(func() {
					heldMu.Lock()
					if heldHere[held]--; heldHere[held] == 0 {
						delete(heldHere, held)
					}
					heldMu.Unlock()
					_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
					_ = f.Close()
				})
			}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			_ = f.Close()
			return nil, fmt.Errorf("dbkey: lock %s: %w", LockFile, err)
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("%w: %s held for %v", ErrCreateBusy, LockFile, s.lockWait)
		}
		time.Sleep(lockPoll)
	}
}
