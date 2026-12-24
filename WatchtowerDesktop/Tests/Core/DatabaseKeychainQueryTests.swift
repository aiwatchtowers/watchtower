import Foundation
import os
import Security
import XCTest
@testable import WatchtowerCore

/// The Desktop's Keychain queries, asserted on the dictionaries (spec §10):
/// the data protection keychain, never a prompt, our group and Go's item
/// names; the wrapped key's data, the Secure Enclave key's reference only.
final class DatabaseKeychainQueryTests: XCTestCase {
    private static let group = "TEAMID.com.watchtower.test"
    private static let keyID = "0123456789abcdef0123456789abcdef"

    func testBothQueriesNeverPromptAndUseTheDataProtectionKeychain() {
        for query in [wrappedQuery, seKeyQuery] {
            XCTAssertEqual(query[kSecUseDataProtectionKeychain as String] as? Bool, true)
            XCTAssertEqual(query[Self.authenticationUIKey] as? String, Self.authenticationUIFail)
            XCTAssertEqual(query[kSecAttrAccessGroup as String] as? String, Self.group)
            XCTAssertEqual(query[kSecMatchLimit as String] as? String, kSecMatchLimitOne as String)
            // No legacy ACL and no file-keychain reference.
            for legacy in [kSecAttrAccess, kSecMatchSearchList, kSecUseKeychain, kSecAttrAccessControl] {
                XCTAssertNil(query[legacy as String], "\(legacy)")
            }
        }
    }

    func testWrappedQueryAsksForTheDataOfGosItem() {
        let query = wrappedQuery
        XCTAssertEqual(query[kSecClass as String] as? String, kSecClassGenericPassword as String)
        XCTAssertEqual(query[kSecAttrService as String] as? String, DatabaseKeyNames.service)
        XCTAssertEqual(query[kSecAttrAccount as String] as? String, Self.keyID)
        XCTAssertEqual(query[kSecAttrSynchronizable as String] as? Bool, false)
        XCTAssertEqual(query[kSecReturnData as String] as? Bool, true)
        XCTAssertNil(query[kSecReturnRef as String])
        XCTAssertNil(query[kSecReturnAttributes as String])
    }

    func testSEKeyQueryAsksForAReferenceOnly() {
        let query = seKeyQuery
        XCTAssertEqual(query[kSecClass as String] as? String, kSecClassKey as String)
        XCTAssertEqual(query[kSecAttrApplicationTag as String] as? Data,
                       Data((DatabaseKeyNames.seTagPrefix + Self.keyID).utf8))
        XCTAssertEqual(query[kSecAttrKeyType as String] as? String, kSecAttrKeyTypeECSECPrimeRandom as String)
        XCTAssertEqual(query[kSecAttrKeyClass as String] as? String, kSecAttrKeyClassPrivate as String)
        XCTAssertEqual(query[kSecReturnRef as String] as? Bool, true)
        XCTAssertNil(query[kSecReturnData as String])
        XCTAssertNil(query[kSecReturnAttributes as String])
    }

    /// Go's `wt_dbkey_app_identifier`: the application identifier is the
    /// group, and a `keychain-access-groups` entitlement must list it.
    func testAccessGroupFromEntitlements() throws {
        let app = Self.group
        XCTAssertEqual(try SecItemDatabaseKeychain.accessGroup(applicationIdentifier: app, keychainAccessGroups: nil), app)
        XCTAssertEqual(try SecItemDatabaseKeychain.accessGroup(
            applicationIdentifier: app, keychainAccessGroups: ["other", app] as NSArray), app)
        let refused: [(Any?, Any?)] = [
            (nil, nil),
            ("", nil),
            (42, nil),
            (app, ["other"] as NSArray),
            (app, app) // not an array
        ]
        for (identifier, groups) in refused {
            XCTAssertThrowsError(try SecItemDatabaseKeychain.accessGroup(
                applicationIdentifier: identifier, keychainAccessGroups: groups)) { error in
                XCTAssertEqual(error as? DatabaseKeyFailure, .notThisBuild)
            }
        }

        // The backend reads exactly those two entitlements.
        let asked = OSAllocatedUnfairLock(initialState: [String]())
        let keychain = SecItemDatabaseKeychain(entitlement: { name in
            asked.withLock { $0.append(name) }
            return name == "com.apple.application-identifier" ? app as CFString : nil
        }, copyMatching: { _ in XCTFail("no SecItem call"); return (errSecItemNotFound, nil) })
        XCTAssertEqual(try keychain.accessGroup(), app)
        XCTAssertEqual(asked.withLock { $0 }, ["com.apple.application-identifier", "keychain-access-groups"])
    }

    // MARK: - Helpers

    private var wrappedQuery: [String: Any] {
        SecItemDatabaseKeychain.wrappedQuery(account: Self.keyID, group: Self.group)
    }

    private var seKeyQuery: [String: Any] {
        SecItemDatabaseKeychain.seKeyQuery(tag: DatabaseKeyNames.seTagPrefix + Self.keyID, group: Self.group)
    }

    /// The two deprecated constants' values (`u_AuthUI`, `u_AuthUIF`), read
    /// through a deprecated accessor so the test builds without a warning.
    private static var authenticationUIKey: String { deprecatedConstants.key }
    private static var authenticationUIFail: String { deprecatedConstants.fail }
}

private protocol AuthenticationUIValues {
    static var key: String { get }
    static var fail: String { get }
}

private enum DeprecatedConstantsImpl: AuthenticationUIValues {
    @available(macOS, deprecated: 11.0)
    static var key: String { kSecUseAuthenticationUI as String }
    @available(macOS, deprecated: 11.0)
    static var fail: String { kSecUseAuthenticationUIFail as String }
}

private let deprecatedConstants: AuthenticationUIValues.Type = DeprecatedConstantsImpl.self
