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
}
