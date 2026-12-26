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
    /// The key loaded and does not open the file, and the file cannot be the
    /// key's database: its size is not a whole number of pages, or the same
    /// key opens its sibling (`agentlog.db` for `watchtower.db`, and back)
    /// (Go's `db.ErrDatabaseDamaged`, spec §8.1 O15). The size rule is
    /// `keyDoesNotOpen(fileSize:)`; the Desktop's open
    /// (`DatabaseManager.keyDoesNotOpen(path:key:)`) adds the sibling probe.
    case damaged
    /// This build has no Keychain access group, so it never opens a database
    /// bound to the signed app (Go's `ErrNoEntitlement`, spec §5.4).
    case notThisBuild
    /// `dbkey.json` cannot be read or trusted (Go's `ErrSidecarCorrupt`).
    case sidecarCorrupt
    /// Others can read or replace `dbkey.dev`: group or other mode bits, a
    /// symlink, not a regular file (Go's `ErrKeyFileExposed`). Not key loss:
    /// once the file is only its owner's again, the same key loads.
    case keyFileExposed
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
        case .keyMissing, .wrongKey, .damaged: true
        case .locked, .notThisBuild, .sidecarCorrupt, .keyFileExposed, .keychain, .encryptionUnfinished: false
        }
    }

    /// The key screen offers Try Again when a later attempt can succeed.
    package var offersRetry: Bool {
        switch self {
        case .locked, .keychain, .sidecarCorrupt, .keyFileExposed, .encryptionUnfinished: true
        case .keyMissing, .wrongKey, .damaged, .notThisBuild: false
        }
    }
}

extension DatabaseKeyFailure {
    /// SQLCipher's page size: an encrypted database's size is a whole number
    /// of these pages (Go's `cipherPageSize`).
    package static let cipherPageSize: Int64 = 4096

    /// The failure for a keyed file the loaded key does not open
    /// (`SQLITE_NOTADB`), by the file's size, the Swift twin of Go's size
    /// rule: under one page or not a whole number of pages is `.damaged`;
    /// anything else, or a size that could not be read, `.wrongKey`.
    package static func keyDoesNotOpen(fileSize: Int64?) -> DatabaseKeyFailure {
        guard let fileSize else { return .wrongKey }
        return fileSize < cipherPageSize || !fileSize.isMultiple(of: cipherPageSize) ? .damaged : .wrongKey
    }

    /// The failure the key screen gets when the encryption's swap is not yet
    /// retired (spec §6.3, F6): any key failure there is R9, never key loss
    /// and never Start fresh, since a load error is never proof the key is
    /// gone. Outside the swapped state, the failure itself.
    package func duringEncryption(swapped: Bool) -> DatabaseKeyFailure {
        swapped ? .encryptionUnfinished(swapped: true) : self
    }
}
