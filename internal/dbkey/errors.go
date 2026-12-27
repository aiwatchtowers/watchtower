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
	// ErrKeyFileMissing: ErrKeyMissing where the key is a file (KindDev) and
	// that file is gone. No recovery phrase brings such a key back.
	ErrKeyFileMissing = fmt.Errorf("%w: no %s", ErrKeyMissing, DevKeyFile)
	// ErrKeyFileExposed: dbkey.dev is there, but others can read or replace it
	// (group or other mode bits, a symlink, not a regular file). It is not key
	// loss: once the file is only its owner's again, the same key loads.
	ErrKeyFileExposed = errors.New("dbkey: other users can read or replace " + DevKeyFile)
	// ErrNoEntitlement: this build has no Keychain access group, so it never
	// opens a database whose key is bound to the signed app. Its text is the
	// sentence the CLI and the daemon show (spec §5.4).
	ErrNoEntitlement = errors.New("This database is locked to the signed Watchtower app on this Mac. " + //nolint:staticcheck // ST1005: a user-facing sentence, shown as is
		"Use the installed app, or point this build at its own workspace.")
	// ErrOtherPlatform: a Mac's key on a platform with no Keychain, where it can
	// never load. It is an ErrNoEntitlement with the same text. Beside an
	// encrypted database it is a refusal; with none it is a lost key (lostKey).
	ErrOtherPlatform = fmt.Errorf("%w", ErrNoEntitlement)
	// ErrSidecarCorrupt: dbkey.json (or the dev key file) cannot be trusted.
	ErrSidecarCorrupt = errors.New("dbkey: dbkey.json is damaged")
	// ErrKeychain: any other Keychain failure; *OSStatusError unwraps to it.
	ErrKeychain = errors.New("dbkey: keychain error")
	// ErrUnsupported: this platform has no Keychain. Only Status reports it: a
	// store with no Keychain makes dev keys.
	ErrUnsupported = errors.New("dbkey: no keychain on this platform")
	// ErrUnwrapRejected: a Keychain backend's Unwrap found the SE key, but the
	// blob did not open under it (wrapped on another Secure Enclave, or by an
	// SE key since replaced). It is the only Unwrap failure the store reads as
	// ErrKeyMissing; callers see it wrapped in ErrKeyMissing.
	ErrUnwrapRejected = errors.New("dbkey: the wrapped key does not open under this Secure Enclave key")
	// ErrCreateBusy: another process held dbkey.lock past the wait.
	ErrCreateBusy = errors.New("dbkey: another process is creating the database key")
	// ErrPendingInUse: DropPending refused, an encrypted database exists
	// that may need the pending key. It is not key loss.
	ErrPendingInUse = errors.New("dbkey: an encrypted database may need the pending key")

	// ErrNotAPhrase: the input is not 24 characters of A–Z and 2–7 once
	// spaces, tabs and dashes are dropped. It never carries the input.
	ErrNotAPhrase = errors.New("dbkey: not a recovery phrase")
	// ErrRecoveryPhrase: the phrase does not open the recovery file (or the
	// file was edited after it was sealed).
	ErrRecoveryPhrase = errors.New("dbkey: the phrase does not open the recovery file")
	// ErrRecoveryMissing: the workspace has no dbkey.recovery.
	ErrRecoveryMissing = errors.New("dbkey: no recovery file")
	// ErrRecoveryCorrupt: dbkey.recovery does not parse or breaks a header
	// rule (format, kdf, aead, iteration bounds, lengths, key id, time).
	ErrRecoveryCorrupt = errors.New("dbkey: the recovery file is damaged")
	// ErrRecoveryOtherKey: the recovery file names another key than the
	// sidecar, or its key does not open watchtower.db.
	ErrRecoveryOtherKey = errors.New("dbkey: the recovery file belongs to another database")
	// ErrLoadedKeyWrong: the key loads on this Mac but does not open
	// watchtower.db, so a recovery phrase cannot help (an unlock's step 3).
	ErrLoadedKeyWrong = errors.New("dbkey: the key on this Mac does not open the database")
	// ErrRecoveryNotNeeded: a dev key moves with the folder, and a plaintext
	// database opens without a key; neither gets a recovery phrase.
	ErrRecoveryNotNeeded = errors.New("dbkey: this database needs no recovery phrase")
	// ErrRecoveryPlaintext is the ErrRecoveryNotNeeded of a workspace that has a
	// Mac's key while its database is still plaintext (the key seals the
	// sign-ins only): a phrase makes sense once the database is encrypted.
	ErrRecoveryPlaintext = fmt.Errorf("%w: encrypt the database first", ErrRecoveryNotNeeded)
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
