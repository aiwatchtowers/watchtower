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

    /// It went to iCloud after a Relay link: its route names no relay Mac, its slot is still taken.
    func testALinkedTowerThatWentToICloudFreesItsSlotToo() async {
        var record = LinkRecord(
            hubID: "hub-work", macName: "Work Mac", scope: .private, ownerName: "", userRecordName: "", nonce: "n",
            dataShareURL: nil, relayShareURL: nil, deviceID: TestE2E.deviceID.uuidString, linkedAt: Date()
        )
        record.setRelay(mac: linkedMac.deviceID)
        record.setCloudKit(left: nil)
        host.seed(record)
        model.host = host
        relay.slots = [linkedMac.deviceID]
        await model.manageAccountSlots()
        XCTAssertEqual(screen.rows.map(\.name), ["Work Mac"])

        await model.removeFromSlots(linkedMac.deviceID)

        XCTAssertEqual(host.removedHubIDs, ["hub-work"])
        XCTAssertEqual(relay.slots, [])
        XCTAssertEqual(model.relaySlots.macs, [])
    }

    /// An iCloud link whose move to Relay took a slot and has not ended (#3550).
    private func seedMovingTower() {
        var record = LinkRecord(
            hubID: "hub-work", macName: "Work Mac", scope: .private, ownerName: "", userRecordName: "", nonce: "n",
            dataShareURL: nil, relayShareURL: nil, deviceID: TestE2E.deviceID.uuidString, linkedAt: Date()
        )
        record.relayUpgrade = RelayUpgradeRecord(step: .addingSlot, macDeviceID: linkedMac.deviceID)
        host.seed(record)
        model.host = host
    }

    func testATowerMovingToRelayIsUnlinkedWhole() async {
        seedMovingTower()
        relay.slots = [linkedMac.deviceID, "m2"]
        await model.manageAccountSlots()
        XCTAssertEqual(screen.rows.map(\.name), ["Work Mac", "A tower not on this iPhone"])

        await model.removeFromSlots(linkedMac.deviceID)

        XCTAssertEqual(host.removedHubIDs, ["hub-work"], "the link goes, not only its slot")
        XCTAssertEqual(relay.slots, ["m2"])
        XCTAssertEqual(model.relaySlots.macs, ["m2"])
    }

    /// The unlink ended the link, then `remove_slot` failed: the slot's removal is kept for the next launch, and Try
    /// Again frees it now.
    func testAMovingTowersFailedSlotRemovalIsKeptAndTriedAgain() async {
        seedMovingTower()
        relay.slots = [linkedMac.deviceID]
        relay.fail("removeSlot", with: HostedRelayPairing.Refusal.unreachable)
        await model.manageAccountSlots()

        await model.removeFromSlots(linkedMac.deviceID)

        XCTAssertEqual(host.slotRemovals, [linkedMac.deviceID])
        XCTAssertEqual(screen.rows.map(\.name), ["Work Mac"])
        XCTAssertEqual(screen.rows.map(\.action), [.tryAgain])

        await model.removeFromSlots(linkedMac.deviceID)

        XCTAssertEqual(relay.slots, [])
        XCTAssertTrue(host.slotRemovals.isEmpty)
    }

    /// Two writers of one slot: a removal kept from an older link, and a move to Relay that names the same Mac. The
    /// link on this iPhone wins.
    func testAMovingTowerNamesItsMacSoAKeptRemovalLeavesItsSlot() async {
        seedMovingTower()
        relay.slots = [linkedMac.deviceID, "m2"]
        host.slotRemovals = [linkedMac.deviceID, "m2"]

        await model.retrySlotRemovals()

        XCTAssertEqual(relay.slots, [linkedMac.deviceID], "only the dead tower's slot goes")
        XCTAssertTrue(host.slotRemovals.isEmpty)
        XCTAssertEqual(relay.count("removeSlot"), 1)
    }

    /// The owner confirmed "It isn't linked on this iPhone"; the move to Relay named the Mac while the alert was open.
    func testARemovalConfirmedForAnUnlinkedTowerNeverUnlinksOne() async {
        model.host = host
        relay.slots = [linkedMac.deviceID]
        await model.manageAccountSlots()
        XCTAssertEqual(screen.rows.map(\.kind), [.unknown])

        seedMovingTower()
        await model.removeFromSlots(linkedMac.deviceID, confirmed: .unknown)

        XCTAssertTrue(host.removedHubIDs.isEmpty)
        XCTAssertEqual(relay.slots, [linkedMac.deviceID])
        XCTAssertNil(model.relaySlots.removing)
        XCTAssertEqual(screen.rows.map(\.kind), [.linkedHere(hubID: "hub-work")], "the row asks its own question now")

        await model.removeFromSlots(linkedMac.deviceID, confirmed: .linkedHere(hubID: "hub-work"))
        XCTAssertEqual(host.removedHubIDs, ["hub-work"])
        XCTAssertEqual(relay.slots, [])
    }

    /// The same after a failure: Try Again asks nothing, and its row kept the kind that was confirmed.
    func testATryAgainForAnUnlinkedTowerNeverUnlinksOne() async {
        model.host = host
        relay.slots = [linkedMac.deviceID]
        relay.fail("removeSlot", with: HostedRelayPairing.Refusal.unreachable)
        await model.manageAccountSlots()
        await model.removeFromSlots(linkedMac.deviceID, confirmed: .unknown)
        XCTAssertEqual(screen.rows.map(\.action), [.tryAgain])

        seedMovingTower()
        await model.removeFromSlots(linkedMac.deviceID, confirmed: .unknown)

        XCTAssertTrue(host.removedHubIDs.isEmpty)
        XCTAssertEqual(screen.rows.map(\.kind), [.linkedHere(hubID: "hub-work")])
        XCTAssertEqual(screen.rows.map(\.action), [.remove], "it asks again")
    }

    // MARK: - The account was deleted elsewhere (#3550)

    private let deleted = HostedRelayError.server(code: .accountDeleted, retryAfter: nil)

    func testAReadOfADeletedAccountRunsTheWipe() async {
        model.host = host
        var wipes = 0
        model.onRelayAccountDeleted = { [weak model] in
            wipes += 1
            await model?.dropRelayLinksInProgress()
        }
        relay.fail("accountState", with: deleted)

        await model.manageAccountSlots()

        await poll({ wipes == 1 }, "the wipe runs")
        await poll({ model.relaySlots == RelaySlotsState(managing: true) }, "the screen ends empty")
        XCTAssertEqual(screen.title, RelaySlotsModel.emptyTitle)
    }

    /// Manage Macs of a finishing link: the wipe takes the link, so its sheet closes (`finishing` nil) and offers nothing.
    func testAReadOfADeletedAccountClosesAFinishingLinksScreen() async {
        model.host = host
        model.onRelayAccountDeleted = { [weak model] in await model?.dropRelayLinksInProgress() }
        relay.fail("accountState", with: RelayRegistrationFailed(refusal: nil, cause: deleted))

        await model.manageSlots(for: "hub-work")

        await poll({ model.relaySlots == RelaySlotsState() }, "the wipe closes the screen")
    }

    /// The answer is of the account already wiped, not of one bought or restored since.
    func testADeletedAnswerFromBeforeAWipeWipesNothing() async {
        model.host = host
        var lateWipes = 0
        var wipes = 0
        model.onRelayAccountDeleted = { lateWipes += 1 }
        relay.fail("accountState", with: deleted, deleted)
        relay.park("accountState")
        let late = Task { await model.manageAccountSlots() }
        await poll({ relay.isParked("accountState") }, "the read runs")

        await model.dropRelayLinksInProgress()
        relay.release("accountState")
        await late.value
        XCTAssertEqual(model.relaySlots, RelaySlotsState(managing: true), "the late answer changes nothing")
        // A read sent after the wipe still wipes; the late one's would have been spawned, and run, before it.
        model.onRelayAccountDeleted = { wipes += 1 }
        await model.manageAccountSlots()

        await poll({ wipes == 1 }, "the later read's wipe runs")
        XCTAssertEqual(lateWipes, 0)
    }

    func testAFailedRegistrationSaysWhy() async {
        model.host = host
        relay.fail("accountState", with: RelayRegistrationFailed(refusal: .updateRequired))

        await model.manageAccountSlots()

        XCTAssertEqual(screen.title, "Update Watchtower to use Relay.")
        XCTAssertNotNil(screen.retryTitle)
    }

    func testAReadOfAClosedScreenDoesNotFillTheNextOne() async {
        model.host = host
        relay.slots = ["dead-mac"]
        relay.park("accountState")
        let first = Task { await model.manageAccountSlots() }
        await poll({ relay.isParked("accountState") }, "the first read runs")
        model.closeSlots()
        model.relaySlots = RelaySlotsState(loading: true, managing: true, read: UUID())
        let reopened = model.relaySlots

        relay.release("accountState")
        await first.value

        XCTAssertEqual(model.relaySlots, reopened)
    }

    func testAFailedReadForAFinishingLinkKeepsItsLinkOnTryAgain() async {
        model.host = host
        relay.slots = ["m1", "m2", "m3"]
        relay.fail("accountState", with: HostedRelayPairing.Refusal.unreachable)
        await model.manageSlots(for: "hub-work")
        XCTAssertNotNil(screen.retryTitle)

        await model.reloadSlots()

        XCTAssertEqual(model.relaySlots.finishing, "hub-work")
        XCTAssertFalse(model.relaySlots.managing)
        XCTAssertEqual(model.relaySlots.macs, ["m1", "m2", "m3"])
    }

    func testTheAccountsWipeEmptiesTheScreen() async {
        model.host = host
        relay.slots = ["dead-mac"]
        await model.manageAccountSlots()

        await model.dropRelayLinksInProgress()

        XCTAssertEqual(model.relaySlots, RelaySlotsState(managing: true))
        XCTAssertEqual(screen.title, RelaySlotsModel.emptyTitle)
    }

    /// The Unlink alert was open when the wipe landed.
    func testARemovalConfirmedAfterTheWipeDoesNothing() async {
        model.host = host
        relay.slots = ["dead-mac"]
        await model.manageAccountSlots()
        await model.dropRelayLinksInProgress()

        await model.removeFromSlots("dead-mac")

        XCTAssertEqual(relay.slots, ["dead-mac"])
        XCTAssertEqual(model.relaySlots, RelaySlotsState(managing: true))
    }

    func testAFailedReadOffersTryAgain() async {
        model.host = host
        relay.slots = ["dead-mac"]
        relay.fail("accountState", with: HostedRelayPairing.Refusal.unreachable)

        await model.manageAccountSlots()

        XCTAssertEqual(screen.title, "Couldn't reach Relay.")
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
