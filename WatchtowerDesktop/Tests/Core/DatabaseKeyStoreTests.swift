import Foundation
import Security
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// `DatabaseKeyStore` (spec §5.1, §5.4) on a fake `DatabaseKeychain`, and on
/// `SecItemDatabaseKeychain` with injected entitlements and
/// `SecItemCopyMatching`: no test touches the real Keychain. The Secure
/// Enclave stand-in is an in-memory P-256 key that is never stored.
final class DatabaseKeyStoreTests: XCTestCase {
    private static let keyID = "0123456789abcdef0123456789abcdef"
    private static let group = "TEAMID.com.watchtower.test"

    private var directory: URL!
    private var dbPath: String { directory.appendingPathComponent("watchtower.db").path }

    override func setUpWithError() throws {
        directory = URL(fileURLWithPath: try TestTempDirectories.make(prefix: "DatabaseKeyStoreTests-"))
    }

    override func tearDownWithError() throws {
        if let directory { try? FileManager.default.removeItem(at: directory) }
    }

    // MARK: - Cases

    func testPlaintextNeedsNoKeychain() throws {
        let keychain = FakeDatabaseKeychain()
        let store = DatabaseKeyStore(keychain: keychain)

        XCTAssertNil(try store.key(forDatabaseAt: dbPath), "an absent file opens without a key")
        try writePlaintextDatabase()
        // A sidecar beside a plaintext file does not make it encrypted.
        try writeSidecar(kind: "mac")
        XCTAssertNil(try store.key(forDatabaseAt: dbPath))
        XCTAssertEqual(keychain.calls, [])
    }

