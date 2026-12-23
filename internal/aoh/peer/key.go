// Package peer is the always-on hub's record layer in a workspace's peer
// zone (peer/<workspace link>, always-on hub spec §6.3 and §6.5): the workspace
// key and its epochs, the per-account tags, the record names, the
// record codec and the on-disk key ring. The AEAD construction itself lives
// in internal/hub/secure (SealPeer), so a peer record becomes a transport
// Record only through the secure package. Nothing here logs or puts in an
// error a key, a secret, an account key or a tag — ids, epochs and counts
// only (FILES-01).
package peer

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"

	"watchtower/internal/hub/secure"
)

// WorkspaceKey is one epoch of the workspace key (P5): the primary creates
// epoch 1 and rotates to the next; each epoch has its own random secret and
// its own id. ID is a canonical UUID (secure.ID's form); sealed records carry
// it with the epoch, so a key of the same epoch from another link never
// opens them.
type WorkspaceKey struct {
	ID     string
	Epoch  uint32
	Secret [32]byte
}

// NewWorkspaceKey is a fresh epoch-1 key: a random secret and a random id.
// A failure of the system's randomness is fatal here (crypto/rand.Read never
// returns an error on the platforms Go supports).
func NewWorkspaceKey() WorkspaceKey {
	k := WorkspaceKey{ID: newKeyID().String(), Epoch: 1}
	_, _ = rand.Read(k.Secret[:])
	return k
}

// next is the following epoch's key: fresh secret, fresh id.
func (k WorkspaceKey) next() WorkspaceKey {
	n := NewWorkspaceKey()
	n.Epoch = k.Epoch + 1
	return n
}

// keyID is k.ID as the 16 bytes the record header carries.
func (k WorkspaceKey) keyID() (secure.ID, error) { return secure.ParseID(k.ID) }

func newKeyID() secure.ID {
	var id secure.ID
	_, _ = rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40 // UUID version 4
	id[8] = id[8]&0x3f | 0x80 // RFC 4122 variant
	return id
}

// Domain labels: every derivation from the workspace secret has its own, so
// an acct_tag, an id tag and a record key never coincide.
const (
	acctTagLabel   = "wt/peer/acct-tag/v1"
	acctIDTagLabel = "wt/peer/acct-id/v1"
	acctTagBytes   = 16
)

// accountInput is the unambiguous encoding of (account key, generation):
// u32 BE length ‖ account key ‖ generation as i64 BE.
func accountInput(accountKey string, generation int) []byte {
	b := make([]byte, 0, 4+len(accountKey)+8)
	b = binary.BigEndian.AppendUint32(b, uint32(len(accountKey)))
	b = append(b, accountKey...)
	return binary.BigEndian.AppendUint64(b, uint64(int64(generation)))
}

// AcctTag is the account's opaque tag in record names (§6.3 "Layout"):
//
//	hex(HMAC-SHA256(secret, "wt/peer/acct-tag/v1" ‖ 0x00 ‖ u32 len ‖ account key ‖ i64 generation)[0..<16])
//
// 32 lowercase hex characters. It changes with the purge generation, so a
// retried delete of an old generation never matches an account that signed
// in again. It is per epoch: a purge names the tag of every epoch in the ring.
func AcctTag(k WorkspaceKey, accountKey string, generation int) string {
	mac := hmac.New(sha256.New, k.Secret[:])
	mac.Write([]byte(acctTagLabel))
	mac.Write([]byte{0})
	mac.Write(accountInput(accountKey, generation))
	return hex.EncodeToString(mac.Sum(nil)[:acctTagBytes])
}

// AcctIDTag is the account's id tag, the generation-free name a purge
// record carries (§6.3 "Active delete"):
//
//	hex(HMAC-SHA256(secret, "wt/peer/acct-id/v1" ‖ 0x00 ‖ u32 len ‖ account key)[0..<16])
//
// 32 lowercase hex characters. The other host matches it against its own
// mapped accounts, whose generation may differ from the purging host's. It
// is opaque to the relay (keyed by the epoch secret) and never ends a
// record name, so no delete-by-tag ever matches it.
func AcctIDTag(k WorkspaceKey, accountKey string) string {
	mac := hmac.New(sha256.New, k.Secret[:])
	mac.Write([]byte(acctIDTagLabel))
	mac.Write([]byte{0})
	mac.Write(binary.BigEndian.AppendUint32(nil, uint32(len(accountKey))))
	mac.Write([]byte(accountKey))
	return hex.EncodeToString(mac.Sum(nil)[:acctTagBytes])
}
