package dpop

import "sync/atomic"

var host atomic.Pointer[Signer]

// SetHost makes s the signer of every Google config that names none: a
// linked always-on host sets it once at process start, so the cmd call
// sites that build a config field by field (sync, gmail, media mail) sign
// their refreshes too. nil clears it (tests).
func SetHost(s *Signer) { host.Store(s) }

// For is s, or the process's host signer when s is nil (nil on the Mac).
func For(s *Signer) *Signer {
	if s != nil {
		return s
	}
	return host.Load()
}
