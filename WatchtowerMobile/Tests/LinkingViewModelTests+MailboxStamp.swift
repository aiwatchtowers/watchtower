import Foundation
import WatchtowerE2ETesting
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

// MARK: - The mailbox stamp is no proof of data (#2771)

/// The removal check takes a heartbeat newer than the link as proof that the data written after the link reached the
/// replica. The hub's copy of its heartbeat stamp in this phone's mailbox proves nothing about the data zone: a merged
/// heartbeat counts by its DataZone stamp (`dataUpdatedAt`) only, and `AppRoot.checkLink` passes the DataZone record.
extension LinkingViewModelTests {
    /// A relinked phone's replica: its DataZone heartbeat from before the link, the Mac's mailbox stamp after it.
    private func mergedBeat(data: Date, mailbox: Date) -> HeartbeatPayload {
        HeartbeatPayload(
            updatedAt: mailbox, appVersion: "1.0", hubID: TestE2E.hubID.uuidString, macName: "Acme Mac", flavor: .default,
            lastPublishAt: data, lastRelayAt: data, relayBacklog: 0, accounts: [], enabledAt: data, ownerUser: "_owner-acme",
            sharing: .none, dataUpdatedAt: data)
    }

    func testMailboxStampNeverCountsAsDataAfterLink() async throws {
        let model = try await linkedModel(code())
        let hubID = TestE2E.hubID.uuidString
        let beat = mergedBeat(data: start.addingTimeInterval(-3_600), mailbox: start.addingTimeInterval(60))
        XCTAssertGreaterThan(beat.updatedAt, start, "the merged stamp is newer than the link")

        // No grant yet in the old replica, two checks 30 s apart.
        await model.evaluate(hubID: hubID, grant: nil, heartbeat: beat)
        clock.advance(by: LinkingViewModel.removalConfirmAfter)
        await model.evaluate(hubID: hubID, grant: nil, heartbeat: beat)

        XCTAssertEqual(host.row(hubID)?.state, .linked, "the Mac is not frozen")
        XCTAssertNil(host.row(hubID)?.grantMissingSince, "not even a first look: the data after the link is not here")
        XCTAssertTrue(host.markedRemoved.isEmpty)
        XCTAssertTrue(host.removals.isEmpty, "no saved chats wiped")
        XCTAssertNil(model.notice)
    }
}
