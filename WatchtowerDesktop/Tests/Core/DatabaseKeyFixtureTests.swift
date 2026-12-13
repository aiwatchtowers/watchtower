import Foundation
import Security
import XCTest
@testable import WatchtowerCore

/// The Go↔Swift ECIES contract (spec §5.1, §10): Go wrote
/// `internal/dbkey/testdata/ecies_fixture.json`; Swift imports its in-memory
/// P-256 key, unwraps the blob with the same algorithm and must get the same
/// DB key. The independent check of Go's crypto, so a mismatch fails and is
/// never skipped. Generated test material; no Keychain is touched.
final class DatabaseKeyFixtureTests: XCTestCase {
    private struct Fixture: Decodable {
        let service: String
        let seTagPrefix: String
        let privateKeyX963Hex: String
        let wrappedHex: String
        let dbKeyHex: String
        let sidecar: DatabaseKeySidecar

        enum CodingKeys: String, CodingKey {
            case service
            case seTagPrefix = "se_tag_prefix"
            case privateKeyX963Hex = "private_key_x963_hex"
            case wrappedHex = "wrapped_hex"
            case dbKeyHex = "db_key_hex"
            case sidecar
        }
    }

    private func loadFixture() throws -> Fixture {
        let url = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()             // Tests/Core
            .deletingLastPathComponent()             // Tests
            .deletingLastPathComponent()             // WatchtowerDesktop
            .deletingLastPathComponent()             // repo root
            .appendingPathComponent("internal/dbkey/testdata/ecies_fixture.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    private static func hex(_ string: String) throws -> Data {
        let bytes = Array(string.utf8)
        guard bytes.count.isMultiple(of: 2) else { throw CocoaError(.coderInvalidValue) }
        var out = Data(capacity: bytes.count / 2)
        var index = 0
        while index < bytes.count {
            guard let pair = String(bytes: bytes[index..<index + 2], encoding: .utf8),
                  let byte = UInt8(pair, radix: 16) else {
                throw CocoaError(.coderInvalidValue)
            }
            out.append(byte)
            index += 2
        }
        return out
    }

    private static func importPrivateKey(_ x963: Data) throws -> SecKey {
        let attributes: [CFString: Any] = [
            kSecAttrKeyType: kSecAttrKeyTypeECSECPrimeRandom,
            kSecAttrKeyClass: kSecAttrKeyClassPrivate,
            kSecAttrKeySizeInBits: 256
        ]
        var error: Unmanaged<CFError>?
        guard let key = SecKeyCreateWithData(x963 as CFData, attributes as CFDictionary, &error) else {
            throw error.map { $0.takeRetainedValue() as Error } ?? CocoaError(.coderInvalidValue)
        }
        return key
    }

    func testUnwrapsGoWrappedKey() throws {
        let fixture = try loadFixture()
        let key = try Self.importPrivateKey(Self.hex(fixture.privateKeyX963Hex))
        let dbKey = try DatabaseKeyCrypto.unwrap(blob: Self.hex(fixture.wrappedHex), privateKey: key)
        XCTAssertEqual(dbKey, try Self.hex(fixture.dbKeyHex))
        XCTAssertEqual(dbKey.count, 32)
    }

    func testFixtureSidecarDecodes() throws {
        let fixture = try loadFixture()
        XCTAssertEqual(fixture.sidecar, DatabaseKeySidecar(format: 1, keyID: "88a6e178de29dcb615efc78ec4e8bf0e",
                                                           kind: .mac, createdAt: "2026-12-12T20:27:06Z",
                                                           restoredAt: nil))
    }

    func testFixtureNamesEqualDatabaseKeyNames() throws {
        let fixture = try loadFixture()
        XCTAssertEqual(fixture.service, DatabaseKeyNames.service)
        XCTAssertEqual(fixture.seTagPrefix, DatabaseKeyNames.seTagPrefix)
    }

    /// A blob the key refuses is key loss (Go's ErrUnwrapRejected → ErrKeyMissing).
    func testBlobUnderAnotherKeyIsKeyMissing() throws {
        let fixture = try loadFixture()
        var error: Unmanaged<CFError>?
        let attributes: [CFString: Any] = [
            kSecAttrKeyType: kSecAttrKeyTypeECSECPrimeRandom,
            kSecAttrKeySizeInBits: 256
        ]
        let other = try XCTUnwrap(SecKeyCreateRandomKey(attributes as CFDictionary, &error))
        XCTAssertThrowsError(try DatabaseKeyCrypto.unwrap(blob: Self.hex(fixture.wrappedHex), privateKey: other)) {
            XCTAssertEqual($0 as? DatabaseKeyFailure, .keyMissing)
        }
    }

    func testTamperedBlobIsKeyMissing() throws {
        let fixture = try loadFixture()
        let key = try Self.importPrivateKey(Self.hex(fixture.privateKeyX963Hex))
        var blob = try Self.hex(fixture.wrappedHex)
        blob[blob.count - 1] ^= 0x01
        XCTAssertThrowsError(try DatabaseKeyCrypto.unwrap(blob: blob, privateKey: key)) {
            XCTAssertEqual($0 as? DatabaseKeyFailure, .keyMissing)
        }
    }

    /// A blob cut short is refused the same way (OSStatus -50).
    func testShortBlobIsKeyMissing() throws {
        let fixture = try loadFixture()
        let key = try Self.importPrivateKey(Self.hex(fixture.privateKeyX963Hex))
        let blob = try Self.hex(fixture.wrappedHex).prefix(20)
        XCTAssertThrowsError(try DatabaseKeyCrypto.unwrap(blob: Data(blob), privateKey: key)) {
            XCTAssertEqual($0 as? DatabaseKeyFailure, .keyMissing)
        }
    }

    /// Go's TestUnwrapErr_Mapping: only (OSStatus domain, -50) is key loss.
    func testUnwrapFailureMapping() {
        let cases: [(String?, Int?, DatabaseKeyFailure)] = [
            (NSOSStatusErrorDomain, -50, .keyMissing),
            (nil, nil, .keychain(status: errSecInternalError)),
            ("CryptoTokenKit", -50, .keychain(status: -50)),
            ("com.apple.LocalAuthentication", -3, .keychain(status: -3)),
            (NSOSStatusErrorDomain, Int(errSecDecode), .keychain(status: errSecDecode)),
            (NSOSStatusErrorDomain, Int(errSecItemNotFound), .keychain(status: errSecItemNotFound)),
            (NSOSStatusErrorDomain, Int(errSecInteractionNotAllowed), .locked),
            (NSOSStatusErrorDomain, Int(errSecMissingEntitlement), .notThisBuild)
        ]
        for (domain, code, want) in cases {
            XCTAssertEqual(DatabaseKeyCrypto.unwrapFailure(domain: domain, code: code), want,
                           "\(domain ?? "nil") \(code.map(String.init) ?? "nil")")
        }
    }

    /// Go refuses an empty blob before Security sees it: errSecDecode, a
    /// Keychain error and never key loss.
    func testEmptyBlobIsKeychainError() throws {
        let fixture = try loadFixture()
        let key = try Self.importPrivateKey(Self.hex(fixture.privateKeyX963Hex))
        XCTAssertThrowsError(try DatabaseKeyCrypto.unwrap(blob: Data(), privateKey: key)) {
            XCTAssertEqual($0 as? DatabaseKeyFailure, .keychain(status: errSecDecode))
        }
    }
}