    func testMacReadsAndCaches() throws {
        let dbKey = Self.randomBytes(32)
        let keychain = try FakeDatabaseKeychain.holding(dbKey: dbKey, keyID: Self.keyID)
        let store = DatabaseKeyStore(keychain: keychain)
        try writeEncryptedDatabase()
        try writeSidecar(kind: "mac")

        XCTAssertEqual(try store.key(forDatabaseAt: dbPath), dbKey)
        XCTAssertEqual(keychain.calls, [
            "accessGroup", "wrapped:\(Self.keyID)@\(Self.group)",
            "seKey:\(DatabaseKeyNames.seTagPrefix)\(Self.keyID)@\(Self.group)"
        ])

        // Cached per directory: another spelling of the same path asks nothing.
        let otherSpelling = directory.path + "/./watchtower.db"
        XCTAssertEqual(try store.key(forDatabaseAt: otherSpelling), dbKey)
        XCTAssertEqual(try store.key(forDatabaseAt: dbPath), dbKey)
        XCTAssertEqual(keychain.calls.count, 3)

        // A sidecar naming another key id is not served from the cache.
        try writeSidecar(kind: "mac", keyID: String(repeating: "f", count: 32))
        XCTAssertThrowsError(try store.key(forDatabaseAt: dbPath)) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .keyMissing)
        }
    }

    func testNoEntitlementNeverQueries() throws {
        let keychain = FakeDatabaseKeychain()
        keychain.group = .failure(.notThisBuild)
        try writeEncryptedDatabase()
        try writeSidecar(kind: "mac")

        XCTAssertThrowsError(try DatabaseKeyStore(keychain: keychain).key(forDatabaseAt: dbPath)) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .notThisBuild)
        }
        XCTAssertEqual(keychain.calls, ["accessGroup"])

        // Through the real backend: no application identifier, no SecItem call.
        let copies = CopyMatchingRecorder()
        let unentitled = SecItemDatabaseKeychain(entitlement: { _ in nil }, copyMatching: copies.answer)
        XCTAssertThrowsError(try DatabaseKeyStore(keychain: unentitled).key(forDatabaseAt: dbPath)) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .notThisBuild)
        }
        XCTAssertEqual(copies.queries.count, 0)
    }

    /// Go's `statusErr` split, through `SecItemDatabaseKeychain`: only a
    /// missing item or SE key, or a blob the SE key refuses, is key loss.
    func testLockedNotFoundOtherMapping() throws {
        try writeEncryptedDatabase()
        try writeSidecar(kind: "mac")
        let seKey = try Self.makeInMemoryKey()
        let dbKey = Self.randomBytes(32)
        let blob = try Self.wrap(dbKey, for: seKey)

        typealias Answer = (OSStatus, CFTypeRef?)
        let found: Answer = (errSecSuccess, blob as CFData)
        let seFound: Answer = (errSecSuccess, seKey)
        let cases: [(String, wrapped: Answer, se: Answer, want: DatabaseKeyFailure)] = [
            ("wrapped locked", (errSecInteractionNotAllowed, nil), seFound, .locked),
            ("wrapped not found", (errSecItemNotFound, nil), seFound, .keyMissing),
            ("wrapped missing entitlement", (errSecMissingEntitlement, nil), seFound, .notThisBuild),
            ("wrapped other status", (errSecNotAvailable, nil), seFound, .keychain(status: errSecNotAvailable)),
            ("wrapped not data", (errSecSuccess, "text" as CFString), seFound, .keychain(status: errSecDecode)),
            ("SE key locked", found, (errSecInteractionNotAllowed, nil), .locked),
            ("SE key not found", found, (errSecItemNotFound, nil), .keyMissing),
            ("SE key missing entitlement", found, (errSecMissingEntitlement, nil), .notThisBuild),
            ("SE key other status", found, (errSecAuthFailed, nil), .keychain(status: errSecAuthFailed)),
            ("SE key not a key", found, (errSecSuccess, blob as CFData), .keychain(status: errSecDecode)),
            ("blob refused", found, (errSecSuccess, try Self.makeInMemoryKey()), .keyMissing),
            ("empty blob", (errSecSuccess, Data() as CFData), seFound, .keychain(status: errSecDecode)),
            ("short key", (errSecSuccess, try Self.wrap(Self.randomBytes(16), for: seKey) as CFData), seFound,
             .keychain(status: errSecDecode))
        ]
        for (name, wrapped, se, want) in cases {
            let copies = CopyMatchingRecorder(wrapped: wrapped, se: se)
            let store = DatabaseKeyStore(keychain: SecItemDatabaseKeychain(
                entitlement: Self.entitled, copyMatching: copies.answer))
            XCTAssertThrowsError(try store.key(forDatabaseAt: dbPath), name) { error in
                XCTAssertEqual(error as? DatabaseKeyFailure, want, name)
            }
        }

        // A failure is not cached: the next read that succeeds is served.
        let copies = CopyMatchingRecorder(wrapped: (errSecInteractionNotAllowed, nil), se: seFound)
        let store = DatabaseKeyStore(keychain: SecItemDatabaseKeychain(
            entitlement: Self.entitled, copyMatching: copies.answer))
        XCTAssertThrowsError(try store.key(forDatabaseAt: dbPath))
        copies.wrapped = found
        XCTAssertEqual(try store.key(forDatabaseAt: dbPath), dbKey)
        XCTAssertEqual(copies.queries.map { $0[kSecClass as String] as? String }, [
            kSecClassGenericPassword as String, kSecClassGenericPassword as String, kSecClassKey as String
        ])
    }

    func testDevKeyFile() throws {
        let store = DatabaseKeyStore(keychain: FakeDatabaseKeychain())
        try writeEncryptedDatabase()
        try writeSidecar(kind: "dev")

        XCTAssertThrowsError(try store.key(forDatabaseAt: dbPath), "no dbkey.dev") { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .keyMissing)
        }
        try Self.randomBytes(31).write(to: devKeyURL)
        XCTAssertThrowsError(try store.key(forDatabaseAt: dbPath), "a short dbkey.dev") { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .sidecarCorrupt)
        }
        let dbKey = Self.randomBytes(32)
        try dbKey.write(to: devKeyURL)
        XCTAssertEqual(try store.key(forDatabaseAt: dbPath), dbKey)
    }

    /// Spec §5.4: `swift run` opens its own dev workspace. The entitlement
    /// check is for `mac` sidecars only.
    func testDevKeyFileWithoutEntitlement() throws {
        let keychain = FakeDatabaseKeychain()
        keychain.group = .failure(.notThisBuild)
        try writeEncryptedDatabase()
        try writeSidecar(kind: "dev")
        let dbKey = Self.randomBytes(32)
        try dbKey.write(to: devKeyURL)

        XCTAssertEqual(try DatabaseKeyStore(keychain: keychain).key(forDatabaseAt: dbPath), dbKey)
        XCTAssertEqual(keychain.calls, [])
    }

    func testEncryptedWithoutSidecarIsKeyMissing() throws {
        let keychain = FakeDatabaseKeychain()
        let store = DatabaseKeyStore(keychain: keychain)
        try writeEncryptedDatabase()

        XCTAssertThrowsError(try store.key(forDatabaseAt: dbPath)) { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .keyMissing)
        }
        try Data("{not json".utf8).write(to: directory.appendingPathComponent(DatabaseKeySidecar.fileName))
        XCTAssertThrowsError(try store.key(forDatabaseAt: dbPath), "a damaged sidecar") { error in
            XCTAssertEqual(error as? DatabaseKeyFailure, .sidecarCorrupt)
        }
        XCTAssertEqual(keychain.calls, [])
    }

    func testStatusPerKind() throws {
        let dbKey = Self.randomBytes(32)
        let keychain = try FakeDatabaseKeychain.holding(dbKey: dbKey, keyID: Self.keyID)

        // Plaintext (and absent): no key, no dates, no Keychain.
        XCTAssertEqual(DatabaseKeyStore(keychain: keychain).status(forDatabaseAt: dbPath),
                       DatabaseKeyStatus(kind: .plaintext))
        try writePlaintextDatabase()
        XCTAssertEqual(DatabaseKeyStore(keychain: keychain).status(forDatabaseAt: dbPath),
                       DatabaseKeyStatus(kind: .plaintext))
        XCTAssertEqual(keychain.calls, [])

        // mac, loaded; restored_at copied.
        try writeEncryptedDatabase()
        try writeSidecar(kind: "mac", restoredAt: "2026-12-14T10:00:00Z")
        XCTAssertEqual(DatabaseKeyStore(keychain: keychain).status(forDatabaseAt: dbPath), DatabaseKeyStatus(
            kind: .mac, failure: nil, createdAt: "2026-12-01T09:00:00Z", restoredAt: "2026-12-14T10:00:00Z"))

        // mac, failing.
        keychain.wrappedResult = .failure(.locked)
        XCTAssertEqual(DatabaseKeyStore(keychain: keychain).status(forDatabaseAt: dbPath), DatabaseKeyStatus(
            kind: .mac, failure: .locked, createdAt: "2026-12-01T09:00:00Z", restoredAt: "2026-12-14T10:00:00Z"))

        // dev.
        try writeSidecar(kind: "dev")
        try dbKey.write(to: devKeyURL)
        XCTAssertEqual(DatabaseKeyStore(keychain: keychain).status(forDatabaseAt: dbPath),
                       DatabaseKeyStatus(kind: .dev, createdAt: "2026-12-01T09:00:00Z"))

        // Encrypted with no sidecar: the failure says why.
        try FileManager.default.removeItem(at: directory.appendingPathComponent(DatabaseKeySidecar.fileName))
        XCTAssertEqual(DatabaseKeyStore(keychain: keychain).status(forDatabaseAt: dbPath),
                       DatabaseKeyStatus(kind: .mac, failure: .keyMissing))
    }

    // MARK: - Files

    private var devKeyURL: URL { directory.appendingPathComponent("dbkey.dev") }

    private func writePlaintextDatabase() throws {
        try (Data("SQLite format 3\0".utf8) + Data(count: 4080)).write(to: URL(fileURLWithPath: dbPath))
    }

    private func writeEncryptedDatabase() throws {
        var bytes = Self.randomBytes(4096)
        bytes[0] = 0x72 // never the SQLite header
        try bytes.write(to: URL(fileURLWithPath: dbPath))
    }

    private func writeSidecar(kind: String, keyID: String = keyID, restoredAt: String? = nil) throws {
        var object: [String: Any] = ["format": 1, "key_id": keyID, "kind": kind, "created_at": "2026-12-01T09:00:00Z"]
        object["restored_at"] = restoredAt
        try JSONSerialization.data(withJSONObject: object)
            .write(to: directory.appendingPathComponent(DatabaseKeySidecar.fileName))
    }

    // MARK: - Keys

    fileprivate static let entitled: SecItemDatabaseKeychain.Entitlement = { name in
        name == "com.apple.application-identifier" ? group as CFString : nil
    }

    fileprivate static func randomBytes(_ count: Int) -> Data {
        Data((0..<count).map { _ in UInt8.random(in: .min ... .max) })
    }

    /// A P-256 private key that lives only in memory: the Secure Enclave
    /// key's stand-in.
    fileprivate static func makeInMemoryKey() throws -> SecKey {
        let attributes: [String: Any] = [
            kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
            kSecAttrKeySizeInBits as String: 256,
            kSecAttrIsPermanent as String: false
        ]
        var error: Unmanaged<CFError>?
        guard let key = SecKeyCreateRandomKey(attributes as CFDictionary, &error) else {
            throw error!.takeRetainedValue() as Error // swiftlint:disable:this force_unwrapping
        }
        return key
    }

    fileprivate static func wrap(_ plain: Data, for privateKey: SecKey) throws -> Data {
        let publicKey = try XCTUnwrap(SecKeyCopyPublicKey(privateKey))
        var error: Unmanaged<CFError>?
        guard let blob = SecKeyCreateEncryptedData(publicKey, DatabaseKeyCrypto.algorithm, plain as CFData, &error) else {
            throw error!.takeRetainedValue() as Error // swiftlint:disable:this force_unwrapping
        }
        return blob as Data
    }
}

