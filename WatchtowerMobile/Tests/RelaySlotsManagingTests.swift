import Foundation
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The slots screen opened from the Relay card at any count (#3548): a tower not on this iPhone goes with 1 of 3 taken,
/// a failed read says so, and an answer that comes after the screen closed changes nothing.
@MainActor
final class RelaySlotsManagingTests: XCTestCase {
    private let linkedMac = RelayTestMac(seed: 9)
    private var host: FakeLinkHost!
    private var relay: FakeRelayOps!
    private var model: LinkingViewModel!

    override func setUp() async throws {
        let log = LinkEventLog()
        let clock = FakeLinkClock(now: Date(timeIntervalSince1970: 1_800_000_000))
        let keys = try InMemoryPhoneKeyStore(identity: TestE2E.deviceIdentity)
        host = FakeLinkHost(log: log)
        host.keys = keys
        relay = FakeRelayOps(clock: clock)
        model = LinkingViewModel(
            access: FakeLinkAccess(log: log), store: LinkStore(defaults: try makeDefaults()),
            identity: DeviceIdentity(
                deviceID: TestE2E.deviceID.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0"
            ),
            keys: keys, clock: clock, relay: relay
        )
    }

    private var screen: RelaySlotsModel {
        RelaySlotsModel(state: model.relaySlots, links: model.links, promoted: model.promotedLinks)
    }

    private func poll(_ condition: () -> Bool, _ what: String) async {
        for _ in 0 ..< 10_000 where !condition() { await Task.yield() }
        XCTAssertTrue(condition(), what)
    }

    func testADeadTowerGoesWithOneOfThreeTakenAndNoLinkOnThisIPhone() async {
        model.host = host
        relay.slots = ["dead-mac"]

        await model.manageAccountSlots()

        XCTAssertEqual(screen.rows.map(\.name), ["A tower not on this iPhone"])
        await model.removeFromSlots("dead-mac")

        XCTAssertEqual(relay.slots, [])
        XCTAssertTrue(host.removedHubIDs.isEmpty, "no local link to end")
        XCTAssertEqual(relay.count("open"), 0, "no link goes on after it")
        XCTAssertEqual(model.phase, .idle)
        XCTAssertTrue(model.relaySlots.managing, "the screen stays")
        XCTAssertEqual(screen.title, RelaySlotsModel.emptyTitle)
    }

    func testALinkedTowerIsUnlinkedWhole() async {
        var record = LinkRecord(
            hubID: "hub-work", macName: "Work Mac", scope: .private, ownerName: "", userRecordName: "", nonce: "n",
            dataShareURL: nil, relayShareURL: nil, deviceID: TestE2E.deviceID.uuidString, linkedAt: Date()
        )
        record.setRelay(mac: linkedMac.deviceID)
        host.seed(record)
        model.host = host
        relay.slots = [linkedMac.deviceID, "m2"]
        await model.manageAccountSlots()

        await model.removeFromSlots(linkedMac.deviceID)

        XCTAssertEqual(host.removedHubIDs, ["hub-work"])
        XCTAssertEqual(relay.slots, ["m2"])
        XCTAssertEqual(model.relaySlots.macs, ["m2"])
    }

    func testAFailedReadOffersTryAgain() async {
        model.host = host
        relay.slots = ["dead-mac"]
        relay.fail("accountState", with: HostedRelayPairing.Refusal.unreachable)

        await model.manageAccountSlots()

        XCTAssertEqual(screen.title, RelaySlotsModel.unreadTitle)
        XCTAssertFalse(screen.isLoading)

        await model.reloadSlots()

        XCTAssertNil(screen.retryTitle)
        XCTAssertTrue(model.relaySlots.managing)
        XCTAssertEqual(model.relaySlots.macs, ["dead-mac"])
    }

    func testAFailedRemovalKeepsTheTowerWithTryAgain() async {
        model.host = host
        relay.slots = ["dead-mac"]
        relay.fail("removeSlot", with: HostedRelayPairing.Refusal.unreachable)
        await model.manageAccountSlots()

        await model.removeFromSlots("dead-mac")

        XCTAssertEqual(screen.rows.map(\.action), [.tryAgain])
        await model.removeFromSlots("dead-mac")
        XCTAssertEqual(relay.slots, [])
    }

    func testAReadThatAnswersAfterCloseChangesNothing() async {
        model.host = host
        relay.slots = ["dead-mac"]
        relay.park("accountState")
        let opening = Task { await model.manageAccountSlots() }
        await poll({ relay.isParked("accountState") }, "the read runs")

        model.closeSlots()
        relay.release("accountState")
        await opening.value

        XCTAssertEqual(model.relaySlots, RelaySlotsState())
    }

    func testARemovalThatFailsAfterCloseChangesNothing() async {
        model.host = host
        relay.slots = ["dead-mac"]
        await model.manageAccountSlots()
        relay.park("removeSlot")
        relay.fail("removeSlot", with: HostedRelayPairing.Refusal.unreachable)
        let removal = Task { await model.removeFromSlots("dead-mac") }
        await poll({ relay.isParked("removeSlot") }, "the removal runs")

        await model.manageAccountSlots()
        XCTAssertEqual(model.relaySlots.removing, "dead-mac", "opened again: the running removal keeps its row")

        model.closeSlots()
        relay.release("removeSlot")
        await removal.value

        XCTAssertEqual(model.relaySlots, RelaySlotsState())
    }
}
