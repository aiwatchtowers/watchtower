import Foundation
import WatchtowerKit
import XCTest

/// An Inbox act's overlay across a lease move (spec §6.4, live link R5): the act went to the old holder, the lease
/// moved, the effect shows in the new holder's replica — the overlay settles from it; with no effect anywhere it
/// expires at 600 s (30 s after an `applied` echo), on a test clock.
final class AOHOverlayAcrossLeaseMoveTests: XCTestCase {
    private let tap = Date(timeIntervalSince1970: 50_000)

    func testSettlesFromTheNewHoldersSlice() {
        // Act while the primary held; the lease moved to the AOH, whose replica now shows the effect.
        let before = AOHTest.held(by: AOHTest.primary)
        XCTAssertEqual(AOHOverlayMatcher.verdict(createdAt: tap, echoAt: nil, now: tap + 2, workspace: before) { _ in false }, .pending)
        let after = AOHTest.held(by: AOHTest.aoh)
        XCTAssertEqual(
            AOHOverlayMatcher.verdict(createdAt: tap, echoAt: tap + 1, now: tap + 20, workspace: after) { $0 == AOHTest.aoh },
            .settled(hubID: AOHTest.aoh)
        )
        // The other way round, and while the lease is free between runs.
        XCTAssertEqual(
            AOHOverlayMatcher.verdict(
                createdAt: tap, echoAt: nil, now: tap + 20, workspace: AOHTest.free(lastWriter: AOHTest.aoh)
            ) { $0 == AOHTest.primary },
            .settled(hubID: AOHTest.primary)
        )
    }

    /// Both replicas show it (the old holder's last slice and the new one's): the holder side is named.
    func testTheHolderSideIsAskedFirst() {
        XCTAssertEqual(
            AOHOverlayMatcher.verdict(createdAt: tap, echoAt: nil, now: tap + 1, workspace: AOHTest.held(by: AOHTest.aoh)) { _ in true },
            .settled(hubID: AOHTest.aoh)
        )
    }

    func testExpiresAt600SecondsWithoutAnEcho() {
        let workspace = AOHTest.held(by: AOHTest.aoh)
        XCTAssertEqual(AOHOverlayMatcher.verdict(createdAt: tap, echoAt: nil, now: tap + 599, workspace: workspace) { _ in false }, .pending)
        XCTAssertEqual(AOHOverlayMatcher.verdict(createdAt: tap, echoAt: nil, now: tap + 600, workspace: workspace) { _ in false }, .expired)
        XCTAssertEqual(AOHOverlayMatcher.deadline(createdAt: tap, echoAt: nil), tap + 600)
    }

    func testAnEchoWithoutTheEffectLeavesAfter600Seconds() {
        let workspace = AOHTest.held(by: AOHTest.aoh)
        XCTAssertEqual(AOHOverlayMatcher.verdict(createdAt: tap, echoAt: tap + 10, now: tap + 609, workspace: workspace) { _ in false }, .pending)
        XCTAssertEqual(AOHOverlayMatcher.verdict(createdAt: tap, echoAt: tap + 10, now: tap + 610, workspace: workspace) { _ in false }, .expired)
        // After the echo the tower made the change: the wait runs from the echo, not from the tap (#2576).
        XCTAssertEqual(AOHOverlayMatcher.deadline(createdAt: tap, echoAt: tap + 590), tap + 1190)
        XCTAssertEqual(AOHOverlayMatcher.appliedWait, 600)
        XCTAssertEqual(AOHOverlayMatcher.expiry, 600)
    }
}
