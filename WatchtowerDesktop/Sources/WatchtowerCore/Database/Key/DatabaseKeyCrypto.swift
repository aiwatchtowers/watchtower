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

    /// Decrypts `blob` with `privateKey`. Its failure is classified by
    /// `unwrapFailure(domain:code:)`; an empty blob is
    /// `.keychain(errSecDecode)`, as in Go.
    package static func unwrap(blob: Data, privateKey: SecKey) throws -> Data {
        guard !blob.isEmpty else {
            throw DatabaseKeyFailure.keychain(status: errSecDecode)
        }
        var error: Unmanaged<CFError>?
        guard let plain = SecKeyCreateDecryptedData(privateKey, algorithm, blob as CFData, &error) else {
            let cfError = error?.takeRetainedValue()
            throw unwrapFailure(domain: cfError.map { CFErrorGetDomain($0) as String },
                                code: cfError.map { CFErrorGetCode($0) })
        }
        return plain as Data
    }

    /// Go's `unwrapErr` (`internal/dbkey/keychain_darwin.go`): only
    /// (`NSOSStatusErrorDomain`, -50), what Security reports when the key
    /// refuses the blob (a wrong key, a flipped tag, a short blob), is
    /// `.keyMissing`. No error at all is `.keychain(errSecInternalError)`; a
    /// locked Keychain or a missing entitlement keep their own failure; every
    /// other code, in any domain, is a Keychain error, never key loss.
    package static func unwrapFailure(domain: String?, code: Int?) -> DatabaseKeyFailure {
        guard let domain, let code else {
            return .keychain(status: errSecInternalError)
        }
        let status = OSStatus(truncatingIfNeeded: code)
        guard domain == NSOSStatusErrorDomain else {
            return .keychain(status: status)
        }
        switch status {
        case errSecParam: return .keyMissing
        case errSecInteractionNotAllowed: return .locked
        case errSecMissingEntitlement: return .notThisBuild
        default: return .keychain(status: status)
        }
    }
}
