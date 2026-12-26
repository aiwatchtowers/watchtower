/// What Settings → System → Database says about the workspace's key
/// (`DatabaseKeyStore.status(forDatabaseAt:)`). It never carries key bytes.
package struct DatabaseKeyStatus: Equatable, Sendable {
    package enum Kind: Equatable, Sendable {
        /// A key wrapped by this Mac's Secure Enclave.
        case mac
        /// A key in `dbkey.dev`, not bound to this Mac.
        case dev
        /// The database is not encrypted (or does not exist yet): no key.
        case plaintext
    }

    package var kind: Kind
    /// Why the key did not load; nil when it loaded or none is needed.
    package var failure: DatabaseKeyFailure?
    /// The sidecar's `created_at`.
    package var createdAt: String?
    /// The sidecar's `restored_at`: a recovery phrase unlocked it on this Mac.
    package var restoredAt: String?

    package init(kind: Kind, failure: DatabaseKeyFailure? = nil, createdAt: String? = nil, restoredAt: String? = nil) {
        self.kind = kind
        self.failure = failure
        self.createdAt = createdAt
        self.restoredAt = restoredAt
    }
}
