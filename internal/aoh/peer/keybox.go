package peer

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"watchtower/internal/hub/secure"
)

// ErrBadKeybox is a keybox that opened but does not carry a workspace key
// of the epoch its name and header give. It never repeats the record.
var ErrBadKeybox = errors.New("peer: a malformed keybox")

// keyPayload is a workspace key inside a keybox (spec §6.5): the JSON the
// phones decode too (Kit KeyboxReader).
type keyPayload struct {
	ID     string `json:"id"`
	Epoch  uint32 `json:"epoch"`
	Secret []byte `json:"secret"`
}

// EncodeKeyPayload is k as a keybox payload. The caller clears it.
func EncodeKeyPayload(k WorkspaceKey) ([]byte, error) {
	return json.Marshal(keyPayload{ID: k.ID, Epoch: k.Epoch, Secret: k.Secret[:]})
}

// DecodeKeyPayload reads a keybox payload; ErrBadKeybox when it is not a
// valid workspace key.
func DecodeKeyPayload(b []byte) (WorkspaceKey, error) {
	var p keyPayload
	defer func() { clear(p.Secret) }()
	if err := json.Unmarshal(b, &p); err != nil || len(p.Secret) != len(WorkspaceKey{}.Secret) || p.Epoch == 0 {
		return WorkspaceKey{}, ErrBadKeybox
	}
	k := WorkspaceKey{ID: p.ID, Epoch: p.Epoch}
	copy(k.Secret[:], p.Secret)
	if k.validate() != nil {
		clear(k.Secret[:])
		return WorkspaceKey{}, ErrBadKeybox
	}
	return k, nil
}

// ParseKeyboxName reads kb/<member>/<epoch> (KeyboxName): ok false for any
// other name, a member that is no device id or a non-canonical epoch.
func ParseKeyboxName(name string) (member string, epoch uint32, ok bool) {
	rest, ok := strings.CutPrefix(name, KeyboxPrefix)
	if !ok {
		return "", 0, false
	}
	m, e, ok := strings.Cut(rest, "/")
	if !ok {
		return "", 0, false
	}
	id, err := secure.ParseID(m)
	if err != nil || id.String() != m {
		return "", 0, false
	}
	n, err := strconv.ParseUint(e, 10, 32)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != e {
		return "", 0, false
	}
	return m, uint32(n), true
}

// RotateName is rotate/<phone device>: a host's request that the primary
// rotate the workspace key, written when it removed one of its phones
// (§6.5). The primary deletes it after the rotation.
func RotateName(phoneDeviceID string) string { return RotatePrefix + phoneDeviceID }

// SealKeybox seals k to member's agreement key to as the record
// kb/<member>/<k.Epoch> of zone, signed by the sending hub (hub is its id,
// the DeviceID of signer's public key).
func SealKeybox(zone string, to *ecdh.PublicKey, hub, member secure.ID, k WorkspaceKey, signer ed25519.PrivateKey) (secure.Record, error) {
	payload, err := EncodeKeyPayload(k)
	if err != nil {
		return secure.Record{}, err
	}
	defer clear(payload)
	return secure.SealPeerKeybox(zone, KeyboxName(member.String(), k.Epoch), to, hub, member, k.Epoch, payload, signer)
}

// OpenKeybox opens the keybox stored under name with member's agreement
// key, sealed by hub (checked with verifier). The name's member must be
// member, and its epoch, the header's and the key's must agree:
// ErrBadKeybox otherwise; secure's errors for an envelope that does not
// open.
func OpenKeybox(name string, sealed []byte, recipient *ecdh.PrivateKey, hub, member secure.ID, verifier ed25519.PublicKey) (WorkspaceKey, error) {
	m, epoch, ok := ParseKeyboxName(name)
	if !ok || m != member.String() {
		return WorkspaceKey{}, ErrBadKeybox
	}
	hdrEpoch, payload, err := secure.OpenPeerKeybox(name, sealed, recipient, hub, member, verifier)
	if err != nil {
		return WorkspaceKey{}, err
	}
	defer clear(payload)
	k, err := DecodeKeyPayload(payload)
	if err != nil {
		return WorkspaceKey{}, err
	}
	if k.Epoch != epoch || hdrEpoch != epoch {
		clear(k.Secret[:])
		return WorkspaceKey{}, ErrBadKeybox
	}
	return k, nil
}
