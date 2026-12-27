import Foundation
import os
import Security

/// The Keychain reads `DatabaseKeyStore` makes (spec §5.1). Every method
/// throws a `DatabaseKeyFailure`; a missing item is nil, never a failure, so
/// only the store decides what "missing" means.
package protocol DatabaseKeychain: Sendable {
    /// This build's Keychain access group, from its code-signing entitlements
    /// alone. A build without one throws `.notThisBuild`.
    func accessGroup() throws -> String
    /// The wrapped DB key stored under `account` (the key id), or nil.
    func wrapped(account: String, group: String) throws -> Data?
    /// The Secure Enclave private key tagged `tag`, or nil.
    func seKey(tag: String, group: String) throws -> SecKey?
}

/// `DatabaseKeychain` over Security.framework. Swift's twin of Go's
/// `dbkey.systemKeychain` read path: the data protection keychain, one access
/// group, never a prompt. It builds its own queries: the Kit's
/// `SecItemKeychainBackend` sets no `kSecUseAuthenticationUIFail`.
package struct SecItemDatabaseKeychain: DatabaseKeychain {
    /// A code-signing entitlement of this process, by name.
    package typealias Entitlement = @Sendable (String) -> CFTypeRef?
    /// `SecItemCopyMatching`: its status and its result.
    package typealias CopyMatching = @Sendable ([String: Any]) -> (OSStatus, CFTypeRef?)

    private let entitlement: Entitlement
    private let copyMatching: CopyMatching

    /// Tests inject both seams; the defaults read this process's entitlements
    /// and the real Keychain.
    package init(
        entitlement: @escaping Entitlement = Self.taskEntitlement,
        copyMatching: @escaping CopyMatching = Self.secItemCopyMatching
    ) {
        self.entitlement = entitlement
        self.copyMatching = copyMatching
    }

    package func accessGroup() throws -> String {
        try Self.accessGroup(
            applicationIdentifier: entitlement("com.apple.application-identifier"),
            keychainAccessGroups: entitlement("keychain-access-groups"))
    }

    package func wrapped(account: String, group: String) throws -> Data? {
        let (status, result) = copyMatching(Self.wrappedQuery(account: account, group: group))
        guard try Self.found(status) else { return nil }
        guard let data = result as? Data else { throw DatabaseKeyFailure.keychain(status: errSecDecode) }
        return data
    }

    package func seKey(tag: String, group: String) throws -> SecKey? {
        let (status, result) = copyMatching(Self.seKeyQuery(tag: tag, group: group))
        guard try Self.found(status) else { return nil }
        guard let result, CFGetTypeID(result) == SecKeyGetTypeID() else {
            throw DatabaseKeyFailure.keychain(status: errSecDecode)
        }
        return unsafeDowncast(result, to: SecKey.self)
    }

    /// True on success, false on `errSecItemNotFound`; any other status
    /// throws its failure (Go's `statusErr`).
    private static func found(_ status: OSStatus) throws -> Bool {
        switch status {
        case errSecSuccess: return true
        case errSecItemNotFound: return false
        default: throw DatabaseKeyFailure(keychainStatus: status)
        }
    }

    // MARK: - Queries

    /// Matches the wrapped key and returns its data (Go's
    /// `fetchOne(wrappedQueryAttrs(…), "kSecReturnData")`).
    package static func wrappedQuery(account: String, group: String) -> [String: Any] {
        var query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: DatabaseKeyNames.service,
            kSecAttrAccount as String: account,
            kSecAttrAccessGroup as String: group,
            kSecAttrSynchronizable as String: false,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne
        ]
        query.merge(noPrompt) { _, new in new }
        return query
    }

    /// Matches the Secure Enclave private key and returns its reference only
    /// (Go's `fetchOne(seKeyQueryAttrs(…), "kSecReturnRef")`).
    package static func seKeyQuery(tag: String, group: String) -> [String: Any] {
        var query: [String: Any] = [
            kSecClass as String: kSecClassKey,
            kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
            kSecAttrKeyClass as String: kSecAttrKeyClassPrivate,
            kSecAttrApplicationTag as String: Data(tag.utf8),
            kSecAttrAccessGroup as String: group,
            kSecReturnRef as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne
        ]
        query.merge(noPrompt) { _, new in new }
        return query
    }

    /// On every query: the data protection keychain only (never the file
    /// keychain) and no authentication UI, so a read fails with a status
    /// instead of showing a dialog.
    private static var noPrompt: [String: Any] {
        [
            kSecUseDataProtectionKeychain as String: true,
            authenticationUI.key: authenticationUI.fail
        ]
    }

    // MARK: - Entitlements

    /// Go's `wt_dbkey_app_identifier` rule: the application identifier is the
    /// group, and when `keychain-access-groups` exists it must list it.
    package static func accessGroup(applicationIdentifier: Any?, keychainAccessGroups: Any?) throws -> String {
        guard let app = applicationIdentifier as? String, !app.isEmpty else {
            throw DatabaseKeyFailure.notThisBuild
        }
        if let groups = keychainAccessGroups {
            guard let list = groups as? [Any], list.contains(where: { ($0 as? String) == app }) else {
                throw DatabaseKeyFailure.notThisBuild
            }
        }
        return app
    }

    package static let taskEntitlement: Entitlement = { name in
        guard let task = SecTaskCreateFromSelf(nil) else { return nil }
        return SecTaskCopyValueForEntitlement(task, name as CFString, nil)
    }

    package static let secItemCopyMatching: CopyMatching = { query in
        var result: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        return (status, result)
    }
}

