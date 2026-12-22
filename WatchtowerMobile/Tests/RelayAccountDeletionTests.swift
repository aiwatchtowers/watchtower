import Foundation
import WatchtowerHostedRelay
import WatchtowerRelayProto
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Macs' side of a deletion, scripted: which farewells the relay saves, what was kept, dropped and unlinked. It
/// stands for state on disk, so a restart keeps it.
@MainActor
final class FakeDeletionTowers: RelayDeletionTowers {
    var relayMacs: [RelayDeletionMac]
    var cloudMacs: [RelayDeletionMac] = []
    /// The Macs whose farewell the relay saves.
    var delivers: Set<String>
    private(set) var sent: [String] = []
    private(set) var kept: Set<String> = []
    private(set) var dropped: [String] = []
    private(set) var unlinked: [String] = []
    private(set) var freed: [String] = []
    private(set) var lapses = 0
    private(set) var pendingDrops = 0
    /// `sendFarewell` waits until `release()`.
    var parks = false
    private(set) var parked = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    init(_ macs: [RelayDeletionMac]) {
        relayMacs = macs
        delivers = Set(macs.map(\.relayID))
    }

    func release() {
        parks = false
        let parked = waiters
        waiters = []
        for waiter in parked { waiter.resume() }
    }

    func relayOnlyMacs() -> [RelayDeletionMac] { relayMacs }
    func iCloudMacs() -> [RelayDeletionMac] { cloudMacs }

    func sendFarewell(_ mac: RelayDeletionMac) async -> Bool {
        if parks {
            parked = true
            await withCheckedContinuation { waiters.append($0) }
        }
        sent.append(mac.relayID)
        guard delivers.contains(mac.relayID) else {
            kept.insert(mac.relayID)
            return false
        }
        kept.remove(mac.relayID)
        return true
    }

    func dropFarewell(_ mac: RelayDeletionMac) {
        dropped.append(mac.relayID)
        kept.remove(mac.relayID)
    }

    func unlink(_ mac: RelayDeletionMac, freeSlot: Bool) async {
        relayMacs.removeAll { $0 == mac }
        unlinked.append(mac.relayID)
        if freeSlot { freed.append(mac.relayID) }
    }

    func lapseICloudMacs() async {
        lapses += 1
    }

    func dropPending() {
        pendingDrops += 1
        kept = []
    }
}

/// The relay account's deletion (#3349, Apple 5.1.1(v)) over `FakeHostedRelay`: the marker first, the farewells, the
/// call and its answers, the wipe, and what a kill, a lost answer, a locked Keychain or a restart leave. A restart is a
/// new `RelayAccountDeletion` over the same Keychain and defaults (`AccountBed(relaunching:)`).
@MainActor
final class RelayAccountDeletionTests: XCTestCase {
    private let work = RelayDeletionMac(relayID: "mac-work", name: "Work Mac")
    private let studio = RelayDeletionMac(relayID: "mac-studio", name: "Studio Mac")
    private var bed: AccountBed!
    private var towers: FakeDeletionTowers!

    override func setUp() async throws {
        bed = AccountBed()
        bed.boundToOrigin = true
        towers = FakeDeletionTowers([work, studio])
        try await bed.register()
    }

    private var marker: RelayDeletionMarker? {
        get throws { try bed.relay.deletionMarker() }
    }

    private var deleteCalls: Int {
        bed.ops.filter { $0 == "deleteAccount" }.count
    }

    /// The same phone after a kill or a relaunch.
    private func relaunch(reinstall: Bool = false) -> AccountBed {
        let next = AccountBed(relaunching: bed, reinstall: reinstall)
        next.boundToOrigin = true
        bed = next
        return next
    }

    /// The account deleted on the relay with no deletion of this app's: as by a run the app was killed in.
    private func deleteOnRelay() async throws {
        let account = try XCTUnwrap(try bed.relay.account())
        try await account.deleteAccount()
    }

