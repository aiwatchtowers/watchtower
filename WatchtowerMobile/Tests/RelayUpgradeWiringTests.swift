import CloudKit
import CryptoKit
import Foundation
import os
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerRelayProto
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// An iCloud link's upgrade to the relay (relay client Phase 3b Task 19): the live `AppRoot` over the follower's bed
/// (`Bed`: CloudKit in memory, the relay on `FakeHostedRelay`), a link that names no relay id for its Mac yet, an
/// ordered grant naming the Mac's relay identity, and the relay's account ops on `FakeRelayOps`. The phone is not a
/// reader of the Mac's data zone until a test lets it read (`allowReader`).
@MainActor
final class RelayUpgradeWiringTests: XCTestCase {
    private let hubID = TestE2E.hubID.uuidString

    // MARK: - The order

    func testUpgradeNamesTheRelayIDThenVouchesAddsTheSlotAndAsks() async throws {
        let (bed, session) = try await upgradeBed()
        try await allowReader(bed)
        bed.relayOps.park("vouch")

        let upgrade = Task { await session.upgradeToRelay() }
        try await waitUntil { bed.relayOps.isParked("vouch") }
        let named = try await deviceRecord(bed)
        XCTAssertEqual(named?.relayDeviceID, try proofID(), "the relay id is named before the vouch")
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .vouching)
        bed.relayOps.release("vouch")
        let outcome = await upgrade.value
        await session.outbox.drain()

