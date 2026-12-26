package link

import (
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"unicode/utf8"

	"watchtower/internal/hub/secure"
)

// The link code the AOH prints (spec §5): what the primary needs to reach
// the AOH's rendezvous zone and to know it reached the right host.
//
//	base64url( version u8 (1) | rendezvous id (16) | nonce (32) | AOH hub id (16) | invite token )
//
// The rendezvous id names the AOH's temporary peer zone, the invite token
// lets the primary join it, the nonce keys the records in it (an HKDF of
// it), and the AOH hub id commits the AOH's signing key, as the phone link's
// QR commits the hub's: the primary refuses an answer from any other key.
// The code is a secret for its 15 minutes: it is shown once, never logged.

const codeVersion = 1

// ErrBadCode is the answer to a text that is not a link code.
var ErrBadCode = errors.New("aoh/link: that is not a link code")

// linkCode is a parsed link code.
type linkCode struct {
	rendezvous string // the rendezvous zone's id (canonical UUID text)
	rid        secure.ID
	nonce      [32]byte
	aohHub     secure.ID
	token      string
}

const maxTokenBytes = 512

func (c linkCode) encode() string {
	raw := make([]byte, 0, 1+16+32+16+len(c.token))
	raw = append(raw, codeVersion)
	raw = append(raw, c.rid[:]...)
	raw = append(raw, c.nonce[:]...)
	raw = append(raw, c.aohHub[:]...)
	raw = append(raw, c.token...)
	return base64.RawURLEncoding.EncodeToString(raw)
}

// parseCode reads a link code; every failure is ErrBadCode, which names no
// part of the text.
func parseCode(s string) (linkCode, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(raw) < 1+16+32+16+1 || len(raw) > 1+16+32+16+maxTokenBytes || raw[0] != codeVersion {
		return linkCode{}, ErrBadCode
	}
	var c linkCode
	raw = raw[1:]
	copy(c.rid[:], raw[:16])
	copy(c.nonce[:], raw[16:48])
	copy(c.aohHub[:], raw[48:64])
	c.token = string(raw[64:])
	if !utf8.ValidString(c.token) {
		return linkCode{}, ErrBadCode
	}
	c.rendezvous = c.rid.String()
	return c, nil
}

// newID is a random UUID (version 4): a rendezvous or workspace link id.
func newID() secure.ID {
	var id secure.ID
	_, _ = rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return id
}

// rendezvousKey is the key of the rendezvous zone's records and its key id:
// HKDF-SHA256(ikm: nonce, salt: rendezvous id, info: …).
func (c linkCode) rendezvousKey() ([]byte, secure.ID) {
	key, _ := hkdf.Key(sha256.New, c.nonce[:], c.rid[:], "wt/aoh/link/v1", 32)
	idb, _ := hkdf.Key(sha256.New, c.nonce[:], c.rid[:], "wt/aoh/link/key-id/v1", 16)
	var id secure.ID
	copy(id[:], idb)
	return key, id
}
