import Foundation
import WatchtowerKit
import XCTest

/// Pull to refresh routes by the lease (spec §6.4; the Swift side of Go's `TestAOHRefreshRoutingByLeaseState`):
/// a set holder → its tower; free with the AOH last → wake (a later phase; a Pi always holds the lease); free with the
/// primary last → the primary's mailbox.
final class AOHRefreshRoutingByLeaseStateTests: XCTestCase {
    func testTheThreeStates() {
        XCTAssertEqual(AOHRefreshRoute(AOHTest.held(by: AOHTest.aoh)), .tower(hubID: AOHTest.aoh))
        XCTAssertEqual(AOHRefreshRoute(AOHTest.held(by: AOHTest.primary)), .tower(hubID: AOHTest.primary))
        XCTAssertEqual(AOHRefreshRoute(AOHTest.free(lastWriter: AOHTest.aoh)), .wake(hubID: AOHTest.aoh))
        XCTAssertEqual(AOHRefreshRoute(AOHTest.free(lastWriter: AOHTest.primary)), .mailbox(hubID: AOHTest.primary))
    }

    /// The same three states, from the records the Go hosts seal.
    func testTheGoVectorStates() throws {
        let file = try AOHTest.json("internal/aoh/lease/testdata/lease_vectors_v1.json")
        let ring = AOHWorkspaceKeyRing([AOHTest.vectorKey()])
        var routes: [String: AOHRefreshRoute] = [:]
        for vector in try XCTUnwrap(file["records"] as? [[String: Any]]) {
            let sealed = try AOHTest.hex(try XCTUnwrap(vector["sealed"] as? String))
            let lease = try AOHLeaseRecord.open(sealed, ring: ring)
            routes[try XCTUnwrap(vector["case"] as? String)] = AOHRefreshRoute(AOHTest.workspace(.readable(lease: lease, removed: [])))
        }
        XCTAssertEqual(routes, [
            "held_by_aoh": .tower(hubID: AOHTest.aoh),
            "free_last_writer_aoh": .wake(hubID: AOHTest.aoh),
            "free_released_for_handback_by_aoh": .mailbox(hubID: AOHTest.primary),
            "free_last_writer_primary": .mailbox(hubID: AOHTest.primary),
            "held_by_primary_handback_requested": .tower(hubID: AOHTest.primary)
        ])
    }

    /// A free lease naming no last writer, or a hub the workspace does not know, never routes to a stranger.
    func testUnknownWritersFallBackToThePrimary() {
        XCTAssertEqual(AOHRefreshRoute(AOHTest.free(lastWriter: nil)), .mailbox(hubID: AOHTest.primary))
        XCTAssertEqual(AOHRefreshRoute(AOHTest.free(lastWriter: "other-hub")), .mailbox(hubID: AOHTest.primary))
        XCTAssertEqual(AOHRefreshRoute(AOHTest.held(by: "other-hub")), .asToday(hubID: AOHTest.primary))
    }

    /// The AOH released the lease for the primary's hand-back (Go `released_for_handback`): the primary takes it
    /// next, so refresh goes to the primary, not to a wake of the host that just let go.
    func testAHandbackReleaseRoutesToThePrimary() {
        XCTAssertEqual(
            AOHRefreshRoute(AOHTest.free(lastWriter: AOHTest.aoh, releasedForHandback: true)), .mailbox(hubID: AOHTest.primary)
        )
        XCTAssertEqual(
            AOHRefreshRoute(AOHTest.free(lastWriter: AOHTest.primary, releasedForHandback: true)), .mailbox(hubID: AOHTest.primary)
        )
    }

    /// A lease whose epoch's keybox has not arrived: the last lease the phone opened still routes, and the waiting
    /// line shows; with none known, the primary refreshes as today until it opens.
    func testWaitingForKey() {
        let known = AOHLeaseRecord(holder: AOHTest.aoh, epoch: 3, lastWriter: AOHTest.aoh)
        let waiting = AOHTest.unreadable(.unknownEpoch(4), lastKnown: known)
        XCTAssertTrue(waiting.isWaitingForKey)
        XCTAssertEqual(waiting.mode, .held(by: AOHTest.aoh))
        XCTAssertEqual(AOHRefreshRoute(waiting), .tower(hubID: AOHTest.aoh))

        let cold = AOHTest.unreadable(.unknownEpoch(4))
        XCTAssertTrue(cold.isWaitingForKey)
        XCTAssertEqual(cold.mode, .unreadable(.unknownEpoch(4)))
        XCTAssertEqual(AOHRefreshRoute(cold), .asToday(hubID: AOHTest.primary))
    }

    /// A tampered or malformed record is not a key wait: no waiting line, the last known lease is not trusted
    /// either, and the primary serves as today.
    func testABadRecordIsNotAKeyWait() {
        let known = AOHLeaseRecord(holder: AOHTest.aoh, epoch: 3, lastWriter: AOHTest.aoh)
        for error in [AOHPeerRecordError.tampered, .malformed] {
            let workspace = AOHTest.unreadable(error, lastKnown: known)
            XCTAssertFalse(workspace.isWaitingForKey)
            XCTAssertEqual(workspace.mode, .unreadable(error))
            XCTAssertEqual(AOHRefreshRoute(workspace), .asToday(hubID: AOHTest.primary))
            XCTAssertFalse(workspace.isRemovedFromWorkspace(AOHTest.aoh))
        }
    }
}
