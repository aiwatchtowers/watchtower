import Foundation
import Security

/// The only place Swift spells the database key's Keychain names. Go's
/// `dbkey.Service` and `dbkey.SETagPrefix`; the ECIES fixture pins both.
package enum DatabaseKeyNames {
    /// The wrapped key's generic-password service; its account is the key id.
    package static let service = "com.watchtower.dbkey"
    /// `seTagPrefix` + key id is the Secure Enclave key's application tag.
    package static let seTagPrefix = "com.watchtower.dbkey.se."
}

/// The Desktop's SQLCipher page cache (spec §5.5).
package enum DatabaseCacheSize {
    package static let desktopKiB = 65_536
}

/// Unwraps the database key (spec §5.1). It never touches the Keychain: the
/// caller hands it a private key reference it already holds.
package enum DatabaseKeyCrypto {
    /// Go's `WT_DBKEY_ALG` (`internal/dbkey/keychain_darwin.go`); the ECIES
    /// fixture pins the pair.
    static let algorithm = SecKeyAlgorithm.eciesEncryptionCofactorVariableIVX963SHA256AESGCM

    /// Decrypts `blob` with `privateKey`. A blob the key refuses is
    /// `.keyMissing` (Go's `ErrUnwrapRejected`); a locked Keychain or a
    /// missing entitlement keep their own failure; an empty blob is
    /// `.keychain(errSecDecode)`, as in Go.
    package static func unwrap(blob: Data, privateKey: SecKey) throws -> Data {
        guard !blob.isEmpty else {
            throw DatabaseKeyFailure.keychain(status: errSecDecode)
        }
        var error: Unmanaged<CFError>?
        guard let plain = SecKeyCreateDecryptedData(privateKey, algorithm, blob as CFData, &error) else {
            let status = error.map { OSStatus(truncatingIfNeeded: CFErrorGetCode($0.takeRetainedValue())) }
                ?? errSecInternalError
            switch DatabaseKeyFailure(keychainStatus: status) {
            case .locked: throw DatabaseKeyFailure.locked
            case .notThisBuild: throw DatabaseKeyFailure.notThisBuild
            default: throw DatabaseKeyFailure.keyMissing
            }
        }
        return plain as Data
    }
}
