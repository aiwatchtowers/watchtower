package peer

import (
	"errors"
	"fmt"

	"watchtower/internal/hub/secure"
)

// Open errors. A record that cannot be opened is exactly one of these.
var (
	// ErrUnknownEpoch: the record names an epoch the ring does not hold, or
	// the ring's key of that epoch has another id (a key of another link).
	ErrUnknownEpoch = errors.New("peer: record sealed under an epoch not in the key ring")
	// ErrTampered: the epoch's key does not open the record under this name —
	// renamed on the relay, or a header or ciphertext bit changed.
	ErrTampered = errors.New("peer: record does not open under its name")
	// ErrMalformed: not a peer record of a known format.
	ErrMalformed = errors.New("peer: malformed record")
)

// KeyRing gives the workspace key of an epoch (KeyStore in production).
type KeyRing interface {
	Key(epoch uint32) (WorkspaceKey, bool)
}

// Seal seals plain under k for the zone-free record name; the name is bound
// as AAD and the epoch and key id go in the clear header (secure.SealPeer
// documents the construction). Each call draws a fresh nonce.
func Seal(k WorkspaceKey, name string, plain []byte) ([]byte, error) {
	id, err := k.keyID()
	if err != nil {
		return nil, fmt.Errorf("peer: workspace key of epoch %d has a malformed id", k.Epoch)
	}
	out, err := secure.SealPeer(k.Secret[:], id, k.Epoch, name, plain, nil)
	if err != nil {
		return nil, fmt.Errorf("peer: sealing a record under epoch %d: %w", k.Epoch, err)
	}
	return out, nil
}

// SealRecord is Seal returning the sealed secure.Record a transport saves
// into zone (a peer zone), wire name = name.
func SealRecord(k WorkspaceKey, zone, name string, plain []byte) (secure.Record, error) {
	id, err := k.keyID()
	if err != nil {
		return secure.Record{}, fmt.Errorf("peer: workspace key of epoch %d has a malformed id", k.Epoch)
	}
	r, err := secure.SealPeerRecord(zone, name, k.Secret[:], id, k.Epoch, plain)
	if err != nil {
		return secure.Record{}, fmt.Errorf("peer: sealing a record under epoch %d: %w", k.Epoch, err)
	}
	return r, nil
}

// SealedEpoch is the epoch a sealed record names, read without opening it
// (a long-lived record still on an old epoch keeps that epoch in the ring).
func SealedEpoch(sealed []byte) (uint32, error) {
	h, err := secure.ParsePeerHeader(sealed)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	return h.Epoch, nil
}

// Open opens a record read from the peer zone under its zone-free name with
// the ring's key of the epoch its header names.
func Open(keys KeyRing, name string, sealed []byte) ([]byte, error) {
	h, err := secure.ParsePeerHeader(sealed)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	k, ok := keys.Key(h.Epoch)
	if !ok {
		return nil, fmt.Errorf("%w: epoch %d", ErrUnknownEpoch, h.Epoch)
	}
	if id, err := k.keyID(); err != nil || id != h.KeyID {
		return nil, fmt.Errorf("%w: epoch %d is held under another key id", ErrUnknownEpoch, h.Epoch)
	}
	plain, err := secure.OpenPeer(k.Secret[:], name, sealed)
	switch {
	case errors.Is(err, secure.ErrAuthenticationFailed):
		return nil, fmt.Errorf("%w (epoch %d)", ErrTampered, h.Epoch)
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	return plain, nil
}
