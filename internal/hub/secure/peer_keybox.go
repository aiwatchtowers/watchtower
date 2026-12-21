package secure

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
)

// A peer keybox is one workspace key epoch sealed to one member of a peer
// zone (always-on hub spec §6.5 "Key delivery", record kb/<member>/<epoch>):
// the ordinary keybox construction — HPKE to the member's hub-link
// agreement key, signed by the sending hub — under the AAD zone byte
// ZonePeer (kdf.go) and the record's name, so a keybox moved to another
// name, or out of the peer zones, does not open. The peer zone's own name
// (the workspace link id) is not in the AAD: a keybox copied into another
// peer zone opens there for the same member, from the same sender, with
// the same key of the same epoch, which gives no one a key they did not
// have. hub is the sender's hub id (DeviceID of its signing key), member
// the recipient's device id; both are bound in the HPKE info (KeyboxInfo)
// as for a phone keybox.

// peerKeyboxKind is the keybox frame's kind.
const peerKeyboxKind = "peer_keybox"

// SealPeerKeybox seals payload (the workspace key of epoch) to member's
// agreement key to and signs it with signer, as the Record a transport
// saves into the peer zone named zone, under name. It is the only way a peer
// keybox becomes a Record.
func SealPeerKeybox(zone, name string, to *ecdh.PublicKey, hub, member ID, epoch uint32, payload []byte, signer ed25519.PrivateKey) (Record, error) {
	if !strings.HasPrefix(zone, peerZonePrefix) || len(zone) == len(peerZonePrefix) {
		return Record{}, errors.New("secure: a peer keybox goes to a peer zone only")
	}
	if err := checkPeerName(name); err != nil {
		return Record{}, err
	}
	if to == nil {
		return Record{}, errors.New("secure: a peer keybox needs the member's agreement key")
	}
	f := InnerFrame{Kind: peerKeyboxKind, ID: name, Payload: payload}
	env, err := SealHPKE(f, ClassKeybox, to, KeyboxInfo(hub, member), hub, hub, epoch, 0,
		Context{Zone: ZonePeer, WireName: name}, signer)
	if err != nil {
		return Record{}, err
	}
	return Record{zone: zone, wireName: name, envelope: env, sealed: true}, nil
}

// OpenPeerKeybox opens a peer keybox stored under name with the member's
// agreement key recipient, checking the sender's signature with verifier
// and that the keybox was sealed by hub for member. It returns the header's
// epoch and the payload.
func OpenPeerKeybox(name string, sealed []byte, recipient *ecdh.PrivateKey, hub, member ID, verifier ed25519.PublicKey) (uint32, []byte, error) {
	if len(verifier) != ed25519.PublicKeySize {
		return 0, nil, ErrSignatureRequired
	}
	h, f, err := OpenHPKE(sealed, ClassKeybox, recipient, KeyboxInfo(hub, member), Context{Zone: ZonePeer, WireName: name}, verifier)
	if err != nil {
		return 0, nil, err
	}
	if h.Hub != hub || f.Kind != peerKeyboxKind || f.ID != name {
		return 0, nil, fmt.Errorf("%w: not a peer keybox for this name", ErrNameMismatch)
	}
	return h.Epoch, f.Payload, nil
}