    private func assertWiped(file: StaticString = #filePath, line: UInt = #line) throws {
        XCTAssertNil(try marker, "the marker goes last", file: file, line: line)
        XCTAssertFalse(try bed.relay.hasIdentity(), file: file, line: line)
        XCTAssertNil(bed.item("relay.account"), file: file, line: line)
        XCTAssertTrue(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey), file: file, line: line)
        XCTAssertEqual(bed.defaults.object(forKey: RelayAccountCenter.holdsSubscriptionKey) as? Bool, false, file: file, line: line)
        XCTAssertNil(bed.defaults.object(forKey: RelayAccountCenter.wasPayingKey), file: file, line: line)
    }

    // MARK: - The answer

    func testOkWipes() async throws {
        bed.defaults.set(true, forKey: RelayAccountCenter.wasPayingKey)
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .deleted(untold: []))
        try assertWiped()
        XCTAssertEqual(deleteCalls, 1)
        XCTAssertEqual(towers.sent.sorted(), [studio.relayID, work.relayID])
        XCTAssertEqual(towers.unlinked.sorted(), [studio.relayID, work.relayID])
        XCTAssertTrue(towers.freed.isEmpty, "a deleted account frees its slots itself")
        XCTAssertEqual(towers.lapses, 1)
        XCTAssertEqual(towers.pendingDrops, 1)
        XCTAssertEqual(bed.defaults.stringArray(forKey: RelayAccountDeletion.untoldKey), [])
    }

    func testAccountDeletedAnswerWipes() async throws {
        try await deleteOnRelay()
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .deleted(untold: []))
        try assertWiped()
    }

    func testNoAnswerKeepsMarkerAndResumes() async throws {
        bed.fake.crash()
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertEqual(try marker?.toldMacs.sorted(), [studio.relayID, work.relayID])
        XCTAssertTrue(try bed.relay.hasIdentity())
        XCTAssertTrue(bed.relay.registrationBlocked())

        bed.fake.restart()
        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(next.state, .deleted(untold: []))
        try assertWiped()
        XCTAssertEqual(towers.sent.count, 2, "no farewell twice")
    }

    /// The answer lost after the relay deleted: the repeat answers `ACCOUNT_DELETED` (or `Ok`), either is deleted.
    func testLostAnswerThenRepeatWipes() async throws {
        bed.fake.crashAfterNext("deleteAccount")
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        XCTAssertEqual(deletion.state, .waiting)

        bed.fake.restart()
        await deletion.start()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        try assertWiped()
    }

    func testForbiddenEndsDeletion() async throws {
        bed.fake.failNext("deleteAccount", with: .forbidden)
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac", "Studio Mac"]))
        XCTAssertNil(try marker)
        XCTAssertTrue(try bed.relay.hasIdentity(), "nothing deleted")
        XCTAssertTrue(bed.defaults.bool(forKey: RelayAccountDeletion.refusedKey))
        XCTAssertEqual(towers.freed.sorted(), [studio.relayID, work.relayID], "the told Macs' slots are freed")
        XCTAssertEqual(deleteCalls, 1, "FORBIDDEN is not repeated")

        // The next launch probes once: the account is there, the flag goes, nothing is sent again.
        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.refusedKey))
        XCTAssertEqual(next.state, .idle)
        XCTAssertEqual(deleteCalls, 1)
    }

    func testNotConfirmedErrorRepeatsOnce() async throws {
        bed.fake.failNext("deleteAccount", with: .unspecified)
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        XCTAssertEqual(deleteCalls, 2)
    }

    func testNotConfirmedTwiceIsRefused() async throws {
        bed.fake.failNext("deleteAccount", with: .unspecified, times: 2)
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac", "Studio Mac"]))
        XCTAssertEqual(deleteCalls, 2)
        XCTAssertNil(try marker)
        XCTAssertTrue(try bed.relay.hasIdentity())
    }

    /// The relay no longer knows the phone (its deletion is past the 35 days) but the marker is new: not this
    /// deletion's word, so nothing is wiped.
    func testUnauthenticatedNeverWipes() async throws {
        try await deleteOnRelay()
        bed.clock.advance(by: .seconds(RelayAccountDeletion.tombstoneLifetime + 86_400))
        let deletion = relaunch().makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac", "Studio Mac"]))
        XCTAssertTrue(try bed.relay.hasIdentity())
        XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
    }

    func testOldMarkerUnauthenticatedWipes() async throws {
        bed.fake.crashAfterNext("deleteAccount")
        await bed.makeDeletion(towers: towers).start()
        XCTAssertNotNil(try marker)

        bed.fake.restart()
        bed.clock.advance(by: .seconds(RelayAccountDeletion.tombstoneLifetime + 86_400))
        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(next.state, .deleted(untold: []))
        try assertWiped()
    }

    // MARK: - The Macs

    func testFailedFarewellNamedOnDeleted() async throws {
        towers.delivers = [work.relayID]
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .deleted(untold: ["Studio Mac"]))
        XCTAssertEqual(towers.unlinked.sorted(), [studio.relayID, work.relayID])
        XCTAssertTrue(towers.kept.isEmpty, "the wipe drops the kept farewell")
    }

    /// Each refusing answer: the told Mac is unlinked and its slot freed; the untold one keeps its link, and its kept
    /// farewell is dropped, never sent once the marker is gone.
    func testRefusedKeepsMacThatWasNotTold() async throws {
        for answer: Relay_V1_ErrorCode in [.forbidden, .unspecified] {
            try await setUp()
            towers.delivers = [work.relayID]
            bed.fake.failNext("deleteAccount", with: answer, times: 2)
            let deletion = bed.makeDeletion(towers: towers)
            await deletion.start()

            XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac"]), "\(answer)")
            XCTAssertEqual(towers.relayMacs, [studio], "\(answer)")
            XCTAssertEqual(towers.unlinked, [work.relayID], "\(answer)")
            XCTAssertEqual(towers.freed, [work.relayID], "\(answer)")
            XCTAssertEqual(towers.dropped, [studio.relayID], "\(answer)")
            XCTAssertTrue(towers.kept.isEmpty, "\(answer)")
        }
    }

    /// A Mac told in a run whose answer was lost is unlinked by the Refused of a later run; one never told is not.
    func testRefusedUnlinksOnlyToldMacs() async throws {
        towers.delivers = [work.relayID]
        bed.fake.crash()
        await bed.makeDeletion(towers: towers).start()
        XCTAssertEqual(try marker?.toldMacs, [work.relayID])

        bed.fake.restart()
        bed.fake.failNext("deleteAccount", with: .forbidden)
        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(next.state, .refused(unlinked: ["Work Mac"]))
        XCTAssertEqual(towers.unlinked, [work.relayID])
    }

    /// Refused, then the account turns out deleted after all (a probe at the next launch): the Mac the Refused kept
    /// is named on Deleted.
    func testRefusedThenAccountDeletedWipes() async throws {
        towers.delivers = [work.relayID]
        bed.fake.failNext("deleteAccount", with: .forbidden)
        await bed.makeDeletion(towers: towers).start()
        try await deleteOnRelay()

        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(next.state, .deleted(untold: ["Studio Mac"]))
        try assertWiped()
        XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.refusedKey))
    }

    /// `lateDeletionNamesMacKeptByRefused`: the same through an `ACCOUNT_DELETED` from another call.
    func testLateDeletionNamesMacKeptByRefused() async throws {
        towers.delivers = [work.relayID]
        bed.fake.failNext("deleteAccount", with: .forbidden)
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        try await deleteOnRelay()

        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Studio Mac"]))
        try assertWiped()
    }

    func testAccountDeletedOnAnyCallWipes() async throws {
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: towers)
        deletion.center = center
        center.onAccountDeleted = { [weak deletion] in await deletion?.accountWasDeleted() }
        center.start()
        try await deleteOnRelay()

        await center.foreground()?.value
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        XCTAssertEqual(center.phase, .free(ended: false))
        try assertWiped()
    }

    // MARK: - Kills and restarts

    func testKilledAfterOkWipesOnNextLaunch() async throws {
        try bed.relay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: bed.clock.now(), origin: bed.fake.origin, toldMacs: [work.relayID, studio.relayID]))
        try await deleteOnRelay()

        let deletion = relaunch().makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        try assertWiped()
        XCTAssertTrue(towers.sent.isEmpty, "both were told")
    }

    func testKilledBeforeCallFinishesOnLaunch() async throws {
        try bed.relay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: bed.clock.now(), origin: bed.fake.origin, toldMacs: [work.relayID]))

        let deletion = relaunch().makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(towers.sent, [studio.relayID], "only the one not told")
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        try assertWiped()
    }

    func testReinstallWithMarkerFinishesDeletion() async throws {
        bed.fake.crash()
        await bed.makeDeletion(towers: towers).start()
        bed.fake.restart()

        let deletion = relaunch(reinstall: true).makeDeletion(towers: towers)
        XCTAssertEqual(deletion.state, .idle)
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        try assertWiped()
    }

    func testRestartRemembersToldMacs() async throws {
        towers.delivers = [work.relayID]
        bed.fake.crash()
        await bed.makeDeletion(towers: towers).start()
        towers.delivers = []

        bed.fake.restart()
        let deletion = relaunch().makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(towers.sent, [work.relayID, studio.relayID, studio.relayID], "the told Mac is not told again")
        XCTAssertEqual(deletion.state, .deleted(untold: ["Studio Mac"]))
    }

    func testUntoldLineSurvivesRestart() async throws {
        towers.delivers = []
        await bed.makeDeletion(towers: towers).start()

        let deletion = relaunch().makeDeletion(towers: towers)
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        deletion.dismissDeleted()
        XCTAssertEqual(deletion.state, .idle)
        XCTAssertEqual(relaunch().makeDeletion(towers: towers).state, .idle)
    }

    /// A repeated wipe (another `ACCOUNT_DELETED`) adds its names to the line still shown, once each.
    func testRepeatedWipeAddsToUntold() async throws {
        towers.delivers = []
        towers.relayMacs = [work]
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        towers.relayMacs = [work, studio]
        bed.wipeFails = false

        let next = relaunch()
        try await next.register()
        try await deleteOnRelay()
        let again = next.makeDeletion(towers: towers)
        await again.accountWasDeleted()
        XCTAssertEqual(again.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
    }

    func testLockedKeychainRetriesWipe() async throws {
        bed.wipeFails = true
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertNotNil(try marker)
        XCTAssertTrue(bed.relay.registrationBlocked(), "nothing registers")
        XCTAssertEqual(bed.defaults.stringArray(forKey: RelayAccountDeletion.untoldKey), [], "the names were saved first")

        bed.wipeFails = false
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        try assertWiped()
    }

    /// Killed inside the wipe: with the key still there the call goes again and answers `ACCOUNT_DELETED`; with the key
    /// gone the wipe finishes with no call and no new key.
    func testKilledInsideWipeFinishesIt() async throws {
        bed.wipeFails = true
        await bed.makeDeletion(towers: towers).start()
        let before = bed.fake.log.count

        // The new session's login already answers ACCOUNT_DELETED, before the delete itself is sent.
        let withKey = relaunch().makeDeletion(towers: towers)
        await withKey.resume()
        XCTAssertEqual(withKey.state, .deleted(untold: []))
        XCTAssertGreaterThan(bed.fake.log.count, before, "the relay was asked again")
        try assertWiped()

        // Again, killed after the key went and before the marker did.
        try await setUp()
        bed.wipeFails = true
        await bed.makeDeletion(towers: towers).start()
        try bed.removeItem("relay.auth")
        let opsBefore = bed.ops.count

        let keyGone = relaunch().makeDeletion(towers: towers)
        await keyGone.resume()
        XCTAssertEqual(keyGone.state, .deleted(untold: []))
        XCTAssertEqual(bed.ops.count, opsBefore, "no call")
        XCTAssertNil(bed.item("relay.auth"), "no new key")
        XCTAssertNil(try marker)
    }

    func testMarkerOfAnotherRelayIsDropped() async throws {
        try bed.relay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: bed.clock.now(), origin: "https://other.example.com", toldMacs: []))
        let opsBefore = bed.ops.count

        let deletion = relaunch().makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertNil(try marker)
        XCTAssertEqual(deletion.state, .idle)
        XCTAssertEqual(bed.ops.count, opsBefore, "nothing sent")
        XCTAssertTrue(towers.sent.isEmpty)
        XCTAssertTrue(try bed.relay.hasIdentity())
    }

    /// An unreadable marker names no relay: it is never sent again; the local wipe drops it.
    func testCorruptMarkerWipesLocally() async throws {
        bed.markerCorrupt = true
        let opsBefore = bed.ops.count
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(bed.ops.count, opsBefore)
        XCTAssertFalse(try bed.relay.hasIdentity())
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
    }

    func testRenewalAfterDeletionIsNotClaimed() async throws {
        bed.defaults.set(true, forKey: RelayAccountCenter.holdsSubscriptionKey)
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: towers)
        deletion.center = center
        await deletion.start()
        XCTAssertEqual(center.claim, .movedAway)

        let next = relaunch()
        let relaunched = next.makeCenter()
        XCTAssertEqual(relaunched.claim, .movedAway, "holdsSubscription == false")
        let opsBefore = next.ops.count
        relaunched.start()
        await relaunched.foreground()?.value
        XCTAssertEqual(relaunched.phase, .free(ended: false))
        XCTAssertEqual(next.ops.count, opsBefore, "nothing registers or is sent")
        XCTAssertFalse(try next.relay.hasIdentity())
    }

    func testSecondTriggerJoinsRunningDeletion() async throws {
        towers.parks = true
        let deletion = bed.makeDeletion(towers: towers)
        let first = Task { await deletion.start() }
        while !towers.parked { await Task.yield() }
        let second = Task { await deletion.start() }
        let third = Task { await deletion.resume() }
        await Task.yield()
        towers.release()
        await first.value
        await second.value
        await third.value

        XCTAssertEqual(deleteCalls, 1)
        XCTAssertEqual(deletion.state, .deleted(untold: []))
    }

    func testMarkerNotSavedStopsBeforeFarewells() async throws {
        bed.markerWriteFails = true
        let opsBefore = bed.ops.count
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .notStarted)
        XCTAssertTrue(towers.sent.isEmpty)
        XCTAssertTrue(towers.unlinked.isEmpty)
        XCTAssertEqual(bed.ops.count, opsBefore)
    }
}