        XCTAssertEqual(outcome, .underWay(.requested))
        XCTAssertEqual(bed.relayOps.ops, ["accountState", "vouch \(bed.mac.deviceID)", "addSlot \(bed.mac.deviceID)"])
        let asked = try await bed.cloudControls(.transportSwitch)
        XCTAssertEqual(asked.map(\.target), ["relay"])
        let link = try XCTUnwrap(bed.row()?.link)
        XCTAssertEqual(link.relayUpgrade?.step, .requested)
        XCTAssertEqual(link.relayUpgrade?.requestID, asked.first?.id)
        XCTAssertEqual(link.relayMacDeviceID, bed.mac.deviceID, "the tower's relay identity is kept")
        XCTAssertEqual(link.relayAuthPub, WireBytes.base64URL(bed.macAuthPub))
        XCTAssertEqual(link.transport, .cloudKit, "the route stays on iCloud")
    }

    /// The relay store can have a running reader's stash on it (a `SideMailboxReader` after a lapse): the upgrader's short
    /// open never runs the launch sweep beside it.
    func testTheUpgradersSideOpensItsStoreWithoutTheStashSweep() async throws {
        let (bed, session) = try await upgradeBed()
        try await allowReader(bed)
        let marker = try bed.relayStashFile(hubID: hubID, mac: bed.mac.deviceID)

        let outcome = await session.upgradeToRelay()

        XCTAssertEqual(outcome, .underWay(.requested))
        XCTAssertTrue(FileManager.default.fileExists(atPath: marker.path), "a file a running engine stashed stays")
    }

    func testTheDeviceRecordCarriesAProvenRelayIDOnlyDuringAnUpgrade() async throws {
        let (bed, session) = try await upgradeBed()
        let device = try XCTUnwrap(session.linkedDevice)
        let now = Date(timeIntervalSince1970: 1_800_000_000)

        XCTAssertEqual(
            try encoded(bed.root.devicePayload(hubID: hubID, for: device, linkNonce: nil, unlinked: false, now: now)),
            try encoded(session.deviceSettings.devicePayload(for: device, linkNonce: nil, unlinked: false, now: now)),
            "no upgrade: today's record, byte for byte")

        _ = await session.upgradeToRelay()

        let payload = bed.root.devicePayload(hubID: hubID, for: device, linkNonce: nil, unlinked: false, now: now)
        XCTAssertEqual(payload.relayDeviceID, try proofID())
        XCTAssertTrue(RelayIDProof.verify(payload, hubID: TestE2E.hubID, deviceID: TestE2E.deviceID))
        XCTAssertFalse(RelayIDProof.verify(payload, hubID: UUID(), deviceID: TestE2E.deviceID), "bound to the hub")
        let sent = try await deviceRecord(bed)
        XCTAssertNotNil(sent)
        XCTAssertTrue(RelayIDProof.verify(try XCTUnwrap(sent), hubID: TestE2E.hubID, deviceID: TestE2E.deviceID))

        // An empty origin: even with an upgrade on the row, the record is today's.
        let (dark, darkSession) = try await upgradeBed(relayOff: true)
        try seed(dark, .vouching)
        let darkDevice = try XCTUnwrap(darkSession.linkedDevice)
        XCTAssertEqual(
            try encoded(dark.root.devicePayload(hubID: hubID, for: darkDevice, linkNonce: nil, unlinked: false, now: now)),
            try encoded(darkSession.deviceSettings.devicePayload(for: darkDevice, linkNonce: nil, unlinked: false, now: now)))
        XCTAssertEqual(dark.relayOps.proofs, 0)
    }

    /// The upgrade's record is rebuilt with the relay id: the switch stays in it.
    func testAnUpgradingRecordKeepsTheAlertSwitch() async throws {
        let (bed, session) = try await upgradeBed()
        let settings = session.deviceSettings
        let before = settings.workAlerts
        addTeardownBlock { @MainActor in settings.workAlerts = before }
        _ = await session.upgradeToRelay()
        settings.workAlerts = false
        let device = try XCTUnwrap(session.linkedDevice)
        let payload = bed.root.devicePayload(hubID: hubID, for: device, linkNonce: nil, unlinked: false, now: Date())
        XCTAssertNotNil(payload.relayDeviceID)
        XCTAssertTrue(payload.workAlertsOff)
    }

    // MARK: - The reader wait

    func testTheSwitchIsAskedOnlyAfterTheFirstDataZoneRead() async throws {
        let (bed, session) = try await upgradeBed()

        let outcome1 = await session.upgradeToRelay()
        XCTAssertNil(outcome1.refusal)
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()

        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
        let none = try await switchRequests(bed, session)
        XCTAssertTrue(none.isEmpty, "not asked while the data zone answers FORBIDDEN")
        let since = try bed.row()?.link.relayUpgrade?.slotSince

        // A relaunch resumes the wait.
        try await bed.relaunch(self)
        let relaunched = try await booted(bed)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.slotSince, since)

        try await allowReader(bed)
        await bed.root.resumeRelayUpgrades()

        let asked = try await switchRequests(bed, relaunched)
        XCTAssertEqual(asked.count, 1)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
        XCTAssertEqual(bed.relayOps.count("addSlot"), 1, "the slot was added once")
    }

    func testAwaitingReaderGivesUpAfterTheLimit() async throws {
        let (bed, session) = try await upgradeBed()
        let outcome2 = await session.upgradeToRelay()
        XCTAssertNil(outcome2.refusal)
        let since = try XCTUnwrap(try bed.row()?.link.relayUpgrade?.slotSince)

        bed.clock.advance(23 * 3600)
        try await bed.relaunch(self)
        _ = try await booted(bed)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
        XCTAssertNil(try bed.row()?.link.relayUpgrade?.refusal)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.slotSince, since, "the same clock")

        bed.clock.advance(3600)
        await bed.root.resumeRelayUpgrades()

        let upgrade = try XCTUnwrap(try bed.row()?.link.relayUpgrade)
        XCTAssertEqual(upgrade.refusal, .readerNotConfirmed)
        XCTAssertEqual(
            upgrade.refusal?.message(macName: "Work Mac", now: bed.clock.now),
            "Work Mac didn't confirm Relay. Update Watchtower on it and try again.")
        XCTAssertTrue(bed.relayOps.slots.contains(bed.mac.deviceID), "the slot is kept")
        XCTAssertEqual(bed.relayOps.count("removeSlot"), 0)
        let none = try await bed.cloudControls(.transportSwitch)
        XCTAssertTrue(none.isEmpty)

        // Asked again: the slot is reused, no vouch, no add_slot, a new 24 h wait.
        let session2 = try bed.session()
        let opsBefore = bed.relayOps.ops.count
        let outcome3 = await session2.upgradeToRelay()
        XCTAssertNil(outcome3.refusal)
        XCTAssertEqual(Array(bed.relayOps.ops.dropFirst(opsBefore)), ["accountState"])
        let again = try XCTUnwrap(try bed.row()?.link.relayUpgrade)
        XCTAssertEqual(again.step, .awaitingReader)
        XCTAssertNil(again.refusal)
        XCTAssertEqual(again.slotSince, bed.clock.now)
    }

    // MARK: - Coming back (relay client Phase 5, Task 13)

    /// The keybox found at the reader wait is merged before the request, so the request is sealed in the hub's current
    /// epoch however long the phone was away.
    func testAwaitReaderMergesTheKeyboxBeforeTheRequest() async throws {
        let (bed, session) = try await upgradeBed()
        try await allowReader(bed, keybox: (2, true))
        var newestAtQueue: UInt32?
        session.relayUpgrader?.queue = { session, id in
            newestAtQueue = try? bed.keys.hubLink(TestE2E.hubID.uuidString)?.epochs.map(\.epoch).max()
            _ = try await session.outbox.enqueueSwitchRequest(target: .relay, id: id)
        }
        let outcome = await session.upgradeToRelay()
        XCTAssertNil(outcome.refusal)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
        XCTAssertEqual(newestAtQueue, 2, "the keybox's epoch was merged before the request was queued")
    }

    /// A first upgrade from a Mac on iCloud: the Mac publishes nothing into its relay data zone but the marker, so a
    /// read that finds no keybox counts as read (the switch's `transport_switched` carries the keys).
    func testAFirstUpgradeFromAMacOnICloudFindsNoKeyboxAndAsks() async throws {
        let (bed, session) = try await upgradeBed()
        try await allowReader(bed)
        let outcome = await session.upgradeToRelay()
        XCTAssertEqual(outcome, .underWay(.requested))
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
        let asked = try await switchRequests(bed, session)
        XCTAssertEqual(asked.map(\.target), ["relay"])
    }

    /// A keyless keybox left in the relay data zone by a hub that has since moved to iCloud does not hold the step.
    func testAKeylessStaleKeyboxFromAHubNowOnICloudDoesNotBlock() async throws {
        let (bed, session) = try await upgradeBed()
        try await allowReader(bed, keybox: (1, false))
        XCTAssertNil(try bed.row()?.link.hubOnRelayAt)
        let outcome = await session.upgradeToRelay()
        XCTAssertEqual(outcome, .underWay(.requested))
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested, "a hub on iCloud: the keyless keybox counts as read")
    }

    /// The sighting is forgotten on the follow: this process read `hub_on_relay`, then the hub moved to iCloud. Use Relay
    /// in the same process with a stale keyless keybox in the relay data zone reaches `.requested`, not the 24 h wait.
    func testAHubOnRelaySeenBeforeTheHubMovedToICloudDoesNotHoldTheStep() async throws {
        let (bed, session) = try await upgradeBed()
        _ = try await bed.writeHubControl(.hubOnRelay, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertTrue(session.runsOnRelay(), "the hub_on_relay was read")
        XCTAssertNotNil(try bed.row()?.link.hubOnRelayAt)
        _ = try await bed.writeSwitch(target: .cloudKit, epoch: 2, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertNil(try bed.row()?.link.hubOnRelayAt, "the move to iCloud ended it")
        XCTAssertFalse(session.runsOnRelay(), "the sighting went with it")

        try await allowReader(bed, keybox: (1, false))
        let outcome = await session.upgradeToRelay()

        XCTAssertEqual(outcome, .underWay(.requested))
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
    }

    /// Coming back with the hub still on the relay: the keyless keybox holds the step until the keyed one merges.
    func testAwaitReaderWithNoKeysYetKeepsWaiting() async throws {
        let (bed, session) = try await upgradeBed()
        try markHubOnRelay(bed)
        try await allowReader(bed, keybox: (1, false))
        let outcome = await session.upgradeToRelay()
        XCTAssertNil(outcome.refusal)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader, "a read with no keys counts as not read")
        let none = try await switchRequests(bed, session)
        XCTAssertTrue(none.isEmpty)

        try await bed.publishRelayKeybox(epoch: 1, withKeys: true)
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested, "the keys came: the request goes")
    }

    func testAwaitReaderLimitStillEndsInReaderNotConfirmed() async throws {
        let (bed, session) = try await upgradeBed()
        try markHubOnRelay(bed)
        try await allowReader(bed, keybox: (1, false))
        let outcome = await session.upgradeToRelay()
        XCTAssertNil(outcome.refusal)
        bed.clock.advance(RelayUpgrade.readerWaitLimit + 1)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .readerNotConfirmed)
    }

    /// The incident (#4056): the hub moved to the relay long ago, so iCloud's data zone keeps the marker of that switch
    /// for good; the subscription lapsed, the phone followed to iCloud and erased its ephemeral keys, and the relay
    /// still holds an unread keybox sealed to them. Active again, Use Relay asks: the marker in the relay's own data zone
    /// says the hub left, whatever the old one on iCloud says.
    func testComingBackAfterALapseAsksThoughICloudKeepsTheOldMarker() async throws {
        let (bed, session) = try await lapsedBed()
        try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay)

        let outcome = await session.upgradeToRelay()

        XCTAssertEqual(outcome, .underWay(.requested))
        let asked = try await switchRequests(bed, session)
        XCTAssertEqual(asked.map(\.target), ["relay"])
    }

    /// The hub was refused its marker during the lapse and writes it a moment after the phone reads: the pass before
    /// it waits (the old marker there says relay), the next one asks.
    func testAMarkerTheHubStillOwesTheRelayHoldsTheStepOnlyUntilItLands() async throws {
        let (bed, session) = try await lapsedBed()
        try await bed.writeMarker(target: .relay, epoch: 1, on: .relay)
        let outcome = await session.upgradeToRelay()
        XCTAssertEqual(outcome, .underWay(.awaitingReader))
        let none = try await switchRequests(bed, session)
        XCTAssertTrue(none.isEmpty)

        try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay)
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
    }

    /// The app is killed while the step waits: the next launch reads the zone again and asks.
    func testAHeldComeBackAsksAfterARelaunch() async throws {
        let (bed, session) = try await lapsedBed()
        try await bed.writeMarker(target: .relay, epoch: 1, on: .relay)
        _ = await session.upgradeToRelay()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)

        try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay)
        try await bed.relaunch(self)
        let next = try await booted(bed)
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
        let asked = try await switchRequests(bed, next)
        XCTAssertEqual(asked.map(\.target), ["relay"])
    }

    /// A marker toward iCloud older than the stored one toward the relay releases nothing: the hub went back to the
    /// relay since, so the keyless keybox still holds the step. A later marker releases it, so the older one was compared.
    func testAnOlderMarkerTowardICloudDoesNotReleaseTheStep() async throws {
        let (bed, session) = try await comparisonBed(stored: 3)
        try await assertHeld(bed, session, by: try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay))
        try await assertAsks(bed, after: try await bed.writeMarker(target: .cloudKit, epoch: 4, on: .relay))
    }

    /// The same epoch on both sides is one switch, and the stored marker says it went to the relay.
    func testAMarkerOfTheSameEpochDoesNotReleaseTheStep() async throws {
        let (bed, session) = try await comparisonBed(stored: 2)
        try await assertHeld(bed, session, by: try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay))
        try await assertAsks(bed, after: try await bed.writeMarker(target: .cloudKit, epoch: 3, on: .relay))
    }

    /// A stored marker that names no epoch cannot be compared: the hold stays.
    func testAStoredMarkerWithNoEpochKeepsTheStep() async throws {
        let (bed, session) = try await comparisonBed(stored: nil)
        try await assertHeld(bed, session, by: try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay))
    }

    /// A marker the hub did not sign releases nothing; the hub's own one in its place does.
    func testAMarkerSignedByAnotherKeyDoesNotReleaseTheStep() async throws {
        let (bed, session) = try await lapsedBed()
        try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay, signer: Curve25519.Signing.PrivateKey())
        let outcome = await session.upgradeToRelay()
        XCTAssertEqual(outcome, .underWay(.awaitingReader))

        try await assertAsks(bed, after: try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay))
    }

    /// The hub seals the marker it leaves on the relay in the epoch before the switch, and the phone drops that epoch
    /// 7 days after the switch's own. The older marker on iCloud, sealed no later, stops opening with it, so nothing
    /// says the hub is on the relay and the step asks.
    func testAPhoneThatDroppedTheEpochOfBothMarkersAsks() async throws {
        let (bed, session) = try await lapsedBed()
        let left = try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay, sealedIn: 1)
        try dropFirstEpoch(bed)
        XCTAssertThrowsError(try TestE2E.opener(store: bed.keys).open(wireName: left.recordName, envelope: left.payload))

        let outcome = await session.upgradeToRelay()

        XCTAssertEqual(outcome, .underWay(.requested))
    }

    /// The limit of #4056's fix: the relay's marker is in a dropped epoch while iCloud's still opens (the hub wrote it
    /// late, in a later epoch). The old hold stands until the relay's marker opens or the wait ends.
    func testARelayMarkerInADroppedEpochKeepsTheHoldWhileICloudsOpens() async throws {
        let (bed, session) = try await lapsedBed()
        try await bed.writeMarker(target: .relay, epoch: 1, on: .cloudKit, sealedIn: 2)
        try await fetch(bed, session)
        try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay, sealedIn: 1)
        try dropFirstEpoch(bed)
        XCTAssertTrue(session.runsOnRelay(), "iCloud's marker still opens")

        let outcome = await session.upgradeToRelay()

        XCTAssertEqual(outcome, .underWay(.awaitingReader))
        let none = try await switchRequests(bed, session)
        XCTAssertTrue(none.isEmpty)
        try await assertAsks(bed, after: try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay, sealedIn: 2))
    }

    /// The hub moved to iCloud in epoch 2 and back to the relay in epoch 3, but its relay marker of that return did not
    /// land yet, and this phone has read neither move on iCloud. The keybox of epoch 3 there says the marker is stale.
    func testAMarkerOlderThanTheKeyboxBesideItDoesNotReleaseTheStep() async throws {
        let (bed, session) = try await lapsedBed(keyboxEpoch: 3)
        try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay)
        let outcome = await session.upgradeToRelay()
        XCTAssertEqual(outcome, .underWay(.awaitingReader))

        try await assertAsks(bed, after: try await bed.writeMarker(target: .cloudKit, epoch: 4, on: .relay))
    }

    /// The relay refuses a middle page of the zone's resync: the pull ends without an error, the marker read before it
    /// buffered. The hub may have replaced it in the pages not read, so it releases nothing.
    func testAMarkerOfAReadThatStalledDoesNotReleaseTheStep() async throws {
        let stall = StallingHTTP()
        let (bed, session) = try await lapsedBed(relayHTTP: stall.wrap)
        let marker = try await bed.writeMarker(target: .cloudKit, epoch: 2, on: .relay)
        try await bed.publishBriefings(["after-the-marker"], on: .relay)
        bed.fake.limits.changesPageBytes = 1
        stall.stallAfterPage(with: marker.recordName)

        let outcome = await session.upgradeToRelay()

        XCTAssertTrue(stall.didStall, "the resync was refused past the marker's page")
        XCTAssertEqual(outcome, .underWay(.awaitingReader))
        let none = try await switchRequests(bed, session)
        XCTAssertTrue(none.isEmpty)
    }

    // MARK: - The checks

    func testAnUnknownAccountStateIsANoOpAndRetried() async throws {
        let (bed, session) = try await upgradeBed()
        bed.relayOps.fail("accountState", with: HostedRelayPairing.Refusal.unreachable)

        let outcome4 = await session.upgradeToRelay()
        XCTAssertEqual(outcome4, .waiting)

        XCTAssertNil(try bed.row()?.link.relayUpgrade, "nothing written")
        let unnamed = try await deviceRecord(bed)
        XCTAssertNil(unnamed?.relayDeviceID)
        XCTAssertEqual(bed.relayOps.ops, ["accountState"])

        // A resume at a later step: the read fails again, the step stays.
        try seed(bed, .vouching)
        bed.relayOps.fail("accountState", with: HostedRelayPairing.Refusal.attestationBackoff(until: Date()))
        let outcome5 = await session.upgradeToRelay()
        XCTAssertNil(outcome5.refusal)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .vouching)
        XCTAssertNil(try bed.row()?.link.relayUpgrade?.refusal)

        // The next pass reads `.yes` and goes on.
        let outcome6 = await session.upgradeToRelay()
        XCTAssertNil(outcome6.refusal)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
    }

    /// #2488: the phone's registration before the read asking for an update refuses like the read's own answer.
    func testARegistrationAskingForAnUpdateRefusesTheUpgrade() async throws {
        let errors: [any Error] = [HostedRelayPairing.Refusal.updateRequired, RelayRegistrationFailed(refusal: .updateRequired)]
        for error in errors {
            let (bed, session) = try await upgradeBed()
            bed.relayOps.fail("accountState", with: error)

            let outcome = await session.upgradeToRelay()

            XCTAssertEqual(outcome.refusal, .vouch(.updateRequired), "\(error)")
        }
    }

    /// The retry of a first start that decided nothing comes from the resumer, not from a second call.
    func testAnUnknownFirstStartIsRetriedByTheResumer() async throws {
        let (bed, session) = try await upgradeBed()
        bed.relayOps.fail("accountState", with: HostedRelayPairing.Refusal.unreachable)

        let outcome = await session.upgradeToRelay()

        XCTAssertEqual(outcome, .waiting)
        XCTAssertNil(try bed.row()?.link.relayUpgrade)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
        XCTAssertEqual(bed.relayOps.count("accountState"), 2)
    }

    func testAGrantWithoutACoherentRelayIdentityCannotUpgrade() async throws {
        let (bed, session) = try await upgradeBed(macRelay: false)
        let outcome7 = await session.upgradeToRelay()
        XCTAssertEqual(outcome7.refusal, .noRelayIdentity)

        // The Mac's id with another key: not coherent.
        let other = Curve25519.Signing.PrivateKey().publicKey.rawRepresentation
        try await publishGrant(bed, relayDeviceID: bed.mac.deviceID, relayAuthPub: WireBytes.base64URL(other))
        try await bed.fetch(session)
        let outcome8 = await session.upgradeToRelay()
        XCTAssertEqual(outcome8.refusal, .noRelayIdentity)

        XCTAssertTrue(bed.relayOps.ops.isEmpty)
        XCTAssertNil(try bed.row()?.link.relayUpgrade)
        let record = try await deviceRecord(bed)
        XCTAssertNil(record)
    }

    func testAnEmptyOriginCannotUpgrade() async throws {
        let (bed, session) = try await upgradeBed(relayOff: true)

        let outcome9 = await session.upgradeToRelay()
        XCTAssertEqual(outcome9.refusal, .relayOff)

        XCTAssertFalse(bed.rootRelay.isBuilt, "no relay session, so no Keychain item and no register")
        XCTAssertTrue(bed.relayOps.ops.isEmpty)
        XCTAssertEqual(bed.relayOps.proofs, 0)
        XCTAssertNil(try bed.row()?.link.relayUpgrade)
        let record = try await deviceRecord(bed)
        XCTAssertNil(record, "no device-record change")
    }

    func testALegacyPathHubIsNeverAsked() async throws {
        let (bed, session) = try await upgradeBed(ordered: false)

        let outcome10 = await session.upgradeToRelay()
        XCTAssertEqual(outcome10.refusal, .notSupported)

        XCTAssertTrue(bed.relayOps.ops.isEmpty)
        XCTAssertNil(try bed.row()?.link.relayUpgrade)
        let record = try await deviceRecord(bed)
        XCTAssertNil(record)
        let none = try await bed.cloudControls(.transportSwitch)
        XCTAssertTrue(none.isEmpty)
    }

    // MARK: - Vouch and add_slot

    func testVouchRefusalsEndTheUpgradeWithTheirReason() async throws {
        let (bed, session) = try await upgradeBed()
        for refusal: HostedRelayPairing.VouchRefusal in [.notPaying, .updateRequired, .hubNotOnRelay, .slotsFull, .notConfirmed] {
            bed.relayOps.fail("vouch", with: refusal)
            let outcome11 = await session.upgradeToRelay()
            XCTAssertEqual(outcome11.refusal, .vouch(refusal))
            let upgrade = try XCTUnwrap(try bed.row()?.link.relayUpgrade)
            XCTAssertEqual(upgrade.refusal, .vouch(refusal))
            XCTAssertFalse(upgrade.holdsSlot)
        }
        XCTAssertEqual(bed.relayOps.count("addSlot"), 0)

        // A transient answer is no refusal: the step waits for the next pass.
        bed.relayOps.fail("vouch", with: HostedRelayPairing.VouchRefusal.unreachable)
        let outcome12 = await session.upgradeToRelay()
        XCTAssertNil(outcome12.refusal)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .vouching)
        XCTAssertNil(try bed.row()?.link.relayUpgrade?.refusal)
    }

    func testHubNotVouchedOnAddSlotVouchesAgainOnce() async throws {
        let (bed, session) = try await upgradeBed()
        let notVouched = HostedRelayError.server(code: .hubNotVouched, retryAfter: nil)
        let mac = bed.mac.deviceID
        bed.relayOps.fail("addSlot", with: notVouched, notVouched)

        let outcome13 = await session.upgradeToRelay()
        XCTAssertEqual(outcome13.refusal, .vouch(.notConfirmed), "a second HUB_NOT_VOUCHED ends it")
        XCTAssertEqual(bed.relayOps.ops, ["accountState", "vouch \(mac)", "addSlot \(mac)", "vouch \(mac)", "addSlot \(mac)"])

        bed.relayOps.fail("addSlot", with: notVouched)
        let before = bed.relayOps.ops.count
        let outcome14 = await session.upgradeToRelay()
        XCTAssertNil(outcome14.refusal)
        XCTAssertEqual(
            Array(bed.relayOps.ops.dropFirst(before)),
            ["accountState", "vouch \(mac)", "addSlot \(mac)", "vouch \(mac)", "addSlot \(mac)"])
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
    }

    // MARK: - A relaunch

    func testARelaunchResumesAtNamingTheRelayID() async throws {
        let bed = try await relaunched(at: .namingRelayID)
        await bed.root.resumeRelayUpgrades()
        let named = try await deviceRecord(bed)
        XCTAssertEqual(named?.relayDeviceID, try proofID())
        XCTAssertEqual(bed.relayOps.ops, ["accountState", "vouch \(bed.mac.deviceID)", "addSlot \(bed.mac.deviceID)"])
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
    }

    func testARelaunchResumesAtVouching() async throws {
        let bed = try await relaunched(at: .vouching)
        await bed.root.resumeRelayUpgrades()
        let record = try await deviceRecord(bed)
        XCTAssertNil(record, "the device record is not written again")
        XCTAssertEqual(bed.relayOps.ops, ["accountState", "vouch \(bed.mac.deviceID)", "addSlot \(bed.mac.deviceID)"])
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
    }

    func testARelaunchResumesAtAddingTheSlot() async throws {
        let bed = try await relaunched(at: .addingSlot)
        await bed.root.resumeRelayUpgrades()
        let record = try await deviceRecord(bed)
        XCTAssertNil(record)
        XCTAssertEqual(
            bed.relayOps.ops, ["accountState", "vouch \(bed.mac.deviceID)", "addSlot \(bed.mac.deviceID)"],
            "the vouch again (it lasts 10 minutes), then add_slot")
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .awaitingReader)
    }

    func testARelaunchResumesAtAwaitingReader() async throws {
        let (bed, session) = try await upgradeBed()
        let outcome15 = await session.upgradeToRelay()
        XCTAssertNil(outcome15.refusal)
        let ops = bed.relayOps.ops
        try await bed.relaunch(self)
        let relaunched = try await booted(bed)
        try await allowReader(bed)

        await bed.root.resumeRelayUpgrades()

        XCTAssertEqual(bed.relayOps.ops, ops, "no account read, vouch or add_slot again")
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
        let asked = try await switchRequests(bed, relaunched)
        XCTAssertEqual(asked.count, 1)
    }

    func testARelaunchResumesAtRequested() async throws {
        let (bed, session) = try await requestedBed()
        let ops = bed.relayOps.ops
        try await bed.relaunch(self)
        let relaunched = try await booted(bed)

        await bed.root.resumeRelayUpgrades()

        XCTAssertEqual(bed.relayOps.ops, ops)
        let asked = try await switchRequests(bed, relaunched)
        XCTAssertEqual(asked.count, 1, "not asked again")
        _ = session
        try await bed.writeRejection(RelayUpgrade.notPaying, on: .cloudKit)
        try await fetch(bed, relaunched)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .notPaying, "the answer still reaches the upgrade")
    }

    // MARK: - The request and its answers

    func testTheRequestGoesToBothMailboxesWithOneID() async throws {
        let (bed, session) = try await requestedBed()

        let onCloud = try await bed.cloudControls(.transportSwitch)
        let onRelay = try await bed.relayControls(.transportSwitch)

        XCTAssertEqual(onCloud.count, 1)
        XCTAssertEqual(onCloud.map(\.id), onRelay.map(\.id))
        XCTAssertEqual(onRelay.map(\.target), ["relay"])
        XCTAssertEqual(onRelay.first?.deviceID, TestE2E.deviceID.uuidString)
        XCTAssertEqual(onRelay.first?.hubID, hubID)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.requestID, onCloud.first?.id)
        _ = session
    }

    func testTheInitiatorStaysOnICloudUntilSwitched() async throws {
        let (bed, session) = try await requestedBed()

        try await fetch(bed, session)
        bed.clock.advance(31)
        try await fetch(bed, session)

        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit)
        XCTAssertTrue(bed.root.env.session(hubID) === session)
        XCTAssertEqual(session.route, .cloudKit(.private))
        XCTAssertNil(bed.root.routeMoves[hubID])

        try await bed.writeSwitch(target: .relay, epoch: 2, on: .cloudKit)
        let moved = try await bed.fetchAndFollow(session)

        XCTAssertEqual(moved.route, .hostedRelay(macDeviceID: bed.mac.deviceID))
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .switched)
    }

    func testSwitchedEndsTheUpgrade() async throws {
        let (bed, session) = try await requestedBed()

        // The hub read the relay copy first and answered there: the upgrade's pass reads it.
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()
        await bed.root.routeMoves[hubID]?.value

        let link = try XCTUnwrap(bed.row()?.link)
        XCTAssertEqual(link.transport, .relay)
        XCTAssertEqual(link.relayUpgrade?.step, .switched)
        XCTAssertFalse(bed.root.env.session(hubID) === session)
        XCTAssertEqual(try bed.keys.hubLink(hubID)?.epochs.map(\.epoch), [1, 2])
        // Nothing left to resume.
        let opsBefore = bed.relayOps.ops
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(bed.relayOps.ops, opsBefore)
    }

    /// The hub already runs on the relay (a lapse moved this phone back to iCloud in the same epoch): its answer names
    /// the relay in the epoch the phone has, and the waiting upgrade follows it.
    func testAnAnswerForTheTransportItIsOnEndsTheUpgrade() async throws {
        let (bed, session) = try await requestedBed()

        try await bed.writeSwitch(target: .relay, epoch: 1, on: .cloudKit)
        let moved = try await bed.fetchAndFollow(session)

        XCTAssertEqual(moved.route, .hostedRelay(macDeviceID: bed.mac.deviceID))
        let link = try XCTUnwrap(bed.row()?.link)
        XCTAssertEqual(link.transport, .relay)
        XCTAssertEqual(link.relayUpgrade?.step, .switched)
        XCTAssertTrue(try Bed.handled(moved, bed.switchID))
    }

    /// A same-epoch answer naming iCloud is no switch: it is read, and the upgrade keeps waiting.
    func testASameEpochCloudKitAnswerIsNotASwitch() async throws {
        let (bed, session) = try await requestedBed()

        try await bed.writeSwitch(target: .cloudKit, epoch: 1, on: .cloudKit)
        try await fetch(bed, session)

        XCTAssertTrue(try Bed.handled(session, bed.switchID))
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
        XCTAssertNil(try bed.row()?.link.relayUpgrade?.refusal)
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit)
    }

    /// A finished upgrade whose hub went back to iCloud runs again from the device record; the slot is reused.
    func testAFinishedUpgradeRunsAgainAfterAMoveBack() async throws {
        let (bed, session) = try await requestedBed()
        let firstRequest = try XCTUnwrap(try bed.row()?.link.relayUpgrade?.requestID)
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .cloudKit)
        let onRelay = try await bed.fetchAndFollow(session)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .switched)
        try await bed.writeSwitch(target: .cloudKit, epoch: 3, on: .relay)
        let back = try await bed.fetchAndFollow(onRelay)
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit)
        try await bed.publishRelayKeybox(epoch: 3, withKeys: true) // the hub's data zone holds its current epoch

        let outcome = await back.upgradeToRelay()

        XCTAssertEqual(outcome, .underWay(.requested))
        let upgrade = try XCTUnwrap(try bed.row()?.link.relayUpgrade)
        XCTAssertNotEqual(upgrade.requestID, firstRequest)
        XCTAssertEqual(bed.relayOps.count("vouch"), 1, "the slot is reused")
        XCTAssertEqual(bed.relayOps.count("addSlot"), 1)
    }

    /// The row names the request before it is queued: a queue step that fails leaves `.requested` with the id and
    /// `askQueued` false, and the next pass queues that same id; an answer read at once still ends the upgrade.
    func testTheRowAwaitsTheAnswerBeforeTheRequestCanLeave() async throws {
        let (bed, session) = try await upgradeBed()
        try await allowReader(bed)
        let upgrader = try XCTUnwrap(session.relayUpgrader)
        let queue = upgrader.queue
        upgrader.queue = { _, _ in throw QueueFault() }

        let outcome = await session.upgradeToRelay()

        XCTAssertEqual(outcome, .underWay(.requested))
        let named = try XCTUnwrap(try bed.row()?.link.relayUpgrade)
        XCTAssertFalse(named.askQueued)
        let id = try XCTUnwrap(named.requestID)
        let none = try await queuedRequests(session)
        XCTAssertTrue(none.isEmpty)

        upgrader.queue = queue
        await session.outbox.holdFlushes()
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()

        let queued = try await queuedRequests(session)
        XCTAssertEqual(queued, [id], "the same id")
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.askQueued, true)
        try await bed.writeRejection(RelayUpgrade.notPaying, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .notPaying)
        await session.outbox.releaseFlushes()
    }

    /// A restart after a refusal that decides nothing (the account read fails) is `.waiting`, not the old refusal, and
    /// the resumer runs it once the relay answers.
    func testARestartAfterARefusalThatDecidesNothingWaits() async throws {
        let (bed, session) = try await requestedBed()
        try await bed.writeRejection(RelayUpgrade.notPaying, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .notPaying)
        bed.relayOps.fail("accountState", with: HostedRelayPairing.Refusal.unreachable)

        let outcome = await session.upgradeToRelay()

        XCTAssertEqual(outcome, .waiting)
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()
        let upgrade = try XCTUnwrap(try bed.row()?.link.relayUpgrade)
        XCTAssertNil(upgrade.refusal)
        XCTAssertEqual(upgrade.step, .requested)
    }

    /// The same after a switch the hub has gone back from: `.waiting`, not `.switched`.
    func testARestartAfterASwitchThatDecidesNothingWaits() async throws {
        let (bed, session) = try await requestedBed()
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .cloudKit)
        let onRelay = try await bed.fetchAndFollow(session)
        try await bed.writeSwitch(target: .cloudKit, epoch: 3, on: .relay)
        let back = try await bed.fetchAndFollow(onRelay)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .switched)
        try await bed.publishRelayKeybox(epoch: 3, withKeys: true) // the hub's data zone holds its current epoch
        bed.relayOps.fail("accountState", with: HostedRelayPairing.Refusal.unreachable)

        let outcome = await back.upgradeToRelay()

        XCTAssertEqual(outcome, .waiting)
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
    }

    func testTooSoonKeepsRetryAt() async throws {
        let (bed, session) = try await requestedBed()

        try await bed.writeRejection(RelayUpgrade.tooSoon, retryAfter: 240, on: .cloudKit)
        try await fetch(bed, session)

        let retryAt = bed.clock.now.addingTimeInterval(240)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .tooSoon(retryAt: retryAt))
        XCTAssertEqual(
            RelayUpgradeRefusal.tooSoon(retryAt: retryAt).message(macName: "Work Mac", now: bed.clock.now),
            "Switching to Relay is possible again in 4 min")
        bed.clock.advance(300)
        await bed.root.resumeRelayUpgrades()
        let asked = try await switchRequests(bed, session)
        XCTAssertEqual(asked.count, 1, "nothing is retried by itself")
    }

    func testNotPayingEndsTheUpgrade() async throws {
        let (bed, session) = try await requestedBed()

        try await bed.writeRejection(RelayUpgrade.notPaying, on: .cloudKit)
        try await fetch(bed, session)

        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .notPaying)
        XCTAssertTrue(bed.relayOps.slots.contains(bed.mac.deviceID), "the slot is kept")
        XCTAssertEqual(bed.relayOps.count("removeSlot"), 0)
    }

    func testUnavailableAsksAgainOnceAfterRetryAfter() async throws {
        let (bed, session) = try await requestedBed()

        try await bed.writeRejection(RelayUpgrade.unavailable, retryAfter: 60, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertNil(try bed.row()?.link.relayUpgrade?.refusal)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.retryAt, bed.clock.now.addingTimeInterval(60))

        bed.clock.advance(30)
        await bed.root.resumeRelayUpgrades()
        let early = try await switchRequests(bed, session)
        XCTAssertEqual(early.count, 1, "not before retry_after_s")

        bed.clock.advance(30)
        await bed.root.resumeRelayUpgrades()
        let again = try await switchRequests(bed, session)
        XCTAssertEqual(again.count, 2, "asked once more")
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.requestID, again.last?.id)

        try await bed.writeRejection(RelayUpgrade.unavailable, retryAfter: 60, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .unavailable)
        bed.clock.advance(120)
        await bed.root.resumeRelayUpgrades()
        let after = try await switchRequests(bed, session)
        XCTAssertEqual(after.count, 2, "only one automatic new request")
    }

    func testAnUnknownReasonIsReadAsUnavailable() async throws {
        let (bed, session) = try await requestedBed()

        try await bed.writeRejection("reason_from_a_newer_hub", retryAfter: 60, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertNil(try bed.row()?.link.relayUpgrade?.refusal)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.retryAt, bed.clock.now.addingTimeInterval(60),
                       "one automatic new request, not left at .requested")

        bed.clock.advance(60)
        await bed.root.resumeRelayUpgrades()
        let again = try await switchRequests(bed, session)
        XCTAssertEqual(again.count, 2, "asked once more")

        try await bed.writeRejection("reason_from_a_newer_hub", retryAfter: 60, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .unavailable)
        XCTAssertEqual(
            RelayUpgradeRefusal.unavailable.message(macName: "Work Mac", now: bed.clock.now),
            "Work Mac couldn't switch right now. Try again in a minute.")
    }

    func testNotSupportedEndsTheUpgrade() async throws {
        let (bed, session) = try await requestedBed()

        try await bed.writeRejection(RelayUpgrade.notSupported, on: .cloudKit)
        try await fetch(bed, session)

        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .notSupported)
        XCTAssertEqual(
            RelayUpgradeRefusal.notSupported.message(macName: "Work Mac", now: bed.clock.now),
            "Work Mac can't switch to Relay. Update Watchtower on it.")
    }

    func testARejectionCopyOnTheOtherTransportIsDeletedUnread() async throws {
        let (bed, session) = try await requestedBed()
        let rejection = try await bed.writeRejection(RelayUpgrade.unavailable, retryAfter: 60, on: .cloudKit)
        try await bed.writeControl(rejection, on: .relay)

        try await fetch(bed, session)
        XCTAssertTrue(try Bed.handled(session, rejection.id))
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()

        let upgrade = try XCTUnwrap(try bed.row()?.link.relayUpgrade)
        XCTAssertNil(upgrade.refusal, "the copy is not a second unavailable")
        XCTAssertFalse(upgrade.askedAgain)
        let onRelay = try await bed.relayMailbox().map(\.name)
        let wire = try TestPhone.transport().wireName(plain: rejection.recordName, zone: .relay)
        XCTAssertFalse(onRelay.contains(wire), "deleted unread")
    }

    // MARK: - A pending switch while iCloud is silent

    func testAPendingSwitchReadsTheRelayWhileEveryCloudKitFetchFails() async throws {
        let cloudFetch = RemoteFetchRecorder()
        let (bed, session) = try await requestedBed(cloudFetch: cloudFetch)
        cloudFetch.failing = true
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        bed.clock.advance(31)
        try await fetch(bed, session)
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit, "a failed fetch resumes nothing")

        await bed.tickPendingSwitch(session)
        await bed.root.routeMoves[hubID]?.value

        XCTAssertEqual(try bed.row()?.link.transport, .relay)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .switched)
        XCTAssertEqual(try bed.session().route, .hostedRelay(macDeviceID: bed.mac.deviceID))
        XCTAssertFalse(session.pendingSwitch.isRunning, "the old session's timer went with it")
        XCTAssertFalse(try bed.session().pendingSwitch.isRunning, "nothing is pending")
    }

    /// The held fetch ends only by the transport's stop: the move reaches the relay while iCloud never answers.
    func testAPendingSwitchReadsTheRelayWhileACloudKitFetchNeverReturns() async throws {
        let (bed, session, cloudFetch, hung) = try await hungBed()

        await bed.tickPendingSwitch(session)

        XCTAssertEqual(cloudFetch.heldCount, 1, "the fetch still waits on CloudKit")
        XCTAssertEqual(try bed.row()?.link.transport, .relay)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .switched)
        try await pollBounded({ bed.moveTimer.waitingCount == 1 }, "the move does not time its wait")
        XCTAssertTrue(try bed.session() === session, "within the grace the old session stays")
        XCTAssertEqual(cloudFetch.cutCount, 0)

        bed.moveTimer.tick()
        try await pollBounded(
            { bed.root.env.session(hubID).map { $0 !== session } == true }, "no relay session opened while the fetch hung")
        XCTAssertEqual(try bed.session().route, .hostedRelay(macDeviceID: bed.mac.deviceID))
        XCTAssertEqual(cloudFetch.cutCount, 1, "the stop ended the fetch; the test never released it")
        let fetched = await hung.value
        XCTAssertFalse(fetched, "the cut fetch failed")
        let stops = await bed.sides.sessionCloud.last?.stops
        XCTAssertEqual(stops, 2, "the grace's stop, then the shutdown's")
        await bed.root.routeMoves[hubID]?.value
    }

    /// The hung call is the zone poll, a direct database call the engine's cancel does not reach: the real transport's
    /// own stop ends it, so the move still completes.
    func testARouteMoveEndsAFetchWhoseZonePollHangs() async throws {
        let cloudFetch = RemoteFetchRecorder()
        let (bed, session) = try await requestedBed(cloudFetch: cloudFetch)
        let engine = HungZonePollEngine()
        addTeardownBlock { engine.release() }
        let transport = CloudKitTransport(
            store: try .inMemory(), scope: .private, hubID: hubID, role: .phone, entitlementPresent: { true },
            zoneAdmin: NoZoneAdmin(), engineFactory: { _, _ in engine }, now: { Date() }, sleep: { _ in })
        await transport.start()
        cloudFetch.transport = transport
        let hung = Task { await session.refresh(.pull) }
        try await pollBounded({ engine.isPolling }, "no zone poll began")
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        bed.clock.advance(31)

        await bed.tickPendingSwitch(session)
        try await pollBounded({ bed.moveTimer.waitingCount == 1 }, "the move does not time its wait")
        XCTAssertTrue(try bed.session() === session, "within the grace the old session stays")
        bed.moveTimer.tick()

        try await pollBounded(
            { bed.root.env.session(hubID).map { $0 !== session } == true }, "no relay session opened while the zone poll hung")
        XCTAssertEqual(try bed.session().route, .hostedRelay(macDeviceID: bed.mac.deviceID))
        XCTAssertTrue(engine.isPolling, "the call itself never returned")
        _ = await hung.value
        await bed.root.routeMoves[hubID]?.value
    }

    /// A row that cannot be read may name another route: the wait for a hung fetch is bounded all the same, or this move
    /// and every later one behind it would wait for good.
    func testARouteMoveWithAnUnreadableRowDoesNotWaitForAHungFetchForGood() async throws {
        let (bed, _, cloudFetch, hung) = try await hungBed()
        try bed.registry.close()

        bed.root.moveSession(hubID: hubID)
        try await pollBounded({ bed.moveTimer.waitingCount == 1 }, "the move does not time its wait")
        bed.moveTimer.tick()
        await bed.root.routeMoves[hubID]?.value

        _ = await hung.value
        XCTAssertEqual(cloudFetch.cutCount, 1)
        XCTAssertNil(bed.root.env.session(hubID), "a session whose transport was stopped does not stay; the hub reads as unopened")
    }

    /// The row went back to iCloud during the grace: the stopped session would never fetch again, so it is rebuilt.
    func testACutOffSessionIsRebuiltWhenTheRowWentBack() async throws {
        let (bed, session, cloudFetch, hung) = try await hungBed()
        let before = try XCTUnwrap(try bed.row()?.link)
        await bed.tickPendingSwitch(session)
        try await pollBounded({ bed.moveTimer.waitingCount == 1 }, "the move does not time its wait")

        XCTAssertTrue(try bed.registry.updateLink(before))
        cloudFetch.holding = false
        bed.moveTimer.tick()
        await bed.root.routeMoves[hubID]?.value

        _ = await hung.value
        XCTAssertEqual(cloudFetch.cutCount, 1)
        XCTAssertFalse(try bed.session() === session, "a session with a stopped transport stayed")
        XCTAssertEqual(try bed.session().route, before.route)
    }

    func testARouteMoveDoesNotCutAFetchThatEndsWithinTheGrace() async throws {
        let (bed, session, cloudFetch, slow) = try await hungBed()
        await bed.tickPendingSwitch(session)
        try await pollBounded({ bed.moveTimer.waitingCount == 1 }, "the move does not time its wait")

        cloudFetch.release()
        await bed.root.routeMoves[hubID]?.value

        let fetched = await slow.value
        XCTAssertTrue(fetched, "the fetch ran to its end")
        XCTAssertEqual(cloudFetch.cutCount, 0)
        XCTAssertEqual(bed.moveTimer.waitingCount, 0, "the grace ended with the fetch")
        let stops = await bed.sides.sessionCloud.last?.stops
        XCTAssertEqual(stops, 1, "only the shutdown stopped the transport")
        XCTAssertEqual(try bed.session().route, .hostedRelay(macDeviceID: bed.mac.deviceID))
    }

    /// A tick finds the relay whatever ran just before it: `resumeAfterFetch`'s limit is not the timer's.
    func testATickReadsTheRelayRightAfterAnotherResume() async throws {
        let cloudFetch = RemoteFetchRecorder()
        let (bed, session) = try await requestedBed(cloudFetch: cloudFetch)
        bed.clock.advance(15)
        await bed.root.resumeRelayUpgrades()
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        bed.clock.advance(15)

        await bed.tickPendingSwitch(session)

        XCTAssertEqual(try bed.row()?.link.transport, .relay, "one interval of the timer, half of one since the resume")
        await bed.root.routeMoves[hubID]?.value
    }

    func testATickJoinsAnUpgradePassInFlight() async throws {
        let (bed, session) = try await requestedBed()
        let upgrader = try XCTUnwrap(session.relayUpgrader)
        var link = try XCTUnwrap(try bed.row()?.link)
        link.relayUpgrade?.askQueued = false
        XCTAssertTrue(try bed.registry.updateLink(link))
        let gate = StepLog()
        upgrader.queue = { _, _ in
            if gate.append("queue") == 1 { await gate.park() }
            throw QueueFault()
        }
        bed.clock.advance(31)
        upgrader.resumeOnTimer()
        try await pollBounded({ gate.parked }, "no pass started")

        for _ in 0..<3 {
            bed.clock.advance(31)
            upgrader.resumeOnTimer()
        }
        gate.unpark()
        await upgrader.idle()
        XCTAssertEqual(gate.all.count, 1, "the ticks behind a slow pass queued none")

        bed.clock.advance(31)
        upgrader.resumeOnTimer()
        await upgrader.idle()
        XCTAssertEqual(gate.all.count, 2, "the next tick starts one again")
    }

    /// A tick's pass that has not begun when the app leaves reads nothing.
    func testATicksPassReadsNothingOnceTheAppLeft() async throws {
        let cloudFetch = RemoteFetchRecorder()
        let (bed, session) = try await requestedBed(cloudFetch: cloudFetch)
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        bed.clock.advance(31)

        session.relayUpgrader?.resumeOnTimer()
        session.setActive(false)
        await session.relayUpgrader?.idle()

        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit, "no relay read in the background")
    }

    /// The app leaves during a tick's queue step: the request's relay copy waits for the return and goes out then, once,
    /// under the same control id.
    func testTheRelayCopyATickLeftUnwrittenGoesOutOnTheReturn() async throws {
        let (bed, session, id) = try await owedCopyBed()

        session.setActive(true)
        await bed.root.resumeRelayUpgrades()
        let sent = try await bed.relayControls(.transportSwitch)
        XCTAssertEqual(sent.map(\.id), [id])
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.relayCopyOwed, false)

        let saves = bed.relaySaves
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(bed.relaySaves, saves, "written once")
        let onCloud = try await switchRequests(bed, session)
        XCTAssertEqual(onCloud.map(\.id), [id], "one request, on both transports")
    }

    /// Killed with the copy unwritten: the mark is on the row, so the relaunch sends it under the same id.
    func testARelaunchSendsTheRelayCopyATickLeftUnwritten() async throws {
        let (bed, _, id) = try await owedCopyBed()

        try await bed.relaunch(self)
        _ = try await booted(bed)
        await bed.root.resumeRelayUpgrades()

        let sent = try await bed.relayControls(.transportSwitch)
        XCTAssertEqual(sent.map(\.id), [id])
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.relayCopyOwed, false)
    }

    /// The hub answered on iCloud before the return: the request ended, and its relay copy never goes out.
    func testTheRelayCopyOfAnEndedRequestIsNeverSent() async throws {
        let (bed, session, _) = try await owedCopyBed()
        try await bed.writeRejection(RelayUpgrade.notPaying, on: .cloudKit)
        try await fetch(bed, session)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .notPaying)

        session.setActive(true)
        await bed.root.resumeRelayUpgrades()

        let sent = try await bed.relayControls(.transportSwitch)
        XCTAssertTrue(sent.isEmpty)
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.relayCopyOwed, false)
    }

    /// A record an earlier build wrote reads as owing no copy.
    func testAnUpgradeRecordWithoutTheRelayCopyMarkOwesNone() throws {
        let record = RelayUpgradeRecord(step: .requested, requestID: "r", askQueued: true, relayCopyOwed: true)
        let data = try JSONEncoder().encode(record)
        XCTAssertEqual(try JSONDecoder().decode(RelayUpgradeRecord.self, from: data), record, "a kill keeps the mark")
        var json = try XCTUnwrap(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        json["relayCopyOwed"] = nil
        let earlier = try JSONSerialization.data(withJSONObject: json)
        XCTAssertFalse(try JSONDecoder().decode(RelayUpgradeRecord.self, from: earlier).relayCopyOwed)
    }

    /// The app leaves while a tick reads the relay mailbox: the answer read there is handled by the next foreground
    /// pass, with no relay call in between.
    func testAnAnswerReadAsTheAppLeavesWaitsForTheReturn() async throws {
        let (bed, session) = try await requestedBed(cloudFetch: RemoteFetchRecorder())
        let answer = try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        let upgrader = try XCTUnwrap(session.relayUpgrader)
        let reads = StepLog()
        upgrader.afterMailboxRead = {
            if reads.append("read") == 1 { session.setActive(false) }
        }
        let asked = bed.relayOps.count("accountState")
        bed.clock.advance(31)

        await bed.tickPendingSwitch(session)

        XCTAssertEqual(reads.all.count, 1)
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit)
        XCTAssertFalse(try Bed.handled(session, answer.id))
        XCTAssertEqual(bed.relayOps.count("accountState"), asked, "no relay call once the app left")
        let kept = try await bed.relayMailbox()
        let wire = try TestPhone.transport().wireName(plain: answer.recordName, zone: .relay)
        XCTAssertTrue(kept.contains { $0.name == wire }, "left for the next pass")

        session.setActive(true)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.transport, .relay)
        await bed.root.routeMoves[hubID]?.value
    }

    /// A rejection found there waits as an answer does: not handled and not deleted once the app left.
    func testARejectionReadAsTheAppLeavesWaitsForTheReturn() async throws {
        let (bed, session) = try await requestedBed(cloudFetch: RemoteFetchRecorder())
        let rejection = try await bed.writeRejection(RelayUpgrade.notSupported, on: .relay)
        let upgrader = try XCTUnwrap(session.relayUpgrader)
        let reads = StepLog()
        upgrader.afterMailboxRead = {
            if reads.append("read") == 1 { session.setActive(false) }
        }
        bed.clock.advance(31)

        await bed.tickPendingSwitch(session)

        XCTAssertEqual(reads.all.count, 1)
        XCTAssertNil(try bed.row()?.link.relayUpgrade?.refusal)
        XCTAssertFalse(try Bed.handled(session, rejection.id))
        let kept = try await bed.relayMailbox()
        let wire = try TestPhone.transport().wireName(plain: rejection.recordName, zone: .relay)
        XCTAssertTrue(kept.contains { $0.name == wire }, "left for the next pass")

        session.setActive(true)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.refusal, .notSupported)
        XCTAssertTrue(try Bed.handled(session, rejection.id))
    }

    /// An unreadable registry says nothing about the request: that tick is skipped and the timer goes on.
    func testAnUnreadableRowSkipsATickAndKeepsThePendingSwitchTimer() async throws {
        let cloudFetch = RemoteFetchRecorder()
        let (bed, session) = try await requestedBed(cloudFetch: cloudFetch)
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        bed.clock.advance(31)
        let (read, readOnRow) = (session.readLinkOnRow, session.linkOnRow)
        session.readLinkOnRow = { throw QueueFault() }
        session.linkOnRow = { nil }

        await bed.tickPendingSwitch(session)
        XCTAssertTrue(session.pendingSwitch.isRunning, "a failed read is not \"nothing pending\"")
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit, "the tick was skipped")

        (session.readLinkOnRow, session.linkOnRow) = (read, readOnRow)
        await bed.tickPendingSwitch(session)
        XCTAssertEqual(try bed.row()?.link.transport, .relay)
        await bed.root.routeMoves[hubID]?.value
    }

    /// Away from the foreground nothing reads the relay; the return starts the timer again.
    func testThePendingSwitchTimerRunsInTheForegroundOnly() async throws {
        let (cloudFetch, sessionClock) = (RemoteFetchRecorder(), MutableClock())
        let (bed, session) = try await requestedBed(cloudFetch: cloudFetch, sessionClock: sessionClock)
        cloudFetch.failing = true
        XCTAssertTrue(session.pendingSwitch.isRunning, "the filed request started it")

        session.setActive(false)
        XCTAssertFalse(session.pendingSwitch.isRunning)
        try await pollBounded({ bed.switchTimer.waitingCount == 0 }, "the timer's wait goes on")
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        bed.clock.advance(31)
        bed.switchTimer.tick()
        await session.relayUpgrader?.idle()
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit, "no relay read in the background")

        // Past the peek rule, so the return fetches (and fails) instead of applying what is buffered.
        sessionClock.advance(60)
        session.setActive(true)
        await session.waitForFetches()
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit)
        await bed.tickPendingSwitch(session)
        await bed.root.routeMoves[hubID]?.value
        XCTAssertEqual(try bed.row()?.link.transport, .relay)
    }

    /// A launch with the request already on the row starts the timer; a session with nothing pending has none.
    func testALaunchAtRequestedStartsThePendingSwitchTimer() async throws {
        let (bed, session) = try await upgradeBed()
        XCTAssertFalse(session.pendingSwitch.isRunning, "nothing is pending")
        try seed(bed, .requested, mac: bed.mac.deviceID)

        try await bed.relaunch(self)

        XCTAssertTrue(try bed.session().pendingSwitch.isRunning)
        _ = try await booted(bed)
    }

    // MARK: - Unlink

    func testUnlinkingAnUpgradingICloudLinkFreesItsSlot() async throws {
        let (bed, session) = try await upgradeBed()
        let outcome16 = await session.upgradeToRelay()
        XCTAssertNil(outcome16.refusal)
        let mac = bed.mac.deviceID
        XCTAssertTrue(bed.relayOps.slots.contains(mac))
        bed.relayOps.fail("removeSlot", with: HostedRelayPairing.Refusal.unreachable)

        await bed.root.linking.unlink(hubID)

        XCTAssertEqual(bed.relayOps.count("removeSlot"), 1)
        XCTAssertNil(try bed.row())
        let farewell = try await deviceRecord(bed)
        XCTAssertEqual(farewell?.unlinked, true, "the farewell first, over iCloud")
        XCTAssertEqual(try bed.registry.pendingSlotRemovals(), [mac], "kept for a retry at launch")

        await bed.root.becameActive().value

        XCTAssertEqual(bed.relayOps.count("removeSlot"), 2)
        XCTAssertFalse(bed.relayOps.slots.contains(mac))
        XCTAssertEqual(try bed.registry.pendingSlotRemovals(), [])

        // An unlink before `add_slot` calls no relay op.
        let (early, earlySession) = try await upgradeBed()
        early.relayOps.fail("vouch", with: HostedRelayPairing.VouchRefusal.hubNotOnRelay)
        let outcome17 = await earlySession.upgradeToRelay()
        XCTAssertEqual(outcome17.refusal, .vouch(.hubNotOnRelay))
        let ops = early.relayOps.ops
        await early.root.linking.unlink(hubID)
        XCTAssertNil(try early.row())
        XCTAssertEqual(early.relayOps.ops, ops)
    }

    /// A kill after `add_slot` and before its step was saved leaves `.addingSlot` with no `slotSince`: an unlink still
    /// frees whatever slot the relay may hold for the Mac (`NOT_FOUND` counts as freed).
    func testUnlinkingAtAddingTheSlotFreesItsSlot() async throws {
        let (bed, _) = try await upgradeBed()
        let mac = bed.mac.deviceID
        try seed(bed, .addingSlot, mac: mac)
        bed.relayOps.slots = [mac]

        await bed.root.linking.unlink(hubID)

        XCTAssertNil(try bed.row())
        XCTAssertEqual(bed.relayOps.ops, ["removeSlot \(mac)"])
        XCTAssertTrue(bed.relayOps.slots.isEmpty)
        XCTAssertEqual(try bed.registry.pendingSlotRemovals(), [])
    }

    // MARK: - Helpers

    /// The bed: an iCloud link naming no relay id for its Mac, its booted session on the ordered path (or not), the
    /// grant naming the Mac's relay identity (or not), the phone no reader of the Mac's data zone yet.
    private func upgradeBed(
        ordered: Bool = true,
        macRelay: Bool = true,
        relayOff: Bool = false,
        cloudFetch: RemoteFetchRecorder? = nil,
        sessionClock: MutableClock? = nil
    ) async throws -> (Bed, HubSession) {
        let bed = try await Bed.make(
            self,
            on: .cloudKit,
            macRelayID: false,
            relayOff: relayOff,
            sessionClock: sessionClock,
            cloudFetch: cloudFetch)
        try await bed.fake.pair(mac: bed.mac.deviceID, phones: [])
        let session = try bed.session()
        await session.waitForBoot()
        try await bed.publishGrant(ordered: ordered, macRelay: macRelay)
        try await fetch(bed, session)
        await session.epochAckWork?.value
        await session.outbox.drain()
        let onOrderedPath = try await session.outbox.orderedActions()
        XCTAssertEqual(onOrderedPath, ordered)
        return (bed, session)
    }

    /// A phone back on iCloud after its subscription lapsed, as #4056 found it: it followed the hub from the relay (its
    /// ephemeral keys erased), iCloud's data zone still holds the marker of the hub's earlier move to the relay, and
    /// the relay's holds a keybox sealed to the erased offer that the phone, away before the lapse, never read.
    private func lapsedBed(
        keyboxEpoch: UInt32 = 1, relayHTTP: ((any RelayHTTP) -> any RelayHTTP)? = nil
    ) async throws -> (Bed, HubSession) {
        let bed = try await Bed.make(
            self, on: .relay, relayHTTP: relayHTTP, relaySockets: relayHTTP == nil ? nil : { _ in NoSocketDialer() })
        let first = try await bed.orderedSession()
        let offer = try XCTUnwrap(try bed.keys.hubLink(hubID)?.offeredKX?.publicKey)
        try await bed.writeMarker(target: .relay, epoch: 1, on: .cloudKit)
        try await bed.writeSwitch(target: .cloudKit, epoch: 2, on: .relay)
        let session = try await bed.fetchAndFollow(first)
        XCTAssertEqual(try bed.row()?.link.transport, .cloudKit)
        XCTAssertNil(try bed.keys.hubLink(hubID)?.offeredKX, "erased on the follow")
        try await bed.publishGrant(ordered: true, macRelay: true)
        try await fetch(bed, session)
        XCTAssertNil(try bed.row()?.link.hubOnRelayAt, "the phone knows of no hub on the relay without it")
        XCTAssertTrue(session.runsOnRelay(), "the old marker on iCloud says relay")
        // Published last here so that this phone's relay store never read it: one it read is compacted there, is not
        // found again, and holds nothing.
        try await bed.publishRelayKeybox(epoch: keyboxEpoch, sealedTo: offer)
        return (bed, session)
    }

    /// A phone on iCloud whose stored marker there says relay in epoch `stored`, a keyless keybox of epoch 1 on the
    /// relay: only the comparison with the relay's own marker decides.
    private func comparisonBed(stored: UInt32?) async throws -> (Bed, HubSession) {
        let (bed, session) = try await upgradeBed()
        // The phone holds epoch 4: a stored marker above its newest epoch would mark the row (`hubOnRelayAt`), which
        // holds the step without any comparison.
        _ = try bed.keys.updateHubLink(hubID) { try $0.adding(TestPhone.keyboxKeys(epoch: 4)) }
        try await bed.writeMarker(target: .relay, epoch: stored)
        try await fetch(bed, session)
        XCTAssertTrue(session.runsOnRelay())
        XCTAssertNil(try bed.row()?.link.hubOnRelayAt, "the stored marker alone says relay")
        try await allowReader(bed, keybox: (1, false))
        return (bed, session)
    }

    /// Epoch 1 superseded more than 7 days ago, dropped at this key write.
    private func dropFirstEpoch(_ bed: Bed) throws {
        let old = Date().addingTimeInterval(-HubLinkKeys.previousEpochGrace - 60)
        let kept = try bed.keys.updateHubLink(hubID) { link in
            var link = link
            for index in link.epochs.indices where link.epochs[index].epoch == 1 { link.epochs[index].supersededAt = old }
            return link
        }
        XCTAssertEqual(kept?.epochs.map(\.epoch), [2], "the switch's epoch alone is left")
    }

    /// Use Relay waits, though `marker` on the relay names iCloud and opens on this phone.
    private func assertHeld(
        _ bed: Bed, _ session: HubSession, by marker: CloudRecord, line: UInt = #line
    ) async throws {
        let opened = try TestE2E.opener(store: bed.keys).open(wireName: marker.recordName, envelope: marker.payload)
        XCTAssertEqual(try TransportMarker.decode(opened.payload).target, .cloudKit, line: line)
        let outcome = await session.upgradeToRelay()
        XCTAssertEqual(outcome, .underWay(.awaitingReader), line: line)
        let none = try await switchRequests(bed, session)
        XCTAssertTrue(none.isEmpty, line: line)
    }

    /// The next pass, with `marker` on the relay now, asks for the switch.
    private func assertAsks(_ bed: Bed, after marker: CloudRecord, line: UInt = #line) async throws {
        bed.clock.advance(31)
        await bed.root.resumeRelayUpgrades()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested, "\(marker.recordName) releases", line: line)
    }

    /// An upgrade that asked for the switch (the phone a reader).
    private func requestedBed(
        cloudFetch: RemoteFetchRecorder? = nil, sessionClock: MutableClock? = nil
    ) async throws -> (Bed, HubSession) {
        let (bed, session) = try await upgradeBed(cloudFetch: cloudFetch, sessionClock: sessionClock)
        try await allowReader(bed)
        let outcome19 = await session.upgradeToRelay()
        XCTAssertNil(outcome19.refusal)
        await session.outbox.drain()
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.step, .requested)
        return (bed, session)
    }

    /// A requested upgrade whose session's fetch hangs on iCloud, the hub's answer on the relay.
    private func hungBed() async throws -> (Bed, HubSession, RemoteFetchRecorder, Task<Bool, Never>) {
        let cloudFetch = RemoteFetchRecorder()
        let (bed, session) = try await requestedBed(cloudFetch: cloudFetch)
        addTeardownBlock { @MainActor in cloudFetch.release() }
        cloudFetch.holding = true
        let hung = Task { await session.refresh(.pull) }
        try await pollBounded({ cloudFetch.heldCount == 1 }, "no fetch began")
        try await bed.writeSwitch(target: .relay, epoch: 2, on: .relay)
        bed.clock.advance(31)
        return (bed, session, cloudFetch, hung)
    }

    /// A requested upgrade whose tick queued the request and then found the app gone, its relay copy unwritten; the
    /// request's id.
    private func owedCopyBed() async throws -> (Bed, HubSession, String) {
        let (bed, session) = try await upgradeBed(cloudFetch: RemoteFetchRecorder())
        try await allowReader(bed)
        let upgrader = try XCTUnwrap(session.relayUpgrader)
        let queue = upgrader.queue
        // The first queue step fails: the row names the request, which is in no queue and in no mailbox.
        upgrader.queue = { _, _ in throw QueueFault() }
        _ = await session.upgradeToRelay()
        let id = try XCTUnwrap(try bed.row()?.link.relayUpgrade?.requestID)
        upgrader.queue = { session, id in
            try await queue(session, id)
            session.setActive(false)
        }
        bed.clock.advance(31)
        await bed.tickPendingSwitch(session)
        upgrader.queue = queue
        let sent = try await bed.relayControls(.transportSwitch)
        XCTAssertTrue(sent.isEmpty, "nothing reaches the relay once the app left")
        XCTAssertEqual(try bed.row()?.link.relayUpgrade?.askQueued, true)
        return (bed, session, id)
    }

    /// A bed whose row holds an upgrade at `step` (as a kill there leaves it), relaunched.
    private func relaunched(at step: RelayUpgradeStep) async throws -> Bed {
        let (bed, _) = try await upgradeBed()
        try seed(bed, step)
        try await bed.relaunch(self)
        _ = try await booted(bed)
        return bed
    }

    private func seed(_ bed: Bed, _ step: RelayUpgradeStep, mac: String? = nil) throws {
        var link = try XCTUnwrap(bed.row()?.link)
        link.relayUpgrade = RelayUpgradeRecord(step: step, macDeviceID: mac)
        XCTAssertTrue(try bed.registry.updateLink(link))
    }

    /// The relaunched root's session, booted.
    private func booted(_ bed: Bed) async throws -> HubSession {
        let session = try bed.session()
        await session.waitForBoot()
        await session.outbox.drain()
        return session
    }

    /// The Mac names the phone a reader of its data zone (its `set_hub_readers`). A Mac on iCloud writes no keybox
    /// there, so none is published unless `keybox` names one: a hub on the relay's, with its keys or without (relay
    /// client Phase 5, "Coming back").
    private func allowReader(_ bed: Bed, keybox: (epoch: UInt32, withKeys: Bool)? = nil) async throws {
        try await bed.fake.pair(mac: bed.mac.deviceID, phones: [bed.phone.deviceID])
        if let keybox { try await bed.publishRelayKeybox(epoch: keybox.epoch, withKeys: keybox.withKeys) }
    }

    /// The row as left by an opened `hub_on_relay`: the hub runs on the relay without this phone.
    private func markHubOnRelay(_ bed: Bed) throws {
        var link = try XCTUnwrap(bed.row()?.link)
        link.hubOnRelayAt = bed.clock.now
        XCTAssertTrue(try bed.registry.updateLink(link))
    }

    /// One fetch, then the passes it started.
    private func fetch(_ bed: Bed, _ session: HubSession) async throws {
        try await bed.fetch(session)
        await session.relayUpgrader?.idle()
        await session.outbox.drain()
    }

    /// The `transport_switch` controls in the session's outbox queue, not written yet.
    private func queuedRequests(_ session: HubSession) async throws -> [String] {
        try await session.store.reader.read { db in
            try String.fetchAll(db, sql: "SELECT control_id FROM outbound_controls WHERE kind = 'transport_switch'")
        }
    }

    /// Every `transport_switch` the phone wrote on iCloud, after the outbox's flush.
    private func switchRequests(_ bed: Bed, _ session: HubSession) async throws -> [ControlPayload] {
        await session.outbox.drain()
        return try await bed.cloudControls(.transportSwitch)
    }

    /// The phone's `device` record on iCloud, opened; nil when none was written.
    private func deviceRecord(_ bed: Bed) async throws -> DevicePayload? {
        let opened = try await TestPhone.transport(over: bed.cloud.inner).changes(in: .relay, since: nil).changed
        return try opened.last { $0.kind == RelayRecordKind.device.rawValue }
            .map { try RelayCoder.makeDecoder().decode(DevicePayload.self, from: $0.payload) }
    }

    /// The relay id `FakeRelayOps` signs for.
    private func proofID() throws -> String {
        RelayIDs.deviceID(publicKey: FakeRelayOps.relayKey.publicKey.rawRepresentation)
    }

    private func encoded(_ payload: DevicePayload) throws -> Data {
        try RelayCoder.makeEncoder().encode(payload)
    }

    /// This phone's ordered grant with the given relay pair.
    private func publishGrant(_ bed: Bed, relayDeviceID: String, relayAuthPub: String) async throws {
        let grant = DeviceGrant(
            deviceID: TestE2E.deviceID.uuidString, hubID: hubID, name: "Colleague A's iPhone", scope: .private,
            linked: true, typingAllowed: true, startSessionsAllowed: true, mayStartSessions: true, orderedActions: 1,
            transports: ["cloudkit", "relay"], relayDeviceID: relayDeviceID, relayAuthPub: relayAuthPub)
        try await TestPhone.hub(over: bed.cloud.inner).save([try TestPhone.grantRecord(grant, modifiedAt: Date())])
    }

    /// Yields until `condition` holds; no wall-clock cap (a hang runs until the CI step's timeout).
    private func waitUntil(_ condition: () -> Bool) async throws {
        while !condition() {
            await Task.yield()
        }
    }
}

