import Foundation
import WatchtowerE2ETesting
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Macs' side of a relay account deletion over the link flow (#3349): which Macs are relay-only, a farewell kept
/// before it goes, the launch resend leaving it to the deletion, an unlink that frees the slot, and what `dropPending`
/// drops. The relay is `FakeRelayOps`, the app side `FakeLinkHost`.
@MainActor
final class RelayDeletionLinksTests: XCTestCase {
    private let identity = DeviceIdentity(
        deviceID: TestE2E.deviceID.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0"
    )
    private let relayHub = "07E40000-0000-4000-8000-000000000003"
    private let cloudHub = "5D0D1000-0000-4000-8000-000000000002"
    private let mac = RelayTestMac(seed: 9)

    private var log: LinkEventLog!
    private var host: FakeLinkHost!
    private var clock: FakeLinkClock!
    private var relay: FakeRelayOps!
    private var model: LinkingViewModel!
    private var targets: [FakeLapseTarget] = []
    private var towers: RelayDeletionLinks!

    override func setUp() async throws {
        let keyStore = try InMemoryPhoneKeyStore(identity: TestE2E.deviceIdentity)
        log = LinkEventLog()
        let access = FakeLinkAccess(log: log)
        access.userRecordNameValue = "_owner-acme"
        host = FakeLinkHost(log: log)
        host.keys = keyStore
        clock = FakeLinkClock(now: Date(timeIntervalSince1970: 1_800_000_000))
        relay = FakeRelayOps(clock: clock)
        model = LinkingViewModel(
            access: access, store: LinkStore(defaults: try makeDefaults()), identity: identity, keys: keyStore,
            clock: clock, relay: relay
        )
        model.host = host
        towers = RelayDeletionLinks(linking: model) { [weak self] in self?.targets ?? [] }

        var relayLink = record(relayHub, name: "Work Mac")
        relayLink.setRelay(mac: mac.deviceID)
        host.seed(relayLink)
        host.seed(record(cloudHub, name: "Studio Mac"))
    }

    private func record(_ hubID: String, name: String) -> LinkRecord {
        LinkRecord(
            hubID: hubID, macName: name, scope: .private, ownerName: "_owner-acme", userRecordName: "", nonce: "n",
            dataShareURL: nil, relayShareURL: nil, deviceID: identity.deviceID, linkedAt: clock.now()
        )
    }

    private var workMac: RelayDeletionMac { RelayDeletionMac(relayID: mac.deviceID, name: "Work Mac") }

    func testRelayOnlyMacsAreTheRelayRoutes() {
        XCTAssertEqual(towers.relayOnlyMacs(), [workMac])
        XCTAssertEqual(towers.iCloudMacs(), [RelayDeletionMac(relayID: cloudHub, name: "Studio Mac")])
    }

    /// The farewell is kept before it goes; while the deletion is pending the launch resend leaves it alone.
    func testLaunchResendSkipsDeletionFarewells() async {
        host.resendSucceeds = false
        let sent = await towers.sendFarewell(workMac)
        XCTAssertFalse(sent)
        XCTAssertEqual(host.keptFarewells.map(\.route), [.hostedRelay(macDeviceID: mac.deviceID)])
        XCTAssertEqual(log.events.filter { $0 == "resend \(relayHub)" }.count, 1)

        relay.deleting = true
        await model.retryFarewells()
        XCTAssertEqual(log.events.filter { $0 == "resend \(relayHub)" }.count, 1, "the deletion's own")
        XCTAssertEqual(host.keptFarewells.count, 1, "neither sent nor dropped")

        // The deletion sends it again: the kept one, not a second.
        host.resendSucceeds = true
        let again = await towers.sendFarewell(workMac)
        XCTAssertTrue(again)
        XCTAssertTrue(host.keptFarewells.isEmpty)
        XCTAssertEqual(log.events.filter { $0 == "seal farewell \(relayHub)" }.count, 1)
    }

    /// A Mac that unlinked this phone itself needs no word.
    func testMacThatLeftCountsAsTold() async {
        let leftHub = "2B9E0000-0000-4000-8000-000000000004"
        let left = RelayTestMac(seed: 11)
        var link = record(leftHub, name: "Old Mac")
        link.setRelay(mac: left.deviceID)
        host.seed(link, state: .unlinkedByMac)

        let sent = await towers.sendFarewell(RelayDeletionMac(relayID: left.deviceID, name: "Old Mac"))
        XCTAssertTrue(sent)
        XCTAssertFalse(log.events.contains("seal farewell \(leftHub)"))
        XCTAssertEqual(towers.relayOnlyMacs().map(\.name), ["Work Mac", "Old Mac"], "its link goes in a wipe too")
    }

    func testUnlinkFreesTheSlotOnlyWhenAsked() async {
        relay.slots = [mac.deviceID]
        await towers.unlink(workMac, freeSlot: false)
        XCTAssertEqual(towers.relayOnlyMacs(), [])
        XCTAssertEqual(relay.count("removeSlot"), 0)
        XCTAssertFalse(log.events.contains("seal farewell \(relayHub)"), "no farewell from an unlink")

        await towers.unlink(workMac, freeSlot: true)
        XCTAssertEqual(relay.count("removeSlot"), 1)
        XCTAssertTrue(relay.slots.isEmpty)
    }

    func testDropFarewellAndDropPending() async {
        host.resendSucceeds = false
        _ = await towers.sendFarewell(workMac)
        towers.dropFarewell(workMac)
        XCTAssertTrue(host.keptFarewells.isEmpty)

        _ = await towers.sendFarewell(workMac)
        host.slotRemovals = [mac.deviceID]
        towers.dropPending()
        XCTAssertTrue(host.keptFarewells.isEmpty)
        XCTAssertTrue(host.slotRemovals.isEmpty)
    }

    func testLapseICloudMacsAsksOnlyTheOnesOnRelay() async {
        targets = [FakeLapseTarget(isOnRelay: true), FakeLapseTarget(isOnRelay: false)]
        await towers.lapseICloudMacs()
        XCTAssertEqual(targets.map(\.lapses), [1, 0])
    }
}
