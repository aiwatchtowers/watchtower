package secure

import (
	"bytes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/chacha20poly1305"
)

// Peer records are the always-on hub's records in a workspace's peer zone
// (peer/<workspace link>, always-on hub spec §6.3 and §6.5): sealed under the
// workspace key that the workspace's hosts and phones share, not under one
// hub's keys. internal/aoh/peer holds the key ring and the names; the
// construction lives here so that a peer Record, like every other Record,
// only ever comes out of this package for bytes it sealed itself (the
// transport's red line, spec §13 point 2).
//
// Layout, version 1 (PeerOverhead = 64 bytes around the ciphertext):
//
//	magic "WTP" | version u8 (1) | epoch u32 BE | key id (16) | seal nonce (24) | ChaCha20-Poly1305 ciphertext ‖ tag (16)
//
// Each seal draws a fresh 24-byte seal nonce and derives its own one-time
// key from it, so no (key, nonce) pair of the AEAD ever repeats however many
// records a workspace key seals (the XChaCha bound, built from primitives
// the Kit's CryptoKit has):
//
//	record key = HKDF-SHA256(ikm: workspace key, salt: seal nonce, info: "wt/peer/record/v1")
//	AEAD nonce = 12 zero bytes (the record key is used once)
//	AAD        = the 48 header bytes ‖ "wt/peer/name/v1" ‖ name_len u16 BE ‖ name
//
// The record's zone-free name is in the AAD: a record moved to another name
// on the relay, or with any header or ciphertext bit flipped, does not open.
//
// Why not the hub's data-record envelope (the plan said reuse it): that
// envelope is XChaCha20-Poly1305, which the iPhone's CryptoKit lacks, and it
// is bound to one hub — its header and AAD carry the hub id, the sender and
// a per-hub seq, and its keys come from that hub's KeySource. A peer record
// is written by either of two hosts and read by them and the phones, under
// the workspace key, with no single sender or sequence to bind; it needs
// only the name binding above. So this construction is separate, built from
// HKDF-SHA256 and ChaCha20-Poly1305, which every reader has.
const (
	peerFormat       byte = 1
	peerMagic             = "WTP"
	peerSealNonceLen      = 24
	peerHeaderLen         = len(peerMagic) + 1 + 4 + 16 + peerSealNonceLen
	// PeerOverhead is a sealed peer record's bytes beyond its plain text.
	PeerOverhead = peerHeaderLen + tagLen
	// maxPeerNameBytes is the longest record name SealPeer binds.
	maxPeerNameBytes = 1024
	peerRecordInfo   = "wt/peer/record/v1"
	peerNameLabel    = "wt/peer/name/v1"
	peerZonePrefix   = "peer/"
)

// errPeerMalformed means the bytes are not a version-1 peer record (short, too
// long, wrong magic or version). It never names a byte of the record.
var errPeerMalformed = errors.New("secure: malformed peer record")

// PeerHeader is the clear part of a sealed peer record: the workspace key it
// was sealed under, by key id and epoch.
type PeerHeader struct {
	Epoch uint32
	KeyID ID
}

// SealPeer seals plain under the 32-byte workspace key (keyID, epoch) for
// the record name. Production passes nonce nil, which draws a fresh random
// seal nonce; a caller nonce (24 bytes) exists for vectors and tests only.
// A sealed record over MaxEnvelopeBytes is ErrOversized; an all-zero key
// (an unset one) is refused.
func SealPeer(key []byte, keyID ID, epoch uint32, name string, plain, nonce []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("secure: peer key of %d bytes", len(key))
	}
	if subtle.ConstantTimeCompare(key, make([]byte, 32)) == 1 {
		return nil, errors.New("secure: all-zero peer key")
	}
	if err := checkPeerName(name); err != nil {
		return nil, err
	}
	if PeerOverhead+len(plain) > MaxEnvelopeBytes {
		return nil, ErrOversized
	}
	out := make([]byte, peerHeaderLen, PeerOverhead+len(plain))
	copy(out, peerMagic)
	out[len(peerMagic)] = peerFormat
	binary.BigEndian.PutUint32(out[len(peerMagic)+1:], epoch)
	copy(out[len(peerMagic)+5:], keyID[:])
	sealNonce := out[peerHeaderLen-peerSealNonceLen : peerHeaderLen]
	switch {
	case nonce == nil:
		if _, err := rand.Read(sealNonce); err != nil {
			return nil, fmt.Errorf("secure: peer nonce: %w", err)
		}
	case len(nonce) == peerSealNonceLen:
		copy(sealNonce, nonce)
	default:
		return nil, ErrLengthMismatch
	}
	aead, err := peerAEAD(key, sealNonce)
	if err != nil {
		return nil, err
	}
	var zero [chacha20poly1305.NonceSize]byte
	return aead.Seal(out, zero[:], plain, peerAAD(out[:peerHeaderLen], name)), nil
}

