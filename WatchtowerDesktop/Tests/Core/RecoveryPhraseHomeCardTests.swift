import Foundation
import XCTest
@testable import WatchtowerCore

/// The recovery phrase Home card's show rule (spec §8.1 "Home card", O7 (b)),
/// one case per condition.
final class RecoveryPhraseHomeCardTests: XCTestCase {
    private static let keyA = "0123456789abcdef0123456789abcdef"
    private static let keyB = "fedcba9876543210fedcba9876543210"

    private static func sidecar(
        _ kind: DatabaseKeySidecar.Kind = .mac,
        keyID: String = keyA,
        restoredAt: String? = nil
    ) -> DatabaseKeySidecar {
        DatabaseKeySidecar(format: 1, keyID: keyID, kind: kind, createdAt: "2026-12-14T10:00:00Z", restoredAt: restoredAt)
    }

    private static let eligible = RecoveryPhraseCardMemory(eligibleKeyID: keyA, dismissed: false)

    private func card(
        sidecar: DatabaseKeySidecar? = sidecar(),
        recovery: RecoveryFileState = .absent,
        onboardingDone: Bool = true,
        memory: RecoveryPhraseCardMemory = eligible
    ) -> RecoveryPhraseHomeCard? {
        RecoveryPhraseHomeCard.make(sidecar: sidecar, recovery: recovery, onboardingDone: onboardingDone, memory: memory)
    }

    func testShownForTheEligibleMacKeyWithNoFile() {
        let shown = card()
        XCTAssertEqual(shown?.text,
                       "Your Watchtower data is locked to this Mac. Create a recovery phrase so you can move it to a new Mac.")
        XCTAssertEqual(shown?.createButton, "Create Recovery Phrase…")
        XCTAssertEqual(shown?.notNowButton, "Not Now")
    }

    func testHiddenWithARecoveryFile() {
        for state in [RecoveryFileState.ready(createdAt: "2026-12-14T10:00:00Z"), .corrupt, .otherKey] {
            XCTAssertNil(card(recovery: state), "\(state)")
        }
    }

    func testHiddenOnARestoredInstall() {
        XCTAssertNil(card(sidecar: Self.sidecar(restoredAt: "2026-12-15T10:00:00Z")))
    }

    func testHiddenForDev() {
        XCTAssertNil(card(sidecar: Self.sidecar(.dev)))
    }

    func testHiddenForPlaintext() {
        XCTAssertNil(card(sidecar: nil))
    }

    /// A key onboarding did not mint (Stage 3 encrypts outside onboarding).
    func testHiddenForAnotherKey() {
        XCTAssertNil(card(sidecar: Self.sidecar(keyID: Self.keyB)))
    }

    func testHiddenWithNoEligibleKey() {
        XCTAssertNil(card(memory: RecoveryPhraseCardMemory()))
    }

    func testHiddenBeforeOnboardingIsDone() {
        XCTAssertNil(card(onboardingDone: false))
    }

    func testHiddenOnceDismissed() {
        XCTAssertNil(card(memory: RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: true)))
    }

    /// The memory follows the key onboarding left: a new `mac` key resets
    /// it, the same key or any other kind leaves it.
    func testRecordFollowsTheKey() {
        var memory = RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: true)
        memory.record(Self.sidecar())
        XCTAssertEqual(memory, RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: true), "same key")
        memory.record(Self.sidecar(.dev, keyID: Self.keyB))
        XCTAssertEqual(memory.eligibleKeyID, Self.keyA, "dev never qualifies")
        memory.record(nil)
        XCTAssertEqual(memory.eligibleKeyID, Self.keyA, "plaintext never qualifies")
        memory.record(Self.sidecar(keyID: Self.keyB))
        XCTAssertEqual(memory, RecoveryPhraseCardMemory(eligibleKeyID: Self.keyB, dismissed: false), "new key")
    }

    // MARK: - The key onboarding started with (spec §8.1 Stage 3 note)

    /// A finish on the key onboarding started with minted nothing: no record.
    func testRerunOnSameKeyRecordsNothing() {
        var memory = RecoveryPhraseCardMemory()
        memory.record(Self.sidecar(), startedWith: Self.keyA)
        XCTAssertEqual(memory, RecoveryPhraseCardMemory())
    }

    /// A key that is not the one onboarding started with was minted by it:
    /// none at the start (a new install, Start fresh), or another one.
    func testFinishWithKeyMintedDuringOnboardingRecords() {
        var memory = RecoveryPhraseCardMemory()
        memory.record(Self.sidecar(), startedWith: nil)
        XCTAssertEqual(memory, RecoveryPhraseCardMemory(eligibleKeyID: Self.keyA, dismissed: false), "no key at the start")

        memory.dismissed = true
        memory.record(Self.sidecar(keyID: Self.keyB), startedWith: Self.keyA)
        XCTAssertEqual(memory, RecoveryPhraseCardMemory(eligibleKeyID: Self.keyB, dismissed: false), "another key")
    }

    /// Stage 3 encrypted the install outside onboarding: a re-run of
    /// onboarding on that key never makes it eligible, so no card.
    func testRerunAfterStage3KeyNeverEligible() {
        var memory = RecoveryPhraseCardMemory()
        memory.record(Self.sidecar(), startedWith: Self.keyA)
        XCTAssertNil(memory.eligibleKeyID)
        XCTAssertNil(card(memory: memory))
    }
}
