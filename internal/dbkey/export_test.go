package dbkey

import (
	"io"
	"os"
	"time"
)

// SetLockWait shortens how long the store waits for dbkey.lock.
func (s *Store) SetLockWait(d time.Duration) { s.lockWait = d }

// SetRand replaces the random source for key ids and keys.
func (s *Store) SetRand(r io.Reader) { s.rand = r }

// SetNow replaces the clock for created_at and set-aside stamps.
func (s *Store) SetNow(now func() time.Time) { s.now = now }

// ReadDevKey is readDevKey.
var ReadDevKey = readDevKey

// SetReadBack replaces the read that checks a new dbkey.dev, until the
// returned restore.
func (s *Store) SetReadBack(fn func(dir string) ([]byte, error)) (restore func()) {
	s.readBack = fn
	return func() { s.readBack = readDevKey }
}

// UpdateFixtures reports whether -update was given.
func UpdateFixtures() bool { return *update }

// RecoveryAAD is recoveryAAD.
func RecoveryAAD(h RecoveryHeader) []byte { return recoveryAAD(h) }

// SetRename replaces the rename that puts dbkey.recovery (and dbkey.json on
// an unlock) in place, until the returned restore.
func SetRename(fn func(oldpath, newpath string) error) (restore func()) {
	renameFile = fn
	return func() { renameFile = os.Rename }
}

// realDeriveRecoveryKey is the real derivation, kept before any swap.
var realDeriveRecoveryKey = deriveRecoveryKey

// UseFastKDF makes the recovery derivation cheap (two iterations whatever
// the header says) until the returned restore. Seal and open stay
// consistent, so every rule but the iteration cost is still exercised.
func UseFastKDF() (restore func()) {
	prev := deriveRecoveryKey
	deriveRecoveryKey = func(phrase string, salt []byte, _ int) ([]byte, error) {
		return realDeriveRecoveryKey(phrase, salt, 2)
	}
	return func() { deriveRecoveryKey = prev }
}

// UseRealKDF puts the real derivation back until the returned restore.
func UseRealKDF() (restore func()) {
	prev := deriveRecoveryKey
	deriveRecoveryKey = realDeriveRecoveryKey
	return func() { deriveRecoveryKey = prev }
}
