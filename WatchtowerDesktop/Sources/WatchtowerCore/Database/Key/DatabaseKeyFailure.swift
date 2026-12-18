import Security

/// Why the Desktop could not get the key of an encrypted database (spec §8).
/// The Swift twin of Go's named `dbkey` errors and `db.ErrWrongKey`.
///
/// Only a lost key offers Start fresh: an unknown failure is never read as
/// key loss, so it can never lead the owner to set a good database aside.
package enum DatabaseKeyFailure: Error, Equatable {
    /// The Keychain refused to answer without user interaction
    /// (`errSecInteractionNotAllowed`), as before the first unlock after boot.
    case locked
    /// The key is gone: no item, no Secure Enclave key, or a blob the Secure
    /// Enclave key refuses (Go's `ErrKeyMissing`).
    case keyMissing
    /// The key loaded but does not open the file (Go's `db.ErrWrongKey`).
    case wrongKey
    /// This build has no Keychain access group, so it never opens a database
    /// bound to the signed app (Go's `ErrNoEntitlement`, spec §5.4).
    case notThisBuild
    /// `dbkey.json` cannot be read or trusted (Go's `ErrSidecarCorrupt`).
    case sidecarCorrupt
    /// Any other Keychain status (Go's `*OSStatusError`, `ErrKeychain`).
    case keychain(status: Int32)
    /// The one-time encryption did not finish (spec §6.3, §6.5, R9): an
    /// encrypted database with no `dbkey.json` but a `dbkey.json.pending`,
    /// or (`swapped`) an encrypted database beside its plaintext
    /// `<file>.encrypting` whose key failed to load or to open it. Never key
    /// loss: Try Again runs the launch's database steps, which finish it.
    /// `restoreOffered`: the launch's `db encrypt --check` reported
    /// `restore_offered` (the key fails for good, spec §6.3.1), so the screen
    /// offers Restore Unencrypted Copy…; the store never knows it and leaves
    /// it false, AppState fills it in from the check.
    case encryptionUnfinished(swapped: Bool, restoreOffered: Bool = false)

    /// Maps a non-success Security status the way Go's `statusErr` does
    /// (`internal/dbkey/keychain_darwin.go`). Only `errSecItemNotFound` is key
    /// loss; every status no case names is a Keychain error.
    package init(keychainStatus status: OSStatus) {
        switch status {
        case errSecInteractionNotAllowed: self = .locked
        case errSecItemNotFound: self = .keyMissing
        case errSecMissingEntitlement: self = .notThisBuild
        default: self = .keychain(status: status)
        }
    }

    /// The key screen offers Start fresh only when the key is lost.
    package var offersStartFresh: Bool {
        switch self {
        case .keyMissing, .wrongKey: true
        case .locked, .notThisBuild, .sidecarCorrupt, .keychain, .encryptionUnfinished: false
        }
    }

    /// The key screen offers Try Again when a later attempt can succeed.
    package var offersRetry: Bool {
        switch self {
        case .locked, .keychain, .sidecarCorrupt, .encryptionUnfinished: true
        case .keyMissing, .wrongKey, .notThisBuild: false
        }
    }
}

extension DatabaseKeyFailure {
    /// The failure the key screen gets when the encryption's swap is not yet
    /// retired (spec §6.3, F6): any key failure there is R9, never key loss
    /// and never Start fresh, since a load error is never proof the key is
    /// gone. Outside the swapped state, the failure itself.
    package func duringEncryption(swapped: Bool) -> DatabaseKeyFailure {
        swapped ? .encryptionUnfinished(swapped: true) : self
    }
}
