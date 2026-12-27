import Security
import XCTest
@testable import WatchtowerCore

/// Only a lost key offers Start fresh; every "try later" failure offers a
/// retry (spec §8, §8.1). All six cases, both properties.
final class DatabaseKeyFailureTests: XCTestCase {
    func testOffersStartFresh() {
        let expected: [(DatabaseKeyFailure, Bool)] = [
            (.keyMissing, true), (.wrongKey, true), (.damaged, true),
            (.notThisBuild, false), (.locked, false), (.keychain(status: -26276), false), (.sidecarCorrupt, false),
            (.keyFileExposed, false)
        ]
        for (failure, offers) in expected {
            XCTAssertEqual(failure.offersStartFresh, offers, "\(failure)")
        }
    }

    func testOffersRetry() {
        let expected: [(DatabaseKeyFailure, Bool)] = [
            (.locked, true), (.keychain(status: -26276), true), (.sidecarCorrupt, true), (.keyFileExposed, true),
            (.keyMissing, false), (.wrongKey, false), (.damaged, false), (.notThisBuild, false)
        ]
        for (failure, offers) in expected {
            XCTAssertEqual(failure.offersRetry, offers, "\(failure)")
        }
    }

    /// Go's `statusErr` (`internal/dbkey/keychain_darwin.go`).
    func testKeychainStatusMapping() {
        XCTAssertEqual(DatabaseKeyFailure(keychainStatus: errSecInteractionNotAllowed), .locked)
        XCTAssertEqual(DatabaseKeyFailure(keychainStatus: errSecItemNotFound), .keyMissing)
        XCTAssertEqual(DatabaseKeyFailure(keychainStatus: errSecMissingEntitlement), .notThisBuild)
        XCTAssertEqual(DatabaseKeyFailure(keychainStatus: errSecAuthFailed), .keychain(status: errSecAuthFailed))
        XCTAssertEqual(DatabaseKeyFailure(keychainStatus: errSecDecode), .keychain(status: errSecDecode))
        XCTAssertFalse(DatabaseKeyFailure(keychainStatus: errSecUserCanceled).offersStartFresh)
    }

    func testNamesAreTheGoNames() {
        XCTAssertEqual(DatabaseKeyNames.service, "com.watchtower.dbkey")
        XCTAssertEqual(DatabaseKeyNames.seTagPrefix, "com.watchtower.dbkey.se.")
        XCTAssertEqual(DatabaseCacheSize.desktopKiB, 65_536)
        XCTAssertEqual(DatabaseKeyCopy.osStatusLine(-26276), "OSStatus -26276")
    }
}
