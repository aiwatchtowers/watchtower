import Foundation
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerRelayProto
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
    private var access: FakeLinkAccess!
    private var host: FakeLinkHost!
    private var clock: FakeLinkClock!
    private var relay: FakeRelayOps!
    private var model: LinkingViewModel!
    private var targets: [FakeLapseTarget] = []
    private var towers: RelayDeletionLinks!

    override func setUp() async throws {
        let keyStore = try InMemoryPhoneKeyStore(identity: TestE2E.deviceIdentity)
        log = LinkEventLog()
        access = FakeLinkAccess(log: log)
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
        relayLink.hubTransports = [TransportKind.relay.rawValue]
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

    func testRelayOnlyMacsAreTheRelayRoutes() async {
        let relayOnly = await towers.relayOnlyMacs()
        let onICloud = await towers.split().onICloud
        XCTAssertEqual(relayOnly, [workMac])
        XCTAssertEqual(onICloud, ["Studio Mac"])
    }

    /// A Mac on the relay that also offers iCloud (an iCloud link upgraded to Relay) is no relay-only Mac: it gets no
    /// farewell and is not unlinked, it lapses to iCloud. Its name is the iCloud Macs' (#3349).
    func testAMacWithAnICloudRouteIsNotRelayOnly() async {
        let upgradedHub = "3C1F0000-0000-4000-8000-000000000005"
        var upgraded = record(upgradedHub, name: "Home Mac")
        upgraded.setRelay(mac: RelayTestMac(seed: 12).deviceID)
        host.seed(upgraded)

        let relayOnly = await towers.relayOnlyMacs()
        let onICloud = await towers.split().onICloud
        XCTAssertEqual(relayOnly, [workMac], "the relay-only Mac still gets its farewell")
        XCTAssertEqual(onICloud, ["Studio Mac", "Home Mac"])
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
        link.hubTransports = [TransportKind.relay.rawValue]
        host.seed(link, state: .unlinkedByMac)

        let sent = await towers.sendFarewell(RelayDeletionMac(relayID: left.deviceID, name: "Old Mac"))
        XCTAssertTrue(sent)
        XCTAssertFalse(log.events.contains("seal farewell \(leftHub)"))
        let names = await towers.relayOnlyMacs().map(\.name)
        XCTAssertEqual(names, ["Work Mac", "Old Mac"], "its link goes in a wipe too")
    }

    func testUnlinkFreesTheSlotOnlyWhenAsked() async {
        relay.slots = [mac.deviceID]
        await towers.unlink(workMac, freeSlot: false)
        let left = await towers.relayOnlyMacs()
        XCTAssertEqual(left, [])
        XCTAssertEqual(relay.count("removeSlot"), 0)
        XCTAssertFalse(log.events.contains("seal farewell \(relayHub)"), "no farewell from an unlink")

        await towers.unlink(workMac, freeSlot: true)
        XCTAssertEqual(relay.count("removeSlot"), 1)
        XCTAssertTrue(relay.slots.isEmpty)
        XCTAssertEqual(clock.slept, 3, "the farewell's read pause first")
        XCTAssertTrue(host.slotRemovals.isEmpty)
    }

    /// On a Refused the told Mac's slot is freed after the farewell's read pause, the removal kept during it: a kill
    /// there frees the slot at the next launch (#3349).
    func testFreeingATalkedToSlotKeepsItDuringThePause() async throws {
        relay.slots = [mac.deviceID]
        clock.parked = true
        let unlink = Task { await towers.unlink(workMac, freeSlot: true) }
        try await waitUntil { self.clock.parks == 1 }
        XCTAssertEqual(host.slotRemovals, [mac.deviceID], "kept before the pause")
        XCTAssertEqual(relay.count("removeSlot"), 0, "not freed before the Mac read the farewell")
        unlink.cancel()
        await unlink.value
    }

    /// `ACCOUNT_DELETED` from a slot removal is the deletion's wipe, not a removal kept for the next launch.
    func testAccountDeletedFromASlotRemovalRunsTheWipe() async throws {
        var wipes = 0
        model.onRelayAccountDeleted = { wipes += 1 }
        relay.fail("removeSlot", with: HostedRelayError.server(code: .accountDeleted, retryAfter: nil))

        let freed = await model.removeRelaySlot(mac.deviceID, keepOnFailure: true)

        XCTAssertFalse(freed)
        try await waitUntil { wipes == 1 }
        XCTAssertTrue(host.slotRemovals.isEmpty, "nothing kept to retry")
    }

    /// A removal's `ACCOUNT_DELETED` answered after a wipe is the deleted account's, not one bought or restored since:
    /// it wipes nothing. A removal sent after the wipe still does.
    func testASlotRemovalAnsweredAfterAWipeWipesNothing() async throws {
        // Each removal's own counter: the late answer's wipe would be spawned before the second's, so it would have
        // run (main-actor jobs of one priority run in order) by the time the second's has.
        var lateWipes = 0
        var wipes = 0
        model.onRelayAccountDeleted = { lateWipes += 1 }
        let deleted = HostedRelayError.server(code: .accountDeleted, retryAfter: nil)
        relay.fail("removeSlot", with: deleted, deleted)
        relay.park("removeSlot")
        let late = Task { await model.removeRelaySlot(mac.deviceID, keepOnFailure: true) }
        try await waitUntil { self.relay.isParked("removeSlot") }

        await towers.dropLinksInProgress()
        relay.release("removeSlot")
        _ = await late.value
        model.onRelayAccountDeleted = { wipes += 1 }
        _ = await model.removeRelaySlot(mac.deviceID, keepOnFailure: true)

        try await waitUntil { wipes >= 1 }
        XCTAssertEqual(lateWipes, 0, "the answer from before the wipe wipes nothing")
        XCTAssertEqual(wipes, 1, "the removal sent after the wipe does")
    }

    /// Polls the main actor until `done`, at most 5 s.
    private func waitUntil(_ done: @escaping @MainActor () -> Bool) async throws {
        let deadline = Date().addingTimeInterval(5)
        while !done() {
            guard Date() < deadline else { return XCTFail("timed out") }
            await Task.yield()
        }
    }

    func testDropFarewellAndDropPending() async {
        host.resendSucceeds = false
        _ = await towers.sendFarewell(workMac)
        towers.dropFarewell(relayID: workMac.relayID)
        XCTAssertTrue(host.keptFarewells.isEmpty)

        _ = await towers.sendFarewell(workMac)
        host.slotRemovals = [mac.deviceID]
        towers.dropPending()
        XCTAssertTrue(host.keptFarewells.isEmpty)
        XCTAssertTrue(host.slotRemovals.isEmpty)
    }

    /// Each Mac on the relay is asked, then moved by a move that names the deletion; nothing else stamps it.
    func testLapseICloudMacsAsksOnlyTheOnesOnRelay() async throws {
        let onRelay = FakeLapseTarget(isOnRelay: true)
        let onICloud = FakeLapseTarget(isOnRelay: false)
        targets = [onRelay, onICloud]
        let saved = await towers.lapseICloudMacs(reason: RelayAccountDeletion.deletedReason, account: .some("_owner-acme"))
        XCTAssertTrue(saved)
        XCTAssertEqual(targets.map(\.lapses), [1, 0])
        XCTAssertEqual(onRelay.deletionMoves, [1], "moved once, after the lapse asked the Mac")
        XCTAssertEqual(targets.map(\.slotLosses), [0, 0], "no unstamped move")
        XCTAssertTrue(onICloud.deletionMoves.isEmpty)
    }

    /// A Mac with an iCloud route and no running session has no follower to move it: its saved route moves to iCloud,
    /// stamped by the deletion. A running session's row is its follower's; a relay-only row stays for the unlink.
    func testARowWithNoSessionMovesToICloud() async throws {
        let idleHub = "3C1F0000-0000-4000-8000-000000000005"
        let liveHub = "3C1F0000-0000-4000-8000-000000000007"
        let liveMac = RelayTestMac(seed: 14).deviceID
        var idle = record(idleHub, name: "Home Mac")
        idle.setRelay(mac: RelayTestMac(seed: 12).deviceID)
        host.seed(idle)
        var live = record(liveHub, name: "Lab Mac")
        live.setRelay(mac: liveMac)
        host.seed(live)
        targets = [FakeLapseTarget(isOnRelay: true, relayMacDeviceID: liveMac)]

        let saved = await towers.lapseICloudMacs(reason: RelayAccountDeletion.deletedReason, account: .some("_owner-acme"))
        XCTAssertTrue(saved)

        let links = Dictionary(uniqueKeysWithValues: host.linkedHubs().map { ($0.hubID, $0.link) })
        let moved = try XCTUnwrap(links[idleHub])
        XCTAssertEqual(moved.transport, .cloudKit)
        XCTAssertNil(moved.leftTransport, "no relay mailbox is left to drain")
        XCTAssertEqual(moved.switchedBy, RelayAccountDeletion.deletedReason)
        XCTAssertEqual(moved.switchedAt, clock.now())
        XCTAssertEqual(moved.relayActionsOwed, true, "its relay actions are owed the listing at its next open (C4)")
        XCTAssertEqual(links[liveHub]?.transport, .relay, "the running session's follower moves its own row")
        XCTAssertEqual(links[liveHub]?.relayActionsOwed, false)
        XCTAssertEqual(links[relayHub]?.transport, .relay, "a relay-only Mac is unlinked, not moved")
    }

    /// The rows the lapse moves are the ones the wipe's `split` counted as iCloud Macs, on that one read (M3): an
    /// iCloud account that changed since moves nothing else and is not read again.
    func testTheLapseMovesOnTheSplitsAccountRead() async throws {
        let idleHub = "3C1F0000-0000-4000-8000-000000000005"
        var idle = record(idleHub, name: "Home Mac")
        idle.setRelay(mac: RelayTestMac(seed: 12).deviceID)
        host.seed(idle)
        let split = await towers.split()
        XCTAssertTrue(split.onICloud.contains("Home Mac"))
        let asks = access.accountAsks
        access.userRecordNameValue = "_owner-other"

        let saved = await towers.lapseICloudMacs(reason: RelayAccountDeletion.deletedReason, account: split.account)

        XCTAssertTrue(saved)
        XCTAssertEqual(access.accountAsks, asks, "no second read of the account")
        let moved = try XCTUnwrap(host.linkedHubs().first { $0.hubID == idleHub }?.link)
        XCTAssertEqual(moved.transport, .cloudKit, "moved as the split counted it")
    }

    /// A confirmation's split that reads another account between the wipe's split and its lapse changes nothing: the
    /// lapse moves on the wipe's own read, which it is handed (F6); no read shared between the two is left to overwrite.
    func testAnOverlappingConfirmationReadDoesNotChangeTheLapse() async throws {
        let idleHub = "3C1F0000-0000-4000-8000-000000000005"
        var idle = record(idleHub, name: "Home Mac")
        idle.setRelay(mac: RelayTestMac(seed: 12).deviceID)
        host.seed(idle)
        let wipes = await towers.split()
        XCTAssertTrue(wipes.onICloud.contains("Home Mac"))
        access.userRecordNameValue = "_owner-other"
        let confirmation = await towers.split()
        XCTAssertFalse(confirmation.onICloud.contains("Home Mac"), "the second read counts it relay-only")

        let saved = await towers.lapseICloudMacs(reason: RelayAccountDeletion.deletedReason, account: wipes.account)

        XCTAssertTrue(saved)
        let moved = try XCTUnwrap(host.linkedHubs().first { $0.hubID == idleHub }?.link)
        XCTAssertEqual(moved.transport, .cloudKit, "moved as the wipe's split counted it")
    }

    /// A session that opened while the deletion awaited another one's lapse is asked too, and its row is its
    /// follower's: the pass with no session writes only rows with none at its own instant (C5).
    func testASessionOpenedDuringTheLapsesIsAskedAndItsRowIsNotWritten() async throws {
        let lateHub = "3C1F0000-0000-4000-8000-000000000005"
        let lateMac = RelayTestMac(seed: 12).deviceID
        var late = record(lateHub, name: "Home Mac")
        late.setRelay(mac: lateMac)
        host.seed(late)
        let first = FakeLapseTarget(isOnRelay: true, relayMacDeviceID: mac.deviceID)
        let opened = FakeLapseTarget(isOnRelay: true, relayMacDeviceID: lateMac)
        first.onLapse = { [weak self] in self?.targets.append(opened) }
        targets = [first]

        let saved = await towers.lapseICloudMacs(reason: RelayAccountDeletion.deletedReason, account: .some("_owner-acme"))

        XCTAssertTrue(saved)
        XCTAssertEqual(opened.lapses, 1, "the session that opened meanwhile was asked")
        XCTAssertEqual(opened.deletionMoves, [1])
        let row = try XCTUnwrap(host.linkedHubs().first { $0.hubID == lateHub }?.link)
        XCTAssertEqual(row.transport, .relay, "its follower moves it, not the pass")
        XCTAssertNil(row.switchedBy)
    }

    /// A session that opened while the wipe's split read the account is asked, and the pass does not write its row:
    /// the running set is read after the last await (C5).
    func testASessionOpenedDuringTheAccountReadIsNotOverwritten() async throws {
        let lateHub = "3C1F0000-0000-4000-8000-000000000005"
        let lateMac = RelayTestMac(seed: 12).deviceID
        var late = record(lateHub, name: "Home Mac")
        late.setRelay(mac: lateMac)
        host.seed(late)
        let opened = FakeLapseTarget(isOnRelay: true, relayMacDeviceID: lateMac)
        access.onIdentity = { [weak self] in self?.targets.append(opened) }
        let split = await towers.split()

        _ = await towers.lapseICloudMacs(reason: RelayAccountDeletion.deletedReason, account: split.account)

        XCTAssertEqual(opened.lapses, 1)
        let row = try XCTUnwrap(host.linkedHubs().first { $0.hubID == lateHub }?.link)
        XCTAssertEqual(row.transport, .relay, "its follower moves it, not the pass")
    }

    /// A reset's lapse stamps `resetReason`, on the sessions' moves and on the rows with none (I1).
    func testAResetsLapseStampsTheResetReason() async throws {
        let idleHub = "3C1F0000-0000-4000-8000-000000000005"
        var idle = record(idleHub, name: "Home Mac")
        idle.setRelay(mac: RelayTestMac(seed: 12).deviceID)
        host.seed(idle)
        let running = FakeLapseTarget(isOnRelay: true, relayMacDeviceID: mac.deviceID)
        targets = [running]

        _ = await towers.lapseICloudMacs(reason: RelayAccountDeletion.resetReason, account: .some("_owner-acme"))

        XCTAssertEqual(running.deletionReasons, [RelayAccountDeletion.resetReason])
        let moved = try XCTUnwrap(host.linkedHubs().first { $0.hubID == idleHub }?.link)
        XCTAssertEqual(moved.switchedBy, RelayAccountDeletion.resetReason)
    }

    /// A move with no session that was not saved answers false, so the wipe stays owed (C6).
    func testAMoveNotSavedAnswersFalse() async {
        let idleHub = "3C1F0000-0000-4000-8000-000000000005"
        var idle = record(idleHub, name: "Home Mac")
        idle.setRelay(mac: RelayTestMac(seed: 12).deviceID)
        host.seed(idle)
        host.routeWritesFail = true

        let saved = await towers.lapseICloudMacs(reason: RelayAccountDeletion.deletedReason, account: .some("_owner-acme"))

        XCTAssertFalse(saved)
    }

    /// The marker's told Macs are found by id whatever their iCloud route reads now (F2): one the account read now
    /// counts as moving is still the told one.
    func testMacsByRelayIDFindAToldMacOnAnyAccount() async {
        let upgradedHub = "3C1F0000-0000-4000-8000-000000000005"
        let homeID = RelayTestMac(seed: 12).deviceID
        var upgraded = record(upgradedHub, name: "Home Mac")
        upgraded.setRelay(mac: homeID)
        host.seed(upgraded)

        XCTAssertEqual(
            towers.macs(relayIDs: [homeID, mac.deviceID]),
            [workMac, RelayDeletionMac(relayID: homeID, name: "Home Mac")]
        )
        XCTAssertEqual(towers.macs(relayIDs: ["unknown"]), [])
    }

    /// A Mac on the relay whose iCloud route only the owner's Apple ID opens (paired over a Relay slot), with the phone
    /// on another account, has no iCloud to go to: the follower leaves it behind (`ownerAccountDecides`), so the deletion
    /// lists it as unlinked and the wipe unlinks it. On the owner's account it moves; an unreadable account counts as
    /// another, in one list only (F1: warn more, never less).
    func testAMacOnlyTheOwnersAccountOpensIsRelayOnlyOnAnotherAccount() async {
        let slotHub = "3C1F0000-0000-4000-8000-000000000006"
        let slotMac = RelayTestMac(seed: 13)
        var paired = LinkRecord(
            hubID: slotHub, macName: "Lab Mac", scope: .private, ownerName: "_owner-lab", userRecordName: "", nonce: "n",
            dataShareURL: nil, relayShareURL: nil, deviceID: identity.deviceID, linkedAt: clock.now()
        )
        paired.setRelay(mac: slotMac.deviceID)
        host.seed(paired)
        let lab = RelayDeletionMac(relayID: slotMac.deviceID, name: "Lab Mac")

        var relayOnly = await towers.relayOnlyMacs()
        var onICloud = await towers.split().onICloud
        XCTAssertEqual(relayOnly, [workMac, lab])
        XCTAssertEqual(onICloud, ["Studio Mac"])

        access.userRecordNameValue = "_owner-lab"
        relayOnly = await towers.relayOnlyMacs()
        onICloud = await towers.split().onICloud
        XCTAssertEqual(relayOnly, [workMac], "the owner's account follows it to iCloud")
        XCTAssertEqual(onICloud, ["Studio Mac", "Lab Mac"])

        access.status = .noAccount
        let unread = await towers.split()
        XCTAssertEqual(unread.relayOnly, [workMac, lab], "an unreadable account leaves it behind: it is unlinked")
        XCTAssertEqual(unread.onICloud, ["Studio Mac"], "and never listed as staying too")
    }

    /// A told Mac whose saved route moved to iCloud while the deletion waited is found by its relay id and its link
    /// goes: it dropped this phone (H3). No farewell goes over its iCloud route.
    func testAToldMacOnItsICloudRouteNowIsFoundAndUnlinked() async {
        let movedHub = "3C1F0000-0000-4000-8000-000000000007"
        let homeID = RelayTestMac(seed: 14).deviceID
        var moved = record(movedHub, name: "Home Mac")
        moved.setRelay(mac: homeID)
        moved.setCloudKit(left: nil)
        host.seed(moved)
        let home = RelayDeletionMac(relayID: homeID, name: "Home Mac")

        XCTAssertEqual(towers.macs(relayIDs: [homeID]), [home])
        let sent = await towers.sendFarewell(home)
        XCTAssertFalse(sent)
        XCTAssertFalse(log.events.contains("seal farewell \(movedHub)"))
        await towers.unlink(home, freeSlot: false)
        XCTAssertFalse(host.linkedHubs().contains { $0.hubID == movedHub }, "unlinked whatever its route")
    }
}
