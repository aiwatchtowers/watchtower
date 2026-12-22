import Foundation
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerRelayProto
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The relay account deletion in the app's root (#3349): built with the account center, resumed when the app becomes
/// active, and reached by the `ACCOUNT_DELETED` of the push registration and of a slot removal. The root is the
/// transport follower's `Bed` over `FakeHostedRelay`.
@MainActor
final class RelayAccountDeletionWiringTests: XCTestCase {
    private let token = Data([0x00, 0xAB, 0x12, 0xFF])

    private func wired() async throws -> (Bed, RelayAccountDeletion) {
        let bed = try await Bed.make(self, on: .relay)
        bed.root.wireRelayAccount { FakeSubscriptionStore() }
        return (bed, try XCTUnwrap(bed.root.env.relayDeletion))
    }

    private func wiped(_ deletion: RelayAccountDeletion) -> Bool {
        if case .deleted = deletion.state { return true }
        return false
    }

    func testTheDeletionIsBuiltWithTheAccountCenter() async throws {
        let (bed, deletion) = try await wired()
        XCTAssertTrue(deletion.center === bed.root.env.relayAccount)
        XCTAssertNotNil(bed.root.linking.onRelayAccountDeleted, "a slot removal's ACCOUNT_DELETED reaches it")
    }

