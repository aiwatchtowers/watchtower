package link

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
)

// The removal record (spec §6.5 step 2, Task 35): removed/<aoh hub id>,
// written by the primary when the owner removes the always-on host. It is
// sealed under the workspace key like every peer record and, inside, signed
// with the primary's RelayAuth key, which the AOH pinned at link time
// (State.PrimaryRelayAuthKey): a record any other zone member could write
// (a phone reader cannot write; the AOH itself can) does not wipe the AOH.
//
// The AOH wipes itself only on a record that opens, whose signature checks
// against the pinned key and whose workspace link id and AOH id are its
// own (OpenRemoval); anything else is ignored and the AOH keeps waiting.

// RemovalName is the removal record's name for the AOH hubID.
func RemovalName(aohHubID string) string { return peer.RemovedPrefix + aohHubID }

// Removal is the removal record's signed content.
type Removal struct {
	WorkspaceLinkID string `json:"workspace_link_id"`
	AOH             string `json:"aoh"`
	// At is the relay time the primary removed the AOH at.
	At time.Time `json:"at"`
}

// removalWire is the record's plaintext: the content and its signature.
type removalWire struct {
	Removal
	Sig []byte `json:"sig"`
}

// removalContext separates the removal signature from every other use of
// the RelayAuth key.
const removalContext = "watchtower aoh removed v1\x00"

// ErrBadRemoval is a removal record that does not open, whose signature
// does not check against the pinned primary key, or that names another
// link or another host.
var ErrBadRemoval = errors.New("aoh/link: the removal record is not the primary's for this link")

// signedBytes is what the primary signs.
func (r Removal) signedBytes() []byte {
	b, _ := json.Marshal(Removal{WorkspaceLinkID: r.WorkspaceLinkID, AOH: r.AOH, At: r.At.UTC()})
	return append([]byte(removalContext), b...)
}

// Signer signs with the primary's RelayAuth key (the running hub's, or its
// identity file's with the hub stopped).
type Signer interface {
	SignRelayAuth(msg []byte) ([]byte, error)
}

// SealRemoval is st's removal record at relay time at, signed by s and
// sealed under k.
func SealRemoval(k peer.WorkspaceKey, st State, at time.Time, s Signer) (secure.Record, error) {
	r := Removal{WorkspaceLinkID: st.WorkspaceLinkID, AOH: st.AOH.HubID, At: at.UTC()}
	sig, err := s.SignRelayAuth(r.signedBytes())
	if err != nil {
		return secure.Record{}, fmt.Errorf("aoh/link: signing the removal record: %w", err)
	}
	if !ed25519.Verify(st.PrimaryRelayAuthKey, r.signedBytes(), sig) {
		// The hub's key is not the one the link pinned: the AOH would
		// ignore the record, so it is never written.
		return secure.Record{}, errors.New("aoh/link: this hub's relay key is not the one the link pinned")
	}
	plain, err := json.Marshal(removalWire{Removal: r, Sig: sig})
	if err != nil {
		return secure.Record{}, err
	}
	return peer.SealRecord(k, transport.PeerZone(st.WorkspaceLinkID), RemovalName(st.AOH.HubID), plain)
}

// OpenRemoval opens the envelope stored under removed/<st.AOH.HubID> and
// checks it is the primary's removal of this host from this link.
func OpenRemoval(keys peer.KeyRing, st State, env []byte) (Removal, error) {
	plain, err := peer.Open(keys, RemovalName(st.AOH.HubID), env)
	if err != nil {
		return Removal{}, fmt.Errorf("%w: %w", ErrBadRemoval, err)
	}
	var w removalWire
	if err := json.Unmarshal(plain, &w); err != nil {
		return Removal{}, ErrBadRemoval
	}
	switch {
	case len(st.PrimaryRelayAuthKey) != ed25519.PublicKeySize,
		!ed25519.Verify(st.PrimaryRelayAuthKey, w.signedBytes(), w.Sig),
		w.WorkspaceLinkID != st.WorkspaceLinkID,
		w.AOH != st.AOH.HubID:
		return Removal{}, ErrBadRemoval
	}
	return w.Removal, nil
}
