import Foundation
import WatchtowerKit
import WatchtowerSync
import XCTest

/// No workspace (plan Task 28): no lease record, a deleted zone, or a `removed/<aoh>` record make the model the
/// one hub left, the primary — every slice from it, refresh and resend as without an AOH, a pending overlay settles
/// from it only — and the removed AOH's hub is marked.
final class AOHNoLeaseRecordIsSingleHubTests: XCTestCase {
    private var cases: [(String, AOHWorkspace)] {
        [
            ("no lease record", AOHTest.workspace(.readable(lease: nil, removed: []))),
            ("zone gone", AOHTest.workspace(.gone)),
            // The removal wins over a lease record still naming the AOH (it may be rewritten after it).
            ("removed while the AOH held", AOHTest.held(by: AOHTest.aoh, removed: [AOHTest.aoh])),
            ("removed, then a failed zone read", AOHTest.workspace(.unavailable(removed: [AOHTest.aoh]))),
            ("removed, lease free", AOHTest.free(lastWriter: AOHTest.aoh, removed: [AOHTest.aoh])),
            ("removed, lease unreadable", AOHTest.unreadable(.unknownEpoch(9), removed: [AOHTest.aoh]))
        ]
    }

    func testEverySliceFromTheOneHub() {
        for (label, workspace) in cases {
            XCTAssertEqual(workspace.mode, .singleHub(AOHTest.primary), label)
            XCTAssertEqual(workspace.replicaHubIDs, [AOHTest.primary], label)
            for kind in SliceKind.allCases where !AOHSliceSource.perHubKinds.contains(kind) {
                XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: workspace), AOHTest.primary, "\(label) \(kind)")
            }
        }
    }

    func testRefreshAndResendAsToday() {
        for (label, workspace) in cases {
            XCTAssertEqual(AOHRefreshRoute(workspace), .asToday(hubID: AOHTest.primary), label)
            let tap = Date(timeIntervalSince1970: 1_000)
            for sentTo in [AOHTest.primary, AOHTest.aoh] {
                XCTAssertEqual(
                    AOHResendPolicy.decide(
                        refusalCode: "not_holder", triedHubIDs: [sentTo], workspace: workspace, createdAt: tap, now: tap + 5
                    ),
                    .settle, label
                )
            }
        }
    }

    func testPendingOverlaySettlesFromTheOneHubOnly() {
        let tap = Date(timeIntervalSince1970: 1_000)
        for (label, workspace) in cases {
            // The removed AOH's replica shows the effect: that settles nothing.
            XCTAssertEqual(
                AOHOverlayMatcher.verdict(createdAt: tap, echoAt: nil, now: tap + 5, workspace: workspace) { $0 == AOHTest.aoh },
                .pending, label
            )
            XCTAssertEqual(
                AOHOverlayMatcher.verdict(createdAt: tap, echoAt: nil, now: tap + 5, workspace: workspace) { $0 == AOHTest.primary },
                .settled(hubID: AOHTest.primary), label
            )
            XCTAssertEqual(
                AOHOverlayMatcher.verdict(createdAt: tap, echoAt: nil, now: tap + 600, workspace: workspace) { _ in false },
                .expired, label
            )
        }
    }

    func testRemovedFromTheWorkspaceMark() {
        XCTAssertTrue(AOHTest.workspace(.gone).isRemovedFromWorkspace(AOHTest.aoh))
        XCTAssertTrue(AOHTest.held(by: AOHTest.aoh, removed: [AOHTest.aoh]).isRemovedFromWorkspace(AOHTest.aoh))
        XCTAssertTrue(AOHTest.unreadable(.tampered, removed: [AOHTest.aoh]).isRemovedFromWorkspace(AOHTest.aoh))
        // A refused or failed zone read is no evidence: a freshly paired phone the host has not registered as a
        // reader yet must not offer "Forget".
        XCTAssertFalse(AOHTest.workspace(.unavailable(removed: [])).isRemovedFromWorkspace(AOHTest.aoh))
        XCTAssertEqual(AOHTest.workspace(.unavailable(removed: [])).seenRemovals, [])
        // A removal seen before stays through failed reads (`seenRemovals` carried forward): the removed host's
        // replica never counts again. A gone zone is a removal too.
        let seen: [(String, AOHWorkspace)] = [
            ("gone", AOHTest.workspace(.gone)),
            ("removed record", AOHTest.free(lastWriter: AOHTest.aoh, removed: [AOHTest.aoh])),
            ("removed, lease unreadable", AOHTest.unreadable(.unknownEpoch(9), removed: [AOHTest.aoh]))
        ]
        for (label, before) in seen {
            let failed = AOHTest.workspace(.unavailable(removed: before.seenRemovals))
            let failedAgain = AOHTest.workspace(.unavailable(removed: failed.seenRemovals))
            for workspace in [failed, failedAgain] {
                XCTAssertTrue(workspace.isRemovedFromWorkspace(AOHTest.aoh), label)
                XCTAssertEqual(workspace.replicaHubIDs, [AOHTest.primary], label)
            }
        }
        // No lease record yet (a link not finished): single hub, but nothing offers "Forget".
        XCTAssertFalse(AOHTest.workspace(.readable(lease: nil, removed: [])).isRemovedFromWorkspace(AOHTest.aoh))
        XCTAssertFalse(AOHTest.held(by: AOHTest.aoh).isRemovedFromWorkspace(AOHTest.aoh))
        // The primary is never removed, whatever a record names.
        XCTAssertFalse(AOHTest.held(by: AOHTest.primary, removed: [AOHTest.primary]).isRemovedFromWorkspace(AOHTest.primary))
        XCTAssertFalse(AOHTest.workspace(.gone).isRemovedFromWorkspace(AOHTest.primary))
    }

    /// A `removed/` record naming another host leaves this workspace as it is.
    func testARemovalOfAnotherHostChangesNothing() {
        let workspace = AOHTest.held(by: AOHTest.aoh, removed: ["other-hub"])
        XCTAssertEqual(workspace.mode, .held(by: AOHTest.aoh))
        XCTAssertFalse(workspace.isRemovedFromWorkspace(AOHTest.aoh))
    }

    /// A failed zone read: the primary serves and nothing is marked, but no evidence ends the workspace — an act
    /// the AOH applied still settles from its replica, and a `not_holder` waits for the next read.
    func testAnUnavailableZoneIsNoEvidence() {
        let workspace = AOHTest.workspace(.unavailable(removed: []))
        let tap = Date(timeIntervalSince1970: 1_000)
        XCTAssertEqual(workspace.mode, .singleHub(AOHTest.primary))
        XCTAssertEqual(AOHRefreshRoute(workspace), .asToday(hubID: AOHTest.primary))
        XCTAssertEqual(workspace.replicaHubIDs, [AOHTest.primary, AOHTest.aoh])
        XCTAssertEqual(
            AOHOverlayMatcher.verdict(createdAt: tap, echoAt: nil, now: tap + 5, workspace: workspace) { $0 == AOHTest.aoh },
            .settled(hubID: AOHTest.aoh)
        )
        XCTAssertEqual(
            AOHResendPolicy.decide(refusalCode: "not_holder", triedHubIDs: [AOHTest.primary], workspace: workspace, createdAt: tap, now: tap + 5),
            .recheckLease
        )
    }
}