/// `kSecUseAuthenticationUI` and `kSecUseAuthenticationUIFail`, deprecated
/// since macOS 11 with no replacement for "fail, never prompt" short of
/// LocalAuthentication (Go's backend uses the same pair). Read through a
/// protocol so the deprecation is stated once, here.
protocol AuthenticationUIConstants {
    static var key: String { get }
    static var fail: String { get }
}

private enum DeprecatedAuthenticationUI: AuthenticationUIConstants {
    @available(macOS, deprecated: 11.0)
    static var key: String { kSecUseAuthenticationUI as String }
    @available(macOS, deprecated: 11.0)
    static var fail: String { kSecUseAuthenticationUIFail as String }
}

let authenticationUI: AuthenticationUIConstants.Type = DeprecatedAuthenticationUI.self

/// Reads a workspace's database key (spec §5.1, §5.4). It never creates or
/// writes anything: only Go mints keys and writes the Keychain. A loaded key
/// is cached per workspace directory for the process's life; a failure is
/// never cached, so Try Again asks again.
package final class DatabaseKeyStore: Sendable {
    package static let shared = DatabaseKeyStore()

    private struct Cached {
        let keyID: String
        let key: Data
    }

    private let keychain: DatabaseKeychain
    private let cache = OSAllocatedUnfairLock(initialState: [String: Cached]())

    package init(keychain: DatabaseKeychain = SecItemDatabaseKeychain()) {
        self.keychain = keychain
    }

    /// The key that opens the database at `path`: nil for a plaintext or an
    /// absent file (the header decides, not the sidecar), else the key or a
    /// thrown `DatabaseKeyFailure`. A file that cannot be read throws its
    /// `POSIXError`: that is not a key failure.
    ///
    /// An unfinished one-time encryption (spec §6.3, §6.5, R9) is never key
    /// loss: no `dbkey.json` beside a `dbkey.json.pending` throws
    /// `.encryptionUnfinished`, and so does any key failure while a swap is
    /// not retired (`encryptionSwapped`). A key that loads there opens the
    /// file as usual: the next launch's step retires the swap.
    package func key(forDatabaseAt path: String) throws -> Data? {
        switch try DatabaseFileState.classify(path: path) {
        case .absent, .plaintext:
            return nil
        case .encrypted:
            let directory = Self.directory(of: path)
            let swapped = Self.encryptionSwapped(besideDatabaseAt: path)
            do {
                guard let sidecar = try DatabaseKeySidecar.read(directory: directory) else {
                    let pending = directory.appendingPathComponent(Self.pendingSidecarName).path
                    if FileManager.default.fileExists(atPath: pending) {
                        throw DatabaseKeyFailure.encryptionUnfinished(swapped: swapped)
                    }
                    throw DatabaseKeyFailure.keyMissing
                }
                return try key(for: sidecar, in: directory)
            } catch let failure as DatabaseKeyFailure {
                throw failure.duringEncryption(swapped: swapped)
            }
        }
    }

    /// Go's `dbkey` pending sidecar: written before the key is minted,
    /// renamed to `dbkey.json` once it is (spec §6.3 row 3).
    static let pendingSidecarName = DatabaseKeySidecar.fileName + ".pending"

    /// The files the one-time encryption swaps, beside each other in the
    /// workspace (Go's `dbencrypt.Files`).
    static let encryptedFiles = ["watchtower.db", "agentlog.db"]

    /// Whether a swap of the one-time encryption is not yet retired beside
    /// the database at `path` (spec §6.3): `<file>.encrypting` is plaintext
    /// while `<file>` is encrypted, for `path` itself or the workspace's
    /// other database. Reads the files' headers only, the temp transiently
    /// (it is retired and unlinked, so no descriptor may pin it); a file that
    /// cannot be read counts as not swapped.
    package static func encryptionSwapped(besideDatabaseAt path: String) -> Bool {
        let url = URL(fileURLWithPath: path)
        let directory = url.deletingLastPathComponent()
        let names = Set(encryptedFiles + [url.lastPathComponent])
        return names.contains { name in
            let file = directory.appendingPathComponent(name).path
            return (try? DatabaseFileState.classify(path: file)) == .encrypted
                && (try? DatabaseFileState.classifyTransient(path: file + ".encrypting")) == .plaintext
        }
    }

    /// The Settings line. An encrypted database whose sidecar is missing or
    /// damaged reports `.mac` (the kind a signed build makes) with the
    /// failure that says why.
    package func status(forDatabaseAt path: String) -> DatabaseKeyStatus {
        let sidecar = try? DatabaseKeySidecar.read(directory: Self.directory(of: path))
        var status = DatabaseKeyStatus(
            kind: sidecar?.kind == .dev ? .dev : .mac,
            createdAt: sidecar?.createdAt, restoredAt: sidecar?.restoredAt)
        do {
            if try key(forDatabaseAt: path) == nil { return DatabaseKeyStatus(kind: .plaintext) }
        } catch let failure as DatabaseKeyFailure {
            status.failure = failure
        } catch {
            // The database file itself could not be read: "couldn't read
            // its database key", with Try Again, and never key loss.
            status.failure = .keychain(status: errSecIO)
        }
        return status
    }

    private func key(for sidecar: DatabaseKeySidecar, in directory: URL) throws -> Data {
        let cached = cache.withLock { $0[directory.path] }
        if let cached, cached.keyID == sidecar.keyID { return cached.key }
        let key = try load(sidecar, in: directory)
        cache.withLock { $0[directory.path] = Cached(keyID: sidecar.keyID, key: key) }
        return key
    }

    private func load(_ sidecar: DatabaseKeySidecar, in directory: URL) throws -> Data {
        switch sidecar.kind {
        case .dev:
            // Any build reads a dev key: no entitlement check, no Keychain.
            return try Self.readDevKey(in: directory)
        case .mac:
            return try loadMacKey(keyID: sidecar.keyID)
        }
    }

    /// The entitlement first, so a build without one never reaches the
    /// Keychain: an unentitled read answers `errSecItemNotFound`, which
    /// would read as key loss.
    private func loadMacKey(keyID: String) throws -> Data {
        let group: String
        do {
            group = try keychain.accessGroup()
        } catch {
            throw DatabaseKeyFailure.notThisBuild
        }
        guard let blob = try Self.keychainCall({ try keychain.wrapped(account: keyID, group: group) }) else {
            throw DatabaseKeyFailure.keyMissing
        }
        let tag = DatabaseKeyNames.seTagPrefix + keyID
        guard let privateKey = try Self.keychainCall({ try keychain.seKey(tag: tag, group: group) }) else {
            throw DatabaseKeyFailure.keyMissing
        }
        let key = try DatabaseKeyCrypto.unwrap(blob: blob, privateKey: privateKey)
        // A wrong-sized key is a Keychain fault, never key loss (Go's load).
        guard key.count == Self.keyLength else { throw DatabaseKeyFailure.keychain(status: errSecDecode) }
        return key
    }

    /// Passes a `DatabaseKeyFailure` through; any other error is a Keychain
    /// error, never key loss.
    private static func keychainCall<T>(_ body: () throws -> T) throws -> T {
        do {
            return try body()
        } catch let failure as DatabaseKeyFailure {
            throw failure
        } catch {
            throw DatabaseKeyFailure.keychain(status: errSecInternalError)
        }
    }

    // MARK: - Dev key

    /// Go's `dbkey.DevKeyFile` and `dbkey.KeyLen`.
    static let devKeyFileName = "dbkey.dev"
    static let keyLength = 32

    /// Go's `readDevKey`: a missing file is key loss, a wrong size is a
    /// damaged sidecar; an unreadable file is a damaged sidecar too (Try
    /// Again, never Start fresh). It loads only a regular file that nobody but
    /// its owner can read or write (no symlink, FIFO, socket or folder), and
    /// checks the open file, so no other one can take its place in between.
    private static func readDevKey(in directory: URL) throws -> Data {
        let path = directory.appendingPathComponent(devKeyFileName).path
        let descriptor = open(path, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
        guard descriptor >= 0 else {
            switch errno {
            case ENOENT: throw DatabaseKeyFailure.keyMissing
            case ELOOP: throw DatabaseKeyFailure.keyFileExposed
            default:
                // A socket cannot be opened at all.
                var info = stat()
                let refused = lstat(path, &info) == 0 && info.st_mode & S_IFMT != S_IFREG
                throw refused ? DatabaseKeyFailure.keyFileExposed : .sidecarCorrupt
            }
        }
        defer { close(descriptor) }
        var info = stat()
        guard fstat(descriptor, &info) == 0 else { throw DatabaseKeyFailure.sidecarCorrupt }
        guard info.st_mode & S_IFMT == S_IFREG, info.st_mode & 0o077 == 0 else {
            throw DatabaseKeyFailure.keyFileExposed
        }
        guard info.st_size == Int64(keyLength) else { throw DatabaseKeyFailure.sidecarCorrupt }
        var key = Data(count: keyLength)
        let count = key.withUnsafeMutableBytes { read(descriptor, $0.baseAddress, keyLength) }
        guard count == keyLength else { throw DatabaseKeyFailure.sidecarCorrupt }
        return key
    }

    /// The workspace directory of `path`, one spelling per directory so the
    /// cache has one entry for each workspace.
    private static func directory(of path: String) -> URL {
        URL(fileURLWithPath: path).deletingLastPathComponent().standardizedFileURL
    }
}