/// An in-memory `DatabaseKeychain` that records every call.
private final class FakeDatabaseKeychain: DatabaseKeychain, @unchecked Sendable {
    private let lock = NSLock()
    private var recorded: [String] = []
    var group: Result<String, DatabaseKeyFailure> = .success("TEAMID.com.watchtower.test")
    var wrappedResult: Result<Data?, DatabaseKeyFailure> = .success(nil)
    var seKeyResult: Result<SecKey?, DatabaseKeyFailure> = .success(nil)
    var keyID = ""

    var calls: [String] { lock.withLock { recorded } }

    /// A keychain whose items open to `dbKey` under `keyID`.
    static func holding(dbKey: Data, keyID: String) throws -> FakeDatabaseKeychain {
        let keychain = FakeDatabaseKeychain()
        let seKey = try DatabaseKeyStoreTests.makeInMemoryKey()
        keychain.keyID = keyID
        keychain.wrappedResult = .success(try DatabaseKeyStoreTests.wrap(dbKey, for: seKey))
        keychain.seKeyResult = .success(seKey)
        return keychain
    }

    private func record(_ call: String) { lock.withLock { recorded.append(call) } }

    func accessGroup() throws -> String {
        record("accessGroup")
        return try group.get()
    }

    func wrapped(account: String, group: String) throws -> Data? {
        record("wrapped:\(account)@\(group)")
        return account == keyID ? try wrappedResult.get() : nil
    }

    func seKey(tag: String, group: String) throws -> SecKey? {
        record("seKey:\(tag)@\(group)")
        return tag == DatabaseKeyNames.seTagPrefix + keyID ? try seKeyResult.get() : nil
    }
}

/// `SecItemCopyMatching`'s stand-in: answers by the query's class and keeps
/// every query.
private final class CopyMatchingRecorder: @unchecked Sendable {
    private let lock = NSLock()
    private var recorded: [[String: Any]] = []
    var wrapped: (OSStatus, CFTypeRef?)
    var se: (OSStatus, CFTypeRef?)

    init(wrapped: (OSStatus, CFTypeRef?) = (errSecItemNotFound, nil), se: (OSStatus, CFTypeRef?) = (errSecItemNotFound, nil)) {
        self.wrapped = wrapped
        self.se = se
    }

    var queries: [[String: Any]] { lock.withLock { recorded } }

    var answer: SecItemDatabaseKeychain.CopyMatching {
        { [self] query in
            lock.withLock { recorded.append(query) }
            return (query[kSecClass as String] as? String) == (kSecClassKey as String) ? se : wrapped
        }
    }
}
