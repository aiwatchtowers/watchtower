package hub

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"errors"
	"sync"

	"watchtower/internal/aoh/link"
	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/transport"
)

// AOHRelay hands the running hub's relay transport to the always-on hub's
// host runner (internal/aoh/host, Config.Relay), which runs in the same
// daemon process: the hub alone holds the relay connection, the runner
// borrows it for the peer zone. Set Options.AOHRelay; Run attaches its
// supervisor for as long as it runs.
//
// Writers: Run only (attach at its start, detach when it returns); Get
// reads under the same mutex, then the supervisor's hubMu for reading, as
// the control handlers do, so a hub stopping meanwhile is either fully
// there or gone.
//
// Failure paths: the hub off (Mobile sync off, a start that failed, the
// hub stopped or never attached) is (nil, false); so is a desktop host's
// hub with no relay origin. A transport the hub restarts is picked up at
// the next Get (the runner asks once per tick).
type AOHRelay struct {
	mu      sync.Mutex
	sup     *supervisor
	onPhone func()
	// stopped is the stopped hub's relay connection for an AOH removal
	// (Stopped, aoh_unlink.go); closed once the hub runs or Run returns.
	stopped transport.Transport
}

// OnPhonesChanged sets f, called (never under a hub lock, never blocking
// the hub: f must return at once) when a link-center change touched the
// linked phones — the runner's Kick, so the key keeper makes a new phone a
// reader, or takes an unlinked one's read away, without waiting a tick
// (Task 34). nil clears it.
func (r *AOHRelay) OnPhonesChanged(f func()) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onPhone = f
}

// phonesChanged runs the OnPhonesChanged callback.
func (r *AOHRelay) phonesChanged() {
	if r == nil {
		return
	}
	r.mu.Lock()
	f := r.onPhone
	r.mu.Unlock()
	if f != nil {
		f()
	}
}

// Members is the running hub for the always-on hub's key keeper
// (link.HubMembers, Task 34): a copy of its device signing and agreement
// keys (the keeper zeroes it), its linked phones, and its identity's
// current key epoch (0 while the keyring has none) — the schedule the
// primary rotates the workspace key on. ok false: the hub is off.
func (r *AOHRelay) Members() (link.Members, bool, error) {
	if r == nil {
		return link.Members{}, false, nil
	}
	r.mu.Lock()
	s := r.sup
	r.mu.Unlock()
	if s == nil {
		return link.Members{}, false, nil
	}
	s.hubMu.RLock()
	defer s.hubMu.RUnlock()
	if s.hub == nil {
		return link.Members{}, false, nil
	}
	return s.hub.aohMembers()
}

// aohMembers is AOHRelay.Members on the running hub.
func (h *hubRuntime) aohMembers() (link.Members, bool, error) {
	phones, err := linkedPhones(h)
	if err != nil {
		return link.Members{}, false, err
	}
	var epoch uint32
	if h.kr != nil {
		e, err := h.kr.CurrentEpoch()
		switch {
		case err == nil:
			epoch = e
		case !errors.Is(err, identity.ErrKeysUnavailable):
			return link.Members{}, false, err
		}
	}
	if len(h.id.Signing) != ed25519.PrivateKeySize || h.id.Agreement == nil {
		return link.Members{}, false, nil
	}
	raw := h.id.Agreement.Bytes()
	agree, err := ecdh.X25519().NewPrivateKey(raw)
	clear(raw) // Bytes is a copy; the key holds its own
	if err != nil {
		return link.Members{}, false, err
	}
	id := identity.Identity{Signing: bytes.Clone(h.id.Signing), Agreement: agree}
	return link.Members{Identity: id, Phones: phones, HubEpoch: epoch}, true, nil
}

// attach points r at the running supervisor (nil: Run returned).
func (r *AOHRelay) attach(s *supervisor) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sup = s
	if s == nil {
		r.dropStoppedLocked()
	}
}

// Get is the running hub's relay transport and whether the hub is admitted
// on the relay: not paused for want of a paying phone (needs_relay), not
// unvouched (not_vouched, vouch_revoked), and — on a relay that tells —
// in a paying phone's slot. t nil: the hub is off. Fail closed: anything
// not known to be admitted is not.
func (r *AOHRelay) Get() (t transport.Transport, admitted bool) {
	if r == nil {
		return nil, false
	}
	r.mu.Lock()
	s := r.sup
	r.mu.Unlock()
	if s == nil {
		return nil, false
	}
	s.hubMu.RLock()
	defer s.hubMu.RUnlock()
	if s.hub == nil {
		return nil, false
	}
	r.mu.Lock()
	r.dropStoppedLocked() // the hub's own connection serves again
	r.mu.Unlock()
	return s.hub.aohRelay()
}

// aohRelay is AOHRelay.Get on the running hub.
func (h *hubRuntime) aohRelay() (transport.Transport, bool) {
	t := h.relayT()
	if t == nil {
		return nil, false
	}
	if h.isPaused() || h.isUnvouched() {
		return t, false
	}
	if a, ok := t.(relayAdmission); ok && !a.Admitted() {
		return t, false
	}
	return t, true
}

// Name is the running hub's name (supervisor.hostName as the hub started
// with it) for the runner's report to the peer; "" while the hub
// is off.
func (r *AOHRelay) Name() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	s := r.sup
	r.mu.Unlock()
	if s == nil {
		return ""
	}
	s.hubMu.RLock()
	defer s.hubMu.RUnlock()
	if s.hub == nil {
		return ""
	}
	return s.hub.name
}
