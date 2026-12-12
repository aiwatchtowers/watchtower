package dbkey

import (
	"io"
	"time"
)

// SetLockWait shortens how long the store waits for dbkey.lock.
func (s *Store) SetLockWait(d time.Duration) { s.lockWait = d }

// SetRand replaces the random source for key ids and keys.
func (s *Store) SetRand(r io.Reader) { s.rand = r }

// SetNow replaces the clock for created_at and set-aside stamps.
func (s *Store) SetNow(now func() time.Time) { s.now = now }
