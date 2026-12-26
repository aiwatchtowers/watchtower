import Foundation
import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore

/// The recovery phrase Home card's per-install memory on a suite-scoped
/// `UserDefaults`.
@MainActor
final class RecoveryPhraseCardStoreTests: XCTestCase {
    private static let keyA = "0123456789abcdef0123456789abcdef"
    private static let keyB = "fedcba9876543210fedcba9876543210"

    private var suiteName = ""
    private var defaults = UserDefaults.standard

    override func setUp() async throws {
        suiteName = "RecoveryPhraseCardStoreTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suiteName)
    }

    private static func mac(_ keyID: String) -> DatabaseKeySidecar {
        DatabaseKeySidecar(format: 1, keyID: keyID, kind: .mac, createdAt: "2026-12-14T10:00:00Z", restoredAt: nil)
    }

    func testEmptyReadsAsNoKeyNotDismissed() {
        XCTAssertEqual(RecoveryPhraseCardStore(defaults: defaults).memory, RecoveryPhraseCardMemory())
    }

    func testNotNowPersistsAcrossStores() {
        let store = RecoveryPhraseCardStore(defaults: defaults)
        store.memory = RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: false)
        store.memory.dismissed = true
        let again = RecoveryPhraseCardStore(defaults: defaults)
        XCTAssertEqual(again.memory, RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: true))
        XCTAssertEqual(defaults.string(forKey: "home.recoveryPhraseCard.eligibleKeyID"), Self.keyA)
        XCTAssertEqual(defaults.object(forKey: "home.recoveryPhraseCard.dismissed") as? Bool, true)
    }

    func testWrongTypedValuesReadAsNilAndFalse() {
        defaults.set(42, forKey: "home.recoveryPhraseCard.eligibleKeyID")
        defaults.set("yes", forKey: "home.recoveryPhraseCard.dismissed")
        XCTAssertEqual(RecoveryPhraseCardStore(defaults: defaults).memory, RecoveryPhraseCardMemory())
    }

    func testSameKeyAgainKeepsTheMemory() {
        let store = RecoveryPhraseCardStore(defaults: defaults)
        store.memory = RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: true)
        store.memory.record(Self.mac(Self.keyA))
        XCTAssertEqual(RecoveryPhraseCardStore(defaults: defaults).memory,
                       RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: true))
    }

    func testDifferentKeyReplacesAndClearsDismissed() {
        let store = RecoveryPhraseCardStore(defaults: defaults)
        store.memory = RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: true)
        store.memory.record(Self.mac(Self.keyB))
        XCTAssertEqual(RecoveryPhraseCardStore(defaults: defaults).memory,
                       RecoveryPhraseCardMemory(eligibleKeyID: Self.keyB, dismissed: false))
    }
}
