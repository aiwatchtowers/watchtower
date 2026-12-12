package dbkey

import (
	"errors"
	"fmt"
)

// The named failures. Every opener surfaces them through errors.Is, and a
// caller never maps an unknown error to ErrKeyMissing: only ErrKeyMissing
// offers Start fresh.
var (
	// ErrLocked: the Keychain refused to answer without user interaction
	// (errSecInteractionNotAllowed), as before the first unlock after boot.
	ErrLocked = errors.New("dbkey: the keychain is locked")
	// ErrKeyMissing: the key that opens the database is gone (no item, no SE
	// key, a blob from another Secure Enclave, or no sidecar beside an
	// encrypted file).
	ErrKeyMissing = errors.New("dbkey: the database key is missing")
	// ErrNoEntitlement: this build has no Keychain access group, so it never
	// opens a database whose key is bound to the signed app. Its text is the
	// sentence the CLI and the daemon show (spec §5.4).
	ErrNoEntitlement = errors.New("This database is locked to the signed Watchtower app on this Mac. " + //nolint:staticcheck // ST1005: a user-facing sentence, shown as is
		"Use the installed app, or point this build at its own workspace.")
	// ErrSidecarCorrupt: dbkey.json (or the dev key file) cannot be trusted.
	ErrSidecarCorrupt = errors.New("dbkey: dbkey.json is damaged")
	// ErrKeychain: any other Keychain failure; *OSStatusError unwraps to it.
	ErrKeychain = errors.New("dbkey: keychain error")
	// ErrUnsupported: this platform has no Keychain.
	ErrUnsupported = errors.New("dbkey: no keychain on this platform")
	// ErrUnwrapRejected: a Keychain backend's Unwrap found the SE key, but the
	// blob did not open under it (wrapped on another Secure Enclave, or by an
	// SE key since replaced). It is the only Unwrap failure the store reads as
	// ErrKeyMissing; callers see it wrapped in ErrKeyMissing.
	ErrUnwrapRejected = errors.New("dbkey: the wrapped key does not open under this Secure Enclave key")
	// ErrCreateBusy: another process held dbkey.lock past the wait.
	ErrCreateBusy = errors.New("dbkey: another process is creating the database key")
)

// OSStatusError is a Security.framework status no named error covers.
type OSStatusError struct {
	Op     string
	Status int32
}

func (e *OSStatusError) Error() string {
	return fmt.Sprintf("dbkey: keychain %s failed: OSStatus %d", e.Op, e.Status)
}

// Unwrap makes every OSStatusError an ErrKeychain.
func (e *OSStatusError) Unwrap() error { return ErrKeychain }