/// The queue step's failure in a test.
private struct QueueFault: Error {}

/// Once armed, answers the next read of a data zone from its cursor with `TOKEN_EXPIRED` (the zone's resync starts), and
/// once more past the resync's page that holds the named record: the resync stalls there.
private final class StallingHTTP: @unchecked Sendable {
    private enum Step { case idle, armed(String), resyncing(String), refusing, stalled }

    private let step = OSAllocatedUnfairLock(initialState: Step.idle)

    var didStall: Bool { step.withLock { if case .stalled = $0 { true } else { false } } }

    func stallAfterPage(with record: String) { step.withLock { $0 = .armed(record) } }

    func wrap(_ inner: any RelayHTTP) -> any RelayHTTP { Wrapped(inner: inner, stall: self) }

    private static func readsDataZone(_ body: Data) -> Bool {
        guard let request = try? Relay_V1_Request(serializedBytes: body), case .changes(let changes)? = request.op else { return false }
        return changes.zone.hasPrefix("data/") && changes.sinceSeq > 0
    }

    private func refuses() -> Bool {
        step.withLock { step in
            switch step {
            case .armed(let record): step = .resyncing(record)
            case .refusing: step = .stalled
            case .idle, .resyncing, .stalled: return false
            }
            return true
        }
    }

