package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"watchtower/internal/hub/identity"
	"watchtower/internal/hub/link"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
)

// Removing an always-on host (AOH Task 35, internal/aoh/link/unlink.go) asks
// three things of the hub, each working with the hub off too:
//
//   - SignRelayAuth: the primary signs its removal record with the hub's
//     relay key (pinned on the AOH at link time).
//   - Stopped: a relay connection of the stopped hub's own, so a removal
//     goes on while Mobile is off (the runner asks only while an unlink is
//     under way). Cached; dropped when the hub runs again (Get) or Run
//     returns.
//   - LeaveHub: the AOH's wipe turns its hub off as the owner's switch does
//     (ownerOff, unlinkForOff, retryOffWipe: phones unlinked or refused,
//     published records deleted, retried while off).
//
// Writers: the stopped transport is r.stopped under r.mu (the runner's
// goroutine opens it, Get and attach close it); the switch goes through
// setEnabled, as `hub disable` does.

// ErrNoRelay is returned when the hub has no relay to reach (a desktop host's hub with no
// relay origin, or no hub identity yet).
var ErrNoRelay = errors.New("hub: no relay connection for this hub")

// SignRelayAuth signs msg with the hub's relay key (link.Signer): the
// running hub's, else the stored identity's (never created here).
func (r *AOHRelay) SignRelayAuth(msg []byte) ([]byte, error) {
	s := r.supervisor()
	if s == nil {
		return nil, ErrNoRelay
	}
	s.hubMu.RLock()
	if h := s.hub; h != nil && len(h.id.RelayAuth) == ed25519.PrivateKeySize {
		sig := ed25519.Sign(h.id.RelayAuth, msg)
		s.hubMu.RUnlock()
		return sig, nil
	}
	s.hubMu.RUnlock()
	id, err := s.storedIdentity()
	if err != nil {
		return nil, err
	}
	defer id.Zero()
	return ed25519.Sign(id.RelayAuth, msg), nil
}

