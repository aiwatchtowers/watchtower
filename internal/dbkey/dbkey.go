// Package dbkey owns the workspace database key: the dbkey.json sidecar, the
// two key kinds (mac: wrapped by a Secure Enclave key in the Keychain; dev: a
// 0600 file for unentitled builds), and its creation under dbkey.lock so two
// racing processes never mint two keys. See docs/features/db-encryption.md.
package dbkey

// Kind is the key provider a sidecar names.
type Kind string

const (
	// KindMac is a key wrapped by a Secure Enclave key in the Keychain.
	KindMac Kind = "mac"
	// KindDev is a key in dbkey.dev, for builds without the entitlement.
	KindDev Kind = "dev"
)

// Files in the workspace directory.
const (
	SidecarFile  = "dbkey.json"
	PendingFile  = "dbkey.json.pending"
	LockFile     = "dbkey.lock"
	DevKeyFile   = "dbkey.dev"
	RecoveryFile = "dbkey.recovery"
)

const (
	// SidecarFormat is the only dbkey.json format this build reads.
	SidecarFormat = 1
	// KeyLen is the database key's length in bytes.
	KeyLen = 32
)

// Keychain names, shared with the Swift side.
const (
	// Service is the wrapped item's service; its account is the key id.
	Service = "com.watchtower.dbkey"
	// SETagPrefix + key id is the Secure Enclave key's application tag.
	SETagPrefix = "com.watchtower.dbkey.se."
)

// Keychain is the Security.framework surface the store needs. Implementations
// map errSecInteractionNotAllowed to ErrLocked, errSecItemNotFound to
// ErrKeyMissing, and any other status to an *OSStatusError. Unwrap marks a
// blob its SE key refuses with ErrUnwrapRejected: the store reads only that,
// and ErrKeyMissing, as key loss.
type Keychain interface {
	// AccessGroup returns this build's Keychain access group, or
	// ErrNoEntitlement.
	AccessGroup() (string, error)
	CreateSEKey(group, tag string) error
	DeleteSEKey(group, tag string) error
	Wrap(group, tag string, plain []byte) ([]byte, error)
	Unwrap(group, tag string, blob []byte) ([]byte, error)
	// AddWrapped adds only: a duplicate item is an error.
	AddWrapped(group, account string, blob []byte) error
	GetWrapped(group, account string) ([]byte, error)
	DeleteWrapped(group, account string) error
	// ListWrapped returns the accounts (key ids) of every Service item in the
	// group, from attributes only, never the data.
	ListWrapped(group string) ([]string, error)
}

// Status is what `db key status` shows. It never carries key bytes.
type Status struct {
	// Kind is mac, dev or none.
	Kind      string
	KeyID     string
	CreatedAt string
	// Keychain is ok, locked, missing, no_entitlement, unsupported, corrupt
	// or error.
	Keychain string
	// OtherKeys are the group's wrapped keys this workspace does not use.
	OtherKeys []OtherKey
	// Recovery is the recovery file's state: ready, absent, corrupt,
	// unreadable (it exists but cannot be read), or other_key (it names
	// another key than dbkey.json). Swift's RecoveryFileState uses the same
	// words.
	Recovery string
	// RecoveryCreatedAt is the recovery file's created_at when its header
	// parses.
	RecoveryCreatedAt string
	// RestoredAt is dbkey.json's restored_at: a recovery phrase unlocked
	// the database on this Mac.
	RestoredAt string
}

// OtherKey is a wrapped key in the access group that is not this workspace's.
type OtherKey struct {
	KeyID string
	// SetAside: a dbkey.json.unreadable-*, dbkey.json.stale-* or
	// dbkey.json.pending.unreadable-* file in the workspace names it, so it is kept on purpose.
	SetAside bool
}