    private func served(_ body: Data) {
        guard let response = try? Relay_V1_Response(serializedBytes: body), case .changes(let page)? = response.result else { return }
        step.withLock { step in
            if case .resyncing(let record) = step, page.changed.contains(where: { $0.name == record }) { step = .refusing }
        }
    }

    private struct Wrapped: RelayHTTP {
        let inner: any RelayHTTP
        let stall: StallingHTTP

        func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
            if readsDataZone(body), stall.refuses() {
                var response = Relay_V1_Response()
                response.error.code = .tokenExpired
                return (410, try response.serializedData())
            }
            let answer = try await inner.post(url, body: body, headers: headers)
            stall.served(answer.body)
            return answer
        }

        func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
            try await inner.put(url, file: file, headers: headers)
        }

        func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
            try await inner.get(url, to: file, maxBytes: maxBytes, headers: headers)
        }
    }
}

/// An engine whose zone poll never returns, whatever cancels it, until `release()`; everything else answers at once.
private final class HungZonePollEngine: SyncEngineDriving, @unchecked Sendable {
    private let lock = NSLock()
    private var polling: CheckedContinuation<Void, Never>?

    var isPolling: Bool { lock.withLock { polling != nil } }

    func release() {
        let held = lock.withLock {
            defer { polling = nil }
            return polling
        }
        held?.resume()
    }