    /// A marker an earlier run left goes on when the app becomes active: the call, then the wipe. The center's own
    /// read stays off while the marker is set, so the resume is the one that deletes.
    func testBecomingActiveResumesAPendingDeletion() async throws {
        let (bed, deletion) = try await wired()
        try bed.rootRelay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: Date(), origin: bed.fake.origin, toldMacs: [bed.mac.deviceID]))

        await bed.root.becameActive().value

        XCTAssertTrue(wiped(deletion), "\(deletion.state)")
        XCTAssertNil(try bed.rootRelay.deletionMarker())
        XCTAssertFalse(try bed.rootRelay.hasIdentity())
    }

    /// `ACCOUNT_DELETED` from `register_push` is the deletion's wipe.
    func testThePushRegistrationsAccountDeletedReachesTheWipe() async throws {
        let (bed, deletion) = try await wired()
        bed.root.wireRelayPush(environment: .sandbox)
        let registrar = try XCTUnwrap(bed.root.relayPush)
        try await XCTUnwrap(try bed.rootRelay.account()).deleteAccount()

        registrar.tokenArrived(token)
        registrar.foreground()

        try await AccountBed().until("the wipe") { wiped(deletion) }
        XCTAssertFalse(try bed.rootRelay.hasIdentity())
    }

    /// `ACCOUNT_DELETED` from a slot removal is the deletion's wipe, and no removal is kept.
    func testASlotRemovalsAccountDeletedReachesTheWipe() async throws {
        let (bed, deletion) = try await wired()
        bed.relayOps.fail("removeSlot", with: HostedRelayError.server(code: .accountDeleted, retryAfter: nil))

        _ = await bed.root.linking.removeRelaySlot(bed.mac.deviceID, keepOnFailure: true)

        try await AccountBed().until("the wipe") { wiped(deletion) }
        XCTAssertFalse(try bed.rootRelay.hasIdentity())
    }

    // MARK: - Fix round 2

    /// A Mac with an iCloud route that is on the relay when the account is wiped moves there at the wipe: a relaunch
    /// before the Mac acts opens iCloud and makes no new relay key (no `relay.auth`, no register).
    func testAWipeMovesAnICloudMacOffTheRelayBeforeARelaunch() async throws {
        let (bed, deletion) = try await wired()
        XCTAssertEqual(try bed.row()?.link.transport, .relay)

        await deletion.accountWasDeleted()
        XCTAssertTrue(wiped(deletion), "\(deletion.state)")
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit, "the saved route moved at the wipe")

        try await bed.relaunch(self)
        bed.root.wireRelayAccount { FakeSubscriptionStore() }
        await bed.root.becameActive().value
        XCTAssertEqual(bed.root.env.sessions[bed.hubID]?.route, .cloudKit(.private))
        XCTAssertFalse(try bed.rootRelay.hasIdentity(), "no new relay key")
    }

    /// A saved Relay route the wipe left (a kill before the route moved) opens no relay session at the relaunch: the
    /// hub is left unopened and no new key is made until the owner's Buy or Restore.
    func testARelayRouteLeftByAWipeMakesNoNewKeyAtARelaunch() async throws {
        let (bed, deletion) = try await wired()
        await deletion.accountWasDeleted()
        XCTAssertTrue(wiped(deletion), "\(deletion.state)")
        var link = try XCTUnwrap(bed.row()?.link)
        link.setRelay(mac: bed.mac.deviceID)
        try bed.registry.upsert(link, now: Date())

        try await bed.relaunch(self)
        bed.root.wireRelayAccount { FakeSubscriptionStore() }
        await bed.root.becameActive().value
        XCTAssertNil(bed.root.env.sessions[bed.hubID])
        XCTAssertTrue(bed.root.env.unopenedHubIDs.contains(bed.hubID))
        XCTAssertFalse(try bed.rootRelay.hasIdentity(), "no new relay key")
        XCTAssertThrowsError(try bed.rootRelay.session()) { XCTAssertTrue($0 is RelayRegistrationBlocked) }
        XCTAssertNotNil(try bed.rootRelay.account(press: true), "the owner's Buy or Restore still makes one")
        XCTAssertTrue(try bed.rootRelay.hasIdentity())
    }

    /// While a deletion is pending (its call got no answer), becoming active sends no kept slot removal and resumes no
    /// confirmed link: the deletion's wipe drops them.
    func testBecomingActiveSendsNoSlotRemovalWhileADeletionIsPending() async throws {
        let (bed, deletion) = try await wired()
        try bed.rootRelay.setDeletionMarker(RelayDeletionMarker(pressedAt: Date(), origin: bed.fake.origin, toldMacs: []))
        bed.relayOps.deleting = true
        bed.root.keepSlotRemoval(RelayTestMac(seed: 9).deviceID)
        bed.fake.crash()

        await bed.root.becameActive().value
        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertEqual(bed.relayOps.count("removeSlot"), 0)
        XCTAssertEqual(bed.root.pendingSlotRemovals(), [RelayTestMac(seed: 9).deviceID], "kept for the deletion")
    }

    /// The launch's farewell retry leaves a relay farewell to a pending deletion, read from the real marker in the
    /// Keychain (`HostedRelayLinkOps.deletionPending`); once the marker is gone it sends it again.
    func testRetryFarewellsLeavesARelayFarewellToAPendingDeletion() async throws {
        let bed = AccountBed()
        try await bed.register()
        try bed.relay.setDeletionMarker(RelayDeletionMarker(pressedAt: Date(), origin: bed.fake.origin, toldMacs: []))
        let log = LinkEventLog()
        let host = FakeLinkHost(log: log)
        let keys = try InMemoryPhoneKeyStore(identity: TestE2E.deviceIdentity)
        host.keys = keys
        let hubID = "07E40000-0000-4000-8000-000000000003"
        let clock = FakeLinkClock(now: Date(timeIntervalSince1970: 1_800_000_000))
        host.keptFarewells = [PendingFarewell(
            hubID: hubID, route: .hostedRelay(macDeviceID: RelayTestMac(seed: 9).deviceID), userRecordName: "",
            record: CloudRecord(recordName: "wire-\(hubID)", zone: .relay, kind: "wt", modifiedAt: clock.now(), payload: Data([1])),
            since: clock.now()
        )]
        let model = LinkingViewModel(
            access: FakeLinkAccess(log: log), store: LinkStore(defaults: try makeDefaults()),
            identity: DeviceIdentity(deviceID: TestE2E.deviceID.uuidString, name: "iPhone", model: "iPhone", appVersion: "1.0"),
            keys: keys, clock: clock, relay: HostedRelayLinkOps(relay: bed.relay)
        )
        model.host = host

        await model.retryFarewells()
        XCTAssertFalse(log.events.contains("resend \(hubID)"), "the deletion's own")
        XCTAssertEqual(host.keptFarewells.count, 1)

        try bed.relay.setDeletionMarker(nil)
        await model.retryFarewells()
        XCTAssertTrue(log.events.contains("resend \(hubID)"))
    }

    // MARK: - W6 fix round 1

    /// The wipe stamps the tower it moves off the relay as the deletion's move, at the wipe's time, and the route line
    /// reads it; a lapse move on another tower from before the wipe keeps its own reason (E3).
    func testAWipesMoveSaysTheAccountWasDeletedOnTheTowerItMoved() async throws {
        let (bed, deletion) = try await wired()
        let before = Date()
        await deletion.accountWasDeleted()
        XCTAssertTrue(wiped(deletion), "\(deletion.state)")
        let deletedAt = try XCTUnwrap(deletion.accountDeletedAt)
        XCTAssertGreaterThanOrEqual(deletedAt, before)

        let moved = try XCTUnwrap(bed.row())
        XCTAssertEqual(moved.link.transport, .cloudKit)
        XCTAssertEqual(moved.link.switchedBy, RelayAccountDeletion.deletedReason)
        let switchedAt = try XCTUnwrap(moved.link.switchedAt)
        XCTAssertEqual(switchedAt.timeIntervalSince(deletedAt), 0, accuracy: 60, "the move's own time")

        var other = LinkRecord(
            hubID: "5D0D1000-0000-4000-8000-000000000007", macName: "Home Mac", scope: .private, ownerName: "",
            userRecordName: "_owner-acme", nonce: "n-home", dataShareURL: nil, relayShareURL: nil, deviceID: moved.link.deviceID,
            linkedAt: Date(timeIntervalSince1970: 1_700_000_000)
        )
        other.switchedBy = TransportFollowerPolicy.lapseReason
        other.switchedAt = deletedAt.addingTimeInterval(-3_600)
        let earlier = HubRow(
            link: other, flavor: nil, sortOrder: 1, state: .linked, grantMissingSince: nil, lastHeartbeatAt: nil,
            linkedOn: Date(timeIntervalSince1970: 1_700_000_000)
        )
        let lines = bed.root.env.hubListItems([moved, earlier], now: Date()).map(\.transportLine)
        XCTAssertEqual(lines.count, 2)
        XCTAssertTrue(lines[0]?.hasPrefix("iCloud · your Relay account was deleted") == true, "\(lines)")
        XCTAssertFalse(lines[1]?.contains("deleted") == true, "\(lines)")
    }

    /// A Mac paired over a Relay slot whose iCloud route only its owner's Apple ID opens, with the phone on another
    /// account, has nowhere to go: the confirmation lists it as unlinked, and the wipe unlinks it and names it untold
    /// when it got no word (E4).
    func testAMacTheFollowerWouldLeaveBehindIsListedAndWipedAsUnlinked() async throws {
        let bed = try await Bed.make(self, on: .relay, relayLinkOwner: "_owner-lab")
        bed.root.wireRelayAccount { FakeSubscriptionStore() }
        let deletion = try XCTUnwrap(bed.root.env.relayDeletion)

        let macs = await deletion.confirmationMacs()
        XCTAssertEqual(macs.unlinked, ["Work Mac"])
        XCTAssertEqual(macs.onICloud, [])

        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac"]))
        XCTAssertNil(try bed.row(), "unlinked, not lapsed")
    }

    // MARK: - W6 fix round 2

    /// An iCloud account that cannot be read at the confirmation leaves the owner-gated Mac behind: it is listed as
    /// unlinked, never as staying, and in one list only (F1).
    func testAnUnreadableAccountListsTheOwnerGatedMacAsUnlinked() async throws {
        let bed = try await Bed.make(self, on: .relay, relayLinkOwner: "_owner-lab")
        bed.root.wireRelayAccount { FakeSubscriptionStore() }
        let deletion = try XCTUnwrap(bed.root.env.relayDeletion)
        bed.access.userRecordNameValue = "_owner-lab"
        bed.access.status = .noAccount

        let macs = await deletion.confirmationMacs()
        XCTAssertEqual(macs.unlinked, ["Work Mac"])
        XCTAssertEqual(macs.onICloud, [])
    }

    /// The confirmation listed the owner-gated Mac as staying (the owner's account); the phone is on another account
    /// at the wipe, which unlinks it: Deleted names it, the owner is never left unwarned (F1).
    func testAMacListedAsStayingButUnlinkedAtTheWipeIsNamed() async throws {
        let bed = try await Bed.make(self, on: .relay, relayLinkOwner: "_owner-lab")
        bed.root.wireRelayAccount { FakeSubscriptionStore() }
        let deletion = try XCTUnwrap(bed.root.env.relayDeletion)
        bed.access.userRecordNameValue = "_owner-lab"
        let macs = await deletion.confirmationMacs()
        XCTAssertEqual(macs.onICloud, ["Work Mac"])

        bed.access.userRecordNameValue = "_owner-other"
        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac"]))
        XCTAssertNil(try bed.row())
    }

    /// The deletion's move that the follower does not make (the phone's account opens no iCloud route for this Mac)
    /// writes no deletion stamp: who switched the Mac and when stay as they were (F4).
    func testADeletionMoveTheFollowerCannotMakeLeavesTheStampAlone() async throws {
        let bed = try await Bed.make(self, on: .relay, relayLinkOwner: "_owner-lab")
        let before = try XCTUnwrap(bed.row()).link
        let session = try XCTUnwrap(bed.root.env.sessions[bed.hubID])

        await session.relaySlotLostByDeletion(by: RelayAccountDeletion.deletedReason)
        let after = try XCTUnwrap(bed.row()).link
        XCTAssertEqual(after.transport, .relay, "the follower left it behind")
        XCTAssertEqual(after.switchedBy, before.switchedBy)
        XCTAssertEqual(after.switchedAt, before.switchedAt)
    }

    // MARK: - W6 fix round 3

    /// The account read the owner's at the confirmation (the Mac stays) and cannot be read at the press: the Mac gets
    /// no farewell and is not told; the wipe, reading it relay-only, unlinks it and names it (G1).
    func testAMacConfirmedStayingGetsNoFarewellWhenThePressReadsNoAccount() async throws {
        let bed = try await Bed.make(self, on: .relay, relayLinkOwner: "_owner-lab")
        bed.root.wireRelayAccount { FakeSubscriptionStore() }
        let deletion = try XCTUnwrap(bed.root.env.relayDeletion)
        bed.access.userRecordNameValue = "_owner-lab"
        let macs = await deletion.confirmationMacs()
        XCTAssertEqual(macs.onICloud, ["Work Mac"])
        XCTAssertEqual(macs.unlinkedIDs, [])

        bed.access.status = .noAccount
        await deletion.start(confirmed: macs.unlinkedIDs)
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac"]), "never told, so named")
        XCTAssertNil(try bed.row())
    }

    /// A told Mac (nil at the press makes it relay-only) that reads as the owner's at the wipe is unlinked, not moved
    /// to iCloud: it dropped this phone (G2).
    func testAToldMacThatReadsTheOwnersAtTheWipeIsUnlinked() async throws {
        let bed = try await Bed.make(self, on: .relay, relayLinkOwner: "_owner-lab")
        bed.root.wireRelayAccount { FakeSubscriptionStore() }
        let deletion = try XCTUnwrap(bed.root.env.relayDeletion)
        bed.access.userRecordNameValue = "_owner-lab"
        try bed.rootRelay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: Date(), origin: bed.fake.origin, toldMacs: [bed.mac.deviceID],
            confirmedUnlinked: [bed.mac.deviceID]))

        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        XCTAssertNil(try bed.row(), "unlinked, not moved")
    }

    /// A move the deletion stamps a day after the press keeps its own time: "Last changed" shows the move's day, the
    /// route line still reads deleted (by the reason, G3).
    func testADeletionMoveKeepsItsOwnTime() async throws {
        let (bed, deletion) = try await wired()
        let pressedAt = Date().addingTimeInterval(-86_400)
        try bed.rootRelay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: pressedAt, origin: bed.fake.origin, toldMacs: [], confirmedUnlinked: []))
        let before = Date()

        await deletion.accountWasDeleted()
        XCTAssertTrue(wiped(deletion), "\(deletion.state)")
        XCTAssertEqual(deletion.accountDeletedAt, pressedAt)
        let moved = try XCTUnwrap(bed.row())
        XCTAssertEqual(moved.link.switchedBy, RelayAccountDeletion.deletedReason)
        let switchedAt = try XCTUnwrap(moved.link.switchedAt)
        XCTAssertEqual(switchedAt.timeIntervalSince(before), 0, accuracy: 60, "the move's time, not the press")
        let line = bed.root.env.hubListItems([moved], now: Date()).first?.transportLine
        XCTAssertTrue(line?.hasPrefix("iCloud · your Relay account was deleted") == true, "\(String(describing: line))")
    }

    /// A told Mac whose saved route moved to iCloud while the deletion waited is unlinked at the wipe, found by its
    /// relay id: it dropped this phone (H3).
    func testAToldMacMovedToICloudBeforeTheWipeIsUnlinked() async throws {
        let (bed, deletion) = try await wired()
        var link = try XCTUnwrap(bed.row()?.link)
        link.setCloudKit(left: nil)
        try bed.registry.upsert(link, now: Date())
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit)
        try bed.rootRelay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: Date(), origin: bed.fake.origin, toldMacs: [bed.mac.deviceID],
            confirmedUnlinked: [bed.mac.deviceID]))

        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        XCTAssertNil(try bed.row(), "unlinked, not left on iCloud")
    }
}