// Stopped is a relay connection of the hub while it is off, opened from the
// stored identity and kept for the next call; ErrNoRelay when there is none
// to open. While the hub runs, use Get.
func (r *AOHRelay) Stopped(ctx context.Context) (transport.Transport, error) {
	s := r.supervisor()
	if s == nil {
		return nil, ErrNoRelay
	}
	r.mu.Lock()
	if t := r.stopped; t != nil {
		r.mu.Unlock()
		return t, nil
	}
	r.mu.Unlock()
	if s.o.Desktop != nil && s.o.RelayOrigin == "" {
		return nil, ErrNoRelay
	}
	id, err := s.storedIdentity()
	if err != nil {
		return nil, err
	}
	defer id.Zero()
	// The kept connection signs with RelayAuth for as long as it lives (the
	// relay client holds the slice): it gets its own copy, which the
	// deferred Zero does not reach.
	tid := id
	tid.RelayAuth = bytes.Clone(id.RelayAuth)
	t, err := s.o.newTransport(ctx, tid, s.st, nil)
	if err != nil {
		clear(tid.RelayAuth)
		return nil, fmt.Errorf("hub: connecting the stopped hub to the relay: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sup != s || r.stopped != nil {
		// Run returned, or another call won: keep theirs.
		closeTransport(t)
		clear(tid.RelayAuth)
		if r.stopped == nil {
			return nil, ErrNoRelay
		}
		return r.stopped, nil
	}
	r.stopped = t
	return t, nil
}

// dropStoppedLocked closes the stopped connection, if any. r.mu held.
func (r *AOHRelay) dropStoppedLocked() {
	if r.stopped != nil {
		closeTransport(r.stopped)
		// Its own copy of RelayAuth is dropped, not zeroed: a caller may
		// still be signing a request with it (Close does not drain).
		r.stopped = nil
	}
}

// LeaveHub turns the hub in dir off as the owner's switch does and says
// whether it is done: no hub running, no phone linked or waiting. What the
// hub published goes on being deleted while it is off (retryOffWipe), not
// waited for here.
//
// With no hub attached (Mobile off when the removal was asked, or a daemon
// restarted after the switch was written "0", which hub.Resolve then
// refuses to start) it does the same on dir's sidecar itself
// (leaveStoppedHub), so the removal never waits for a hub that will not
// run.
func (r *AOHRelay) LeaveHub(dir string) (done bool, err error) {
	s := r.supervisor()
	if s == nil {
		return r.leaveStoppedHub(dir)
	}
	// Only a switch written "0" is an off (unlinkForOff); never written
	// counts as not off yet.
	if v, _, err := s.st.Meta(state.MetaEnabled); err != nil {
		return false, err
	} else if v != "0" {
		if a := s.setEnabled(false); !a.OK {
			return false, fmt.Errorf("hub: turning the hub off: %s", a.Error)
		}
		return false, nil
	}
	s.hubMu.RLock()
	running := s.hub != nil
	s.hubMu.RUnlock()
	if running {
		return false, nil
	}
	devices, err := s.st.Devices()
	if err != nil {
		return false, err
	}
	pending, err := link.NewCenter(link.Config{Store: s.st, Clock: s.o.Clock}).PendingLinks()
	if err != nil {
		return false, err
	}
	return len(devices) == 0 && len(pending) == 0, nil
}

// leaveStoppedHub is LeaveHub with no hub attached: on dir's sidecar the
// switch is written "0" and every linked phone is unlinked and every
// waiting one refused through `hub unlink`'s offline path, with the staged
// assets removed, as unlinkForOff does; done once none is left. No sidecar:
// no hub ever ran here, done. A phone that fails is reported and retried at
// the next tick. Without a hub no relay connection is open, so what the hub
// published stays until its zone goes (as after an offline `hub disable`).
//
// Writers of the sidecar meanwhile: r.mu is held throughout, so a hub Run
// of this process starting now attaches only after this returns, then
// finds the switch off and stays off (its own unlinkForOff finds nothing
// left). The sidecar's other writers (a CLI `hub enable`/`link`/`unlink`
// writing directly, a hub Run of another process) hold hub.lock, so it is
// taken here too, without waiting: held, this is not done and the next
// tick tries again, the sidecar untouched; taken, nobody writes between
// the switch written "0" and the phones counted. Once this answered done
// the caller stops asking: a later `hub enable` is the owner's own and
// stays (it needs a fresh pairing, every phone being unlinked).
func (r *AOHRelay) leaveStoppedHub(dir string) (bool, error) {
	if r == nil || dir == "" {
		return true, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sup != nil {
		return false, nil // a hub attached meanwhile: the next tick asks it
	}
	if _, err := os.Stat(filepath.Join(dir, state.FileName)); errors.Is(err, fs.ErrNotExist) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	lock, err := state.AcquireLock(dir)
	if errors.Is(err, state.ErrLocked) {
		return false, nil // another writer holds the sidecar: the next tick
	} else if err != nil {
		return false, err
	}
	defer func() { _ = lock.Release() }()
	st, err := state.Open(dir)
	if err != nil {
		return false, err
	}
	defer func() { _ = st.Close() }()
	if v, _, err := st.Meta(state.MetaEnabled); err != nil {
		return false, err
	} else if v != "0" {
		if err := st.SetMeta(state.MetaEnabled, "0"); err != nil {
			return false, fmt.Errorf("hub: turning the hub off: %w", err)
		}
	}
	if err := removeStagedAssets(dir, st); err != nil {
		return false, err
	}
	devices, err := st.Devices()
	if err != nil {
		return false, err
	}
	pending, err := link.NewCenter(link.Config{Store: st}).PendingLinks()
	if err != nil {
		return false, err
	}
	ids := make([]string, 0, len(devices)+len(pending))
	for _, d := range devices {
		ids = append(ids, d.ID)
	}
	for _, p := range pending {
		ids = append(ids, p.DeviceID)
	}
	var errs []error
	for _, id := range ids {
		if err := UnlinkOffline(dir, st, id, nil); err != nil && !errors.Is(err, state.ErrNoDevice) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return false, fmt.Errorf("hub: unlinking the phones: %w", err)
	}
	return true, nil
}

// supervisor is the attached supervisor (nil: none).
func (r *AOHRelay) supervisor() *supervisor {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sup
}

// storedIdentity loads the hub's identity without creating one: the
// desktop host's recorded store, else the hub dir's identity file.
func (s *supervisor) storedIdentity() (identity.Identity, error) {
	if d := s.o.Desktop; d != nil {
		store, err := d.store(s.st, s.o.Dir)
		if err != nil {
			return identity.Identity{}, err
		}
		return store.Load()
	}
	id, err := identity.FileStore{Path: filepath.Join(s.o.Dir, identity.FileName)}.Load()
	if errors.Is(err, identity.ErrNoIdentity) {
		return identity.Identity{}, ErrNoRelay
	}
	return id, err
}