    func fetchZoneChanges(_ zoneID: CKRecordZone.ID, since token: Data?) async throws -> PolledZoneChanges {
        await withCheckedContinuation { call in lock.withLock { polling = call } }
        return PolledZoneChanges(modifications: [], deletions: [], changeToken: Data("t".utf8), moreComing: false)
    }

    func add(pendingDatabaseChanges changes: [CKSyncEngine.PendingDatabaseChange]) {}
    func add(pendingRecordZoneChanges changes: [CKSyncEngine.PendingRecordZoneChange]) {}
    func fetchChanges(scope zoneIDs: [CKRecordZone.ID]) async throws {}
    func sendChanges(scope zoneIDs: [CKRecordZone.ID]) async throws {}
    func existingZoneNames() async throws -> Set<String> { Set(CloudZoneID.allCases.map(\.rawValue)) }
    func cancelOperations() async {}
}

private struct NoZoneAdmin: CloudZoneAdministering {
    func zoneIDs() async throws -> [CKRecordZone.ID] { [] }
    func record(_ id: CKRecord.ID) async throws -> CKRecord? { nil }
    func deleteZones(_ ids: [CKRecordZone.ID]) async throws {}
}

@MainActor
extension Bed {
    /// The save calls the relay got.
    var relaySaves: Int { fake.log.filter { if case .save = $0 { true } else { false } }.count }

    /// The hub's `transport_switch_rejected{reason, retry_after_s}` for this phone on `route`.
    @discardableResult
    func writeRejection(_ reason: String, retryAfter: UInt32? = nil, on route: TransportKind) async throws -> ControlPayload {
        let control = ControlPayload(
            id: UUID().uuidString, kind: .transportSwitchRejected, deviceID: TestE2E.deviceID.uuidString, hubID: hubID,
            reason: reason, retryAfterS: retryAfter)
        try await writeControl(control, on: route)
        return control
    }
}