// ParsePeerHeader reads a sealed peer record's header without opening it;
// errPeerMalformed when the bytes are not a version-1 peer record.
func ParsePeerHeader(sealed []byte) (PeerHeader, error) {
	if len(sealed) < PeerOverhead || len(sealed) > MaxEnvelopeBytes {
		return PeerHeader{}, fmt.Errorf("%w: %d bytes", errPeerMalformed, len(sealed))
	}
	if string(sealed[:len(peerMagic)]) != peerMagic {
		return PeerHeader{}, fmt.Errorf("%w: bad magic", errPeerMalformed)
	}
	if v := sealed[len(peerMagic)]; v != peerFormat {
		return PeerHeader{}, fmt.Errorf("%w: version %d", errPeerMalformed, v)
	}
	return PeerHeader{
		Epoch: binary.BigEndian.Uint32(sealed[len(peerMagic)+1:]),
		KeyID: ID(sealed[len(peerMagic)+5 : len(peerMagic)+21]),
	}, nil
}

// OpenPeer opens a sealed peer record under the 32-byte workspace key the
// caller picked by its header, for the record name. Any AEAD failure — wrong
// key, another name, a flipped bit — is ErrAuthenticationFailed, with no
// detail. The plain text is the caller's to clear.
func OpenPeer(key []byte, name string, sealed []byte) ([]byte, error) {
	if _, err := ParsePeerHeader(sealed); err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("secure: peer key of %d bytes", len(key))
	}
	if checkPeerName(name) != nil {
		return nil, ErrAuthenticationFailed
	}
	aead, err := peerAEAD(key, sealed[peerHeaderLen-peerSealNonceLen:peerHeaderLen])
	if err != nil {
		return nil, err
	}
	var zero [chacha20poly1305.NonceSize]byte
	plain, err := aead.Open(nil, zero[:], sealed[peerHeaderLen:], peerAAD(sealed[:peerHeaderLen], name))
	if err != nil {
		return nil, ErrAuthenticationFailed
	}
	return plain, nil
}

// SealPeerRecord seals plain as SealPeer does and returns it as the Record
// a transport saves: wire name = the record name, in a peer zone only (a
// peer record never goes to a hub's data zone or a phone's mailbox). It is
// the only way a peer record becomes a Record.
func SealPeerRecord(zone, name string, key []byte, keyID ID, epoch uint32, plain []byte) (Record, error) {
	if !strings.HasPrefix(zone, peerZonePrefix) || len(zone) == len(peerZonePrefix) {
		return Record{}, errors.New("secure: a peer record goes to a peer zone only")
	}
	env, err := SealPeer(key, keyID, epoch, name, plain, nil)
	if err != nil {
		return Record{}, err
	}
	return Record{zone: zone, wireName: name, envelope: env, sealed: true}, nil
}

func checkPeerName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("%w: empty peer record name", ErrNameMismatch)
	case len(name) > maxPeerNameBytes:
		return fmt.Errorf("%w: peer record name of %d bytes", ErrNameMismatch, len(name))
	case !utf8.ValidString(name):
		return fmt.Errorf("%w: peer record name is not UTF-8", ErrNameMismatch)
	}
	return nil
}

// peerAEAD is ChaCha20-Poly1305 under the one-time record key of sealNonce.
func peerAEAD(key, sealNonce []byte) (cipher.AEAD, error) {
	rk, err := hkdf.Key(sha256.New, key, bytes.Clone(sealNonce), peerRecordInfo, chacha20poly1305.KeySize)
	if err != nil {
		return nil, fmt.Errorf("secure: peer record key: %w", err)
	}
	defer clear(rk)
	aead, err := chacha20poly1305.New(rk)
	if err != nil {
		return nil, fmt.Errorf("secure: peer cipher: %w", err)
	}
	return aead, nil
}

func peerAAD(header []byte, name string) []byte {
	aad := make([]byte, 0, len(header)+len(peerNameLabel)+2+len(name))
	aad = append(aad, header...)
	aad = append(aad, peerNameLabel...)
	aad = binary.BigEndian.AppendUint16(aad, uint16(len(name)))
	return append(aad, name...)
}
