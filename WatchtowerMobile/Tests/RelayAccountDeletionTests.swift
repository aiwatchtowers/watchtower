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
    var cloudMacs: [String] = []
    /// The Macs whose farewell the relay saves.
    var delivers: Set<String>
    private(set) var sent: [String] = []
    private(set) var kept: Set<String> = []
    private(set) var dropped: [String] = []
    private(set) var unlinked: [String] = []
    private(set) var freed: [String] = []
    private(set) var lapses = 0
    private(set) var pendingDrops = 0
    private(set) var linkDrops = 0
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

    /// Macs on a relay route the account read now counts as moving to iCloud: no relay-only Mac, but found by id.
    var otherRelayMacs: [RelayDeletionMac] = []

    func relayOnlyMacs() -> [RelayDeletionMac] { relayMacs }
    /// The account each split reads, handed back with it (F6).
    var account: String?? = .some("_owner-acme")
    func split() -> RelayDeletionSplit { RelayDeletionSplit(relayOnly: relayMacs, onICloud: cloudMacs, account: account) }
    func macs(relayIDs: [String]) -> [RelayDeletionMac] {
        (relayMacs + otherRelayMacs).filter { relayIDs.contains($0.relayID) }
    }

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

    func dropFarewell(relayID: String) {
        dropped.append(relayID)
        kept.remove(relayID)
    }

    func unlink(_ mac: RelayDeletionMac, freeSlot: Bool) async {
        relayMacs.removeAll { $0 == mac }
        otherRelayMacs.removeAll { $0 == mac }
        unlinked.append(mac.relayID)
        if freeSlot { freed.append(mac.relayID) }
    }

    /// `lapseICloudMacs` waits until `releaseLapse()`: the wipe stopped between its flag and its end.
    var parksLapse = false
    private(set) var lapseParked = false
    private var lapseWaiter: CheckedContinuation<Void, Never>?

    func releaseLapse() {
        parksLapse = false
        lapseWaiter?.resume()
        lapseWaiter = nil
    }

    /// The `reason` each lapse got (`deletedReason`, `resetReason`), and the `account` (F6).
    private(set) var lapseReasons: [String] = []
    private(set) var lapseAccounts: [String??] = []
    /// While set, every lapse answers that a move was not saved (C6).
    var moveFails = false

    func lapseICloudMacs(reason: String, account: String??) async -> Bool {
        lapses += 1
        lapseReasons.append(reason)
        lapseAccounts.append(account)
        if parksLapse {
            lapseParked = true
            await withCheckedContinuation { lapseWaiter = $0 }
        }
        return !moveFails
    }

    func dropLinksInProgress() async {
        linkDrops += 1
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
        let at = try XCTUnwrap(bed.defaults.object(forKey: RelayAccountDeletion.accountDeletedAtKey) as? Date)
        XCTAssertEqual(deletion.accountDeletedAt, at)
        XCTAssertEqual(towers.pendingDrops, 1)
        XCTAssertEqual(towers.linkDrops, 1, "the links still finishing go too")
        XCTAssertEqual(bed.defaults.stringArray(forKey: RelayAccountDeletion.untoldKey), [])
    }

    /// The deletion's time is the press, not the wipe (F3): a Mac that followed the lapse while the answer was lost
    /// switched before the wipe, and must still read as moved by the deletion.
    func testTheDeletionsTimeIsThePress() async throws {
        bed.fake.crashAfterNext("deleteAccount")
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        let pressedAt = try XCTUnwrap(try marker?.pressedAt)

        bed.clock.advance(by: .seconds(3_600))
        bed.fake.restart()
        await deletion.start()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        XCTAssertEqual(deletion.accountDeletedAt, pressedAt)
        var lapsed = LinkRecord(
            hubID: "5D0D1000-0000-4000-8000-000000000008", macName: "Home Mac", scope: .private, ownerName: "",
            userRecordName: "_owner-acme", nonce: "n", dataShareURL: nil, relayShareURL: nil, deviceID: "device-1",
            linkedAt: pressedAt.addingTimeInterval(-86_400)
        )
        lapsed.switchedBy = TransportFollowerPolicy.lapseReason
        lapsed.switchedAt = pressedAt.addingTimeInterval(60)
        XCTAssertTrue(
            MacsModel.movedByDeletion(lapsed, deletedAt: deletion.accountDeletedAt),
            "a lapse between the press and the wipe reads as the deletion's"
        )
    }

    /// The confirmation splits the Macs on one account read, each in one list (F1).
    func testConfirmationListsEachMacOnce() async {
        towers.cloudMacs = ["Home Mac"]
        let macs = await bed.makeDeletion(towers: towers).confirmationMacs()
        XCTAssertEqual(macs.unlinked, ["Work Mac", "Studio Mac"])
        XCTAssertEqual(macs.unlinkedIDs, [work.relayID, studio.relayID])
        XCTAssertEqual(macs.onICloud, ["Home Mac"])
    }

    /// The press tells only the Macs the confirmation listed as unlinked, though another reads relay-only now; the
    /// marker keeps that set, so a relaunch tells no other either (G1).
    func testThePressTellsOnlyTheConfirmedMacs() async throws {
        bed.fake.crash()
        await bed.makeDeletion(towers: towers).start(confirmed: [work.relayID])
        XCTAssertEqual(towers.sent, [work.relayID], "the Mac the confirmation kept gets no farewell")
        XCTAssertEqual(try marker?.toldMacs, [work.relayID])
        XCTAssertEqual(try marker?.confirmedUnlinked, [work.relayID])

        bed.fake.restart()
        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(towers.sent, [work.relayID], "nor after a relaunch")
        XCTAssertEqual(next.state, .deleted(untold: ["Studio Mac"]), "unlinked at the wipe untold: named")
    }

    /// A marker with no confirmed set (written before it was kept) tells the relay-only Macs read at the run.
    func testAMarkerWithNoConfirmedSetTellsTheRelayOnlyMacs() async throws {
        try bed.relay.setDeletionMarker(RelayDeletionMarker(pressedAt: bed.clock.now(), origin: bed.fake.origin, toldMacs: []))
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(towers.sent.sorted(), [studio.relayID, work.relayID])
        XCTAssertEqual(deletion.state, .deleted(untold: []))
    }

    /// A told Mac the wipe's account read counts as moving to iCloud is unlinked, not lapsed: it dropped this phone
    /// (G2). It is not named, it was told.
    func testTheWipeUnlinksAToldMacWhateverTheAccountReadsNow() async throws {
        towers.delivers = [work.relayID]
        bed.fake.crash()
        await bed.makeDeletion(towers: towers).start(confirmed: [work.relayID])
        XCTAssertEqual(try marker?.toldMacs, [work.relayID])

        towers.relayMacs = []
        towers.otherRelayMacs = [work]
        bed.fake.restart()
        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(next.state, .deleted(untold: []))
        XCTAssertEqual(towers.unlinked, [work.relayID])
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

    /// The no-marker half: after a Refused the relay forgot the phone; the probe's `UNAUTHENTICATED` with no marker
    /// clears the flag and wipes nothing.
    func testUnauthenticatedProbeWithNoMarkerNeverWipes() async throws {
        bed.fake.failNext("deleteAccount", with: .forbidden)
        await bed.makeDeletion(towers: towers).start()
        XCTAssertTrue(bed.defaults.bool(forKey: RelayAccountDeletion.refusedKey))
        try await deleteOnRelay()
        bed.clock.advance(by: .seconds(RelayAccountDeletion.tombstoneLifetime + 86_400))

        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(next.state, .idle)
        XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.refusedKey))
        XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
        XCTAssertTrue(try bed.relay.hasIdentity())
    }

    /// `UNAUTHENTICATED` on a marker one second short of the relay's 35 days is Refused; exactly 35 days is the wipe.
    func testUnauthenticatedAtTheTombstoneBoundary() async throws {
        for (offset, wipes) in [(TimeInterval(1), false), (0, true)] {
            try await setUp()
            try await deleteOnRelay()
            // Pressed `offset` after the relay's deletion; checked when the relay has just forgotten the phone.
            try bed.relay.setDeletionMarker(RelayDeletionMarker(
                pressedAt: bed.clock.now().addingTimeInterval(offset), origin: bed.fake.origin, toldMacs: []))
            bed.clock.advance(by: .seconds(RelayAccountDeletion.tombstoneLifetime))

            let deletion = relaunch().makeDeletion(towers: towers)
            await deletion.resume()
            if wipes {
                XCTAssertEqual(deletion.state, .deleted(untold: []), "exactly 35 days")
                try assertWiped()
            } else {
                XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac", "Studio Mac"]), "35 days less a second")
                XCTAssertTrue(try bed.relay.hasIdentity())
                XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
            }
        }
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

    /// Each refusing answer: the told Mac is unlinked and its slot freed; the untold one keeps its link, and every kept
    /// farewell is dropped, never sent once the marker is gone.
    func testRefusedKeepsMacThatWasNotTold() async throws {
        // FORBIDDEN, UNAUTHENTICATED from a phone the probe finds known (each call fails past the client's own login
        // again), and an error twice.
        for answer: Relay_V1_ErrorCode in [.forbidden, .unauthenticated, .unspecified] {
            try await setUp()
            towers.delivers = [work.relayID]
            bed.fake.failNext("deleteAccount", with: answer, times: 8)
            let deletion = bed.makeDeletion(towers: towers)
            await deletion.start()

            XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac"]), "\(answer)")
            XCTAssertEqual(towers.relayMacs, [studio], "\(answer)")
            XCTAssertEqual(towers.unlinked, [work.relayID], "\(answer)")
            XCTAssertEqual(towers.freed, [work.relayID], "\(answer)")
            // Every Mac the deletion may have kept a farewell for, told or not (H2); the told one has none left.
            XCTAssertEqual(towers.dropped.sorted(), [studio.relayID, work.relayID], "\(answer)")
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

    /// A told Mac the account read at Refused counts as moving to iCloud (it fails, or reads the owner's) is still
    /// unlinked and its slot freed (F2): the marker's ids decide, it dropped this phone.
    func testRefusedUnlinksAToldMacWhateverTheAccountReadsNow() async throws {
        towers.delivers = [work.relayID]
        bed.fake.crash()
        await bed.makeDeletion(towers: towers).start()
        XCTAssertEqual(try marker?.toldMacs, [work.relayID])

        towers.relayMacs = [studio]
        towers.otherRelayMacs = [work]
        bed.fake.restart()
        bed.fake.failNext("deleteAccount", with: .forbidden)
        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(next.state, .refused(unlinked: ["Work Mac"]))
        XCTAssertEqual(towers.unlinked, [work.relayID])
        XCTAssertEqual(towers.freed, [work.relayID])
        XCTAssertEqual(towers.dropped.sorted(), [studio.relayID, work.relayID], "no kept farewell outlives the marker (H2)")
        XCTAssertTrue(towers.kept.isEmpty)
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

    /// A read the old key sent that answers `ACCOUNT_DELETED` after a Restore made a new key wipes nothing: the
    /// deletion is bound to the key that asked.
    func testALateDeletedAnswerOfAnOldKeyLeavesTheNewOne() async throws {
        let center = bed.makeCenter()
        var wipes = 0
        center.onAccountDeleted = { wipes += 1 }
        center.start()
        await center.foreground()?.value
        try await deleteOnRelay()
        bed.http.holdReadAnswers()
        let read = Task { await center.refresh() }
        try await bed.until("the old key's read answered") { bed.http.isHoldingRead }

        try bed.relay.wipe()
        try await bed.register() // Restore: a new key
        bed.http.releaseReads()
        await read.value
        XCTAssertEqual(wipes, 0, "the old key's answer")
        XCTAssertTrue(try bed.relay.hasIdentity())
    }

    /// `ACCOUNT_DELETED` from the session's own login (a 4403 close, the account read) reaches the wipe.
    func testAnAccountDeletedEventWipes() async throws {
        let center = bed.makeCenter()
        var wipes = 0
        center.onAccountDeleted = { wipes += 1 }
        center.start()
        try await bed.until("the event loop") { bed.eventStreams == 1 }
        bed.emit(.accountDeleted)
        try await bed.until("the wipe") { wipes == 1 }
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

    /// Leaving the card's screen ends the Deleted message only once the Deleted card itself was on screen (E5): a card
    /// shown before the deletion ended, or never shown, keeps it; a relaunch needs it seen again.
    func testLeavingEndsTheDeletedMessageOnlyOnceTheDeletedCardWasSeen() async throws {
        towers.delivers = []
        let deletion = bed.makeDeletion(towers: towers)
        deletion.deletedCardShown()
        await deletion.start()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))

        deletion.cardScreenLeft()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]), "never on screen while Deleted")

        deletion.deletedCardShown()
        let next = relaunch().makeDeletion(towers: towers)
        next.cardScreenLeft()
        XCTAssertEqual(next.state, .deleted(untold: ["Work Mac", "Studio Mac"]), "seen in another process")

        next.deletedCardShown()
        next.cardScreenLeft()
        XCTAssertEqual(next.state, .idle)
        XCTAssertNil(bed.defaults.stringArray(forKey: RelayAccountDeletion.untoldKey))
        XCTAssertFalse(next.deletedSeen)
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

        XCTAssertEqual(deletion.state, .finishing(reset: false), "settled: only the wipe is left, nothing waits for the relay")
        XCTAssertNotNil(try marker)
        XCTAssertTrue(bed.relay.registrationBlocked(), "nothing registers")
        XCTAssertEqual(bed.defaults.stringArray(forKey: RelayAccountDeletion.untoldKey), [], "the names were saved first")

        bed.wipeFails = false
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        try assertWiped()
    }

    /// A wipe that stops at a Keychain error after the relay confirmed the deletion owes the wipe, marker or not: the
    /// resume makes no call, so a relay that is unreachable by then does not drop it back to Waiting.
    func testAStoppedWipeOfAConfirmedDeletionOwesItWithAMarker() async throws {
        bed.wipeFails = true
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        XCTAssertEqual(deletion.state, .finishing(reset: false))
        XCTAssertNotNil(try marker)
        XCTAssertEqual(bed.defaults.string(forKey: RelayAccountDeletion.wipeOwedKey), bed.fake.origin)

        bed.wipeFails = false
        bed.fake.crash()
        let opsBefore = bed.ops.count
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        XCTAssertEqual(bed.ops.count, opsBefore, "no call")
        XCTAssertNil(bed.defaults.string(forKey: RelayAccountDeletion.wipeOwedKey))
        try assertWiped()
    }

    /// Killed inside the wipe: with the key still there the call goes again and answers `ACCOUNT_DELETED`; with the key
    /// gone the wipe finishes with no call and no new key.
    func testKilledInsideWipeFinishesIt() async throws {
        bed.wipeFails = true
        await bed.makeDeletion(towers: towers).start()
        // A kill never reaches the catch that owes the wipe: only the marker and the key are left.
        bed.defaults.removeObject(forKey: RelayAccountDeletion.wipeOwedKey)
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
        bed.defaults.removeObject(forKey: RelayAccountDeletion.wipeOwedKey)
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

    /// An unreadable marker is written again with no Macs and the call goes with the kept key: only the relay's Ok
    /// wipes. No Mac is told, so each one the wipe unlinks is named.
    func testCorruptMarkerIsWrittenAgainAndSent() async throws {
        try bed.corrupt("relay.deletePending")
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(deleteCalls, 1)
        XCTAssertTrue(towers.sent.isEmpty, "a marker naming no Macs tells none")
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        try assertWiped()
    }

    /// The rewritten marker's `FORBIDDEN` is Refused, the key kept.
    func testCorruptMarkerRefusedKeepsTheKey() async throws {
        try bed.corrupt("relay.deletePending")
        bed.fake.failNext("deleteAccount", with: .forbidden)
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        // The press's confirmed Macs were told (M2), so Refused unlinks them as with a readable marker.
        XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac", "Studio Mac"]))
        XCTAssertTrue(try bed.relay.hasIdentity())
        XCTAssertNil(try marker)
    }

    /// No answer to the rewritten marker's call waits on it, the key kept.
    func testCorruptMarkerWithNoAnswerWaits() async throws {
        try bed.corrupt("relay.deletePending")
        bed.fake.crash()
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertTrue(try bed.relay.hasIdentity())
        XCTAssertEqual(try marker?.toldMacs, [])
        XCTAssertEqual(try marker?.confirmedUnlinked, [])
    }

    /// An unsolicited `ACCOUNT_DELETED` with no marker whose wipe stops at a Keychain error owes the wipe: Try Again
    /// and the next foreground finish it with no call.
    func testAStoppedWipeWithNoMarkerIsOwed() async throws {
        try await deleteOnRelay()
        bed.wipeFails = true
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .finishing(reset: false))
        XCTAssertEqual(bed.defaults.string(forKey: RelayAccountDeletion.wipeOwedKey), bed.fake.origin)
        XCTAssertFalse(deletion.tryAgainAsks, "Try Again finishes the wipe")

        bed.wipeFails = false
        bed.fake.crash()
        let opsBefore = bed.ops.count
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        XCTAssertEqual(bed.ops.count, opsBefore, "no call")
        XCTAssertNil(bed.defaults.string(forKey: RelayAccountDeletion.wipeOwedKey))
        XCTAssertFalse(try bed.relay.hasIdentity())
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
        try await bed.until("both joined") { deletion.joins == 2 }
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

    // MARK: - Fix round 1 (#3349)

    /// A late `ACCOUNT_DELETED` while the marker cannot be read (a locked Keychain): nothing is named or unlinked, the
    /// identity stays; once it reads, the wipe runs on its told list.
    func testLateAccountDeletedOnALockedMarkerWaits() async throws {
        towers.delivers = [work.relayID]
        bed.fake.crash()
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        XCTAssertEqual(deletion.state, .waiting)
        bed.fake.restart()
        try await deleteOnRelay()

        bed.markerLocked = true
        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertTrue(towers.unlinked.isEmpty)
        XCTAssertNil(bed.defaults.stringArray(forKey: RelayAccountDeletion.untoldKey), "no names on an unread marker")
        XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
        XCTAssertTrue(try bed.relay.hasIdentity())

        bed.markerLocked = false
        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Studio Mac"]), "the told Mac is not named")
        try assertWiped()
    }

    /// An unasked `ACCOUNT_DELETED` (no marker) while the Keychain is locked: the relay's word is kept, so once it
    /// opens the next run's `resume()` wipes with no new call, though no marker says so.
    func testAnAccountDeletedOnALockedKeychainIsWipedOnceItOpens() async throws {
        try await deleteOnRelay()
        bed.markerLocked = true
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertTrue(towers.unlinked.isEmpty)
        XCTAssertTrue(try bed.relay.hasIdentity())

        let next = relaunch()
        let opsBefore = next.ops.count
        let resumed = next.makeDeletion(towers: towers)
        await resumed.resume()
        XCTAssertEqual(resumed.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        XCTAssertEqual(next.ops.count, opsBefore, "no call")
        try assertWiped()
        XCTAssertNil(next.defaults.object(forKey: RelayAccountDeletion.wipeOwedKey), "the wipe clears it")
    }

    /// A wipe owed to one relay is not run on another: a build that talks to another relay drops the flag and wipes
    /// nothing of that relay's identity (the marker's origin rule).
    func testAWipeOwedToAnotherRelayWipesNothing() async throws {
        try await deleteOnRelay()
        bed.markerLocked = true
        await bed.makeDeletion(towers: towers).accountWasDeleted()
        XCTAssertEqual(bed.defaults.string(forKey: RelayAccountDeletion.wipeOwedKey), bed.fake.origin)

        let moved = AccountBed(movedFrom: bed)
        moved.boundToOrigin = true
        bed = moved
        _ = try await moved.register()
        let resumed = moved.makeDeletion(towers: towers)
        await resumed.resume()
        XCTAssertNil(moved.defaults.object(forKey: RelayAccountDeletion.wipeOwedKey), "dropped")
        XCTAssertTrue(towers.unlinked.isEmpty)
        XCTAssertTrue(try moved.relay.hasIdentity(), "the other relay's identity is kept")
        XCTAssertFalse(moved.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
        XCTAssertNotEqual(resumed.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
    }

    /// Only names are saved (spec §4.2 step 5): two untold Macs of one name, named by a wipe killed before the unlinks,
    /// stay two names when the next run finishes it, and no relay id is kept.
    func testARepeatedWipeKeepsTwoMacsOfOneNameAsTwoNames() async throws {
        let twin = RelayDeletionMac(relayID: "mac-work-2", name: "Work Mac")
        towers.relayMacs = [work, twin]
        towers.delivers = []
        bed.wipeFails = true
        await bed.makeDeletion(towers: towers).start()
        towers.relayMacs = [work, twin] // The kill came before the unlinks.

        let next = relaunch()
        next.wipeFails = false
        let deletion = next.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Work Mac"]))
        let saved = next.defaults.dictionaryRepresentation().values.map { "\($0)" }
        XCTAssertFalse(saved.contains { $0.contains(work.relayID) }, "names, no ids")
    }

    /// A `relay_auth` key that does not parse never signs: the marker's local wipe on its told list, with no call.
    func testCorruptIdentityWipesLocally() async throws {
        try bed.relay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: bed.clock.now(), origin: bed.fake.origin, toldMacs: [work.relayID]))
        let next = relaunch()
        try next.corrupt("relay.auth")
        let opsBefore = next.ops.count

        let deletion = next.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Studio Mac"], reset: true), "no relay confirmed it")
        XCTAssertEqual(relaunch().makeDeletion(towers: towers).state, .deleted(untold: ["Studio Mac"], reset: true))
        XCTAssertEqual(next.ops.count, opsBefore, "no call")
        XCTAssertNil(try marker)
        XCTAssertNil(next.item("relay.auth"))
        // Nothing says the account was deleted (I1): the reset's own flag and stamp.
        XCTAssertFalse(next.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
        XCTAssertNil(next.defaults.object(forKey: RelayAccountDeletion.accountDeletedAtKey))
        XCTAssertNil(deletion.accountDeletedAt)
        XCTAssertTrue(next.defaults.bool(forKey: RelayAccountDeletion.accountResetKey))
        XCTAssertTrue(RelayAccountDeletion.wipedHere(next.defaults), "no new key unasked")
        XCTAssertEqual(towers.lapseReasons, [RelayAccountDeletion.resetReason])
    }

    /// Killed inside a reset's wipe after the key went: the relaunch finishes it as a reset, with no word of a deletion
    /// (M1).
    func testAResetKilledAfterTheKeyWentFinishesAsAReset() async throws {
        try bed.relay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: bed.clock.now(), origin: bed.fake.origin, toldMacs: [work.relayID]))
        let next = relaunch()
        try next.corrupt("relay.auth")
        next.wipeFails = true
        let first = next.makeDeletion(towers: towers)
        await first.resume()
        XCTAssertEqual(first.state, .finishing(reset: true), "a reset's wipe stopped: not waiting for the relay")
        try next.removeItem("relay.auth") // The kill came after the key went, before the marker did.
        let opsBefore = next.ops.count

        let again = relaunch()
        let deletion = again.makeDeletion(towers: towers)
        await deletion.resume()

        XCTAssertEqual(deletion.state, .deleted(untold: ["Studio Mac"], reset: true))
        XCTAssertEqual(again.ops.count, opsBefore, "no call")
        XCTAssertFalse(again.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
        XCTAssertNil(deletion.accountDeletedAt)
        XCTAssertEqual(towers.lapseReasons.last, RelayAccountDeletion.resetReason)
    }

    /// A reset killed after the key went, its Deleted card then dismissed (Buy or Restore pressed, or the card seen and
    /// left): the relaunch still finishes it as a reset. The wipe's own flag holds what it began, not the card's (F1).
    func testAResetKilledThenItsCardDismissedStillFinishesAsAReset() async throws {
        try bed.relay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: bed.clock.now(), origin: bed.fake.origin, toldMacs: [work.relayID]))
        let next = relaunch()
        try next.corrupt("relay.auth")
        next.wipeFails = true
        let first = next.makeDeletion(towers: towers)
        await first.resume()
        try next.removeItem("relay.auth") // The kill came after the key went, before the marker did.
        first.dismissDeleted()
        XCTAssertFalse(next.defaults.bool(forKey: RelayAccountDeletion.resetKey), "the card's flag went")

        let again = relaunch()
        let deletion = again.makeDeletion(towers: towers)
        await deletion.resume()

        XCTAssertEqual(deletion.state, .deleted(untold: [], reset: true))
        XCTAssertFalse(again.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey), "no word of a deletion")
        XCTAssertEqual(towers.lapseReasons.last, RelayAccountDeletion.resetReason)
        XCTAssertNil(again.defaults.object(forKey: RelayAccountDeletion.wipeIsResetKey), "gone with the identity")
    }

    /// A reset's wipe whose tower move was not saved stops on this iPhone with no deletion promise (F2); a confirmed
    /// deletion's says the account is deleted and the iPhone is finishing.
    func testAMoveNotSavedFinishesHereWithHonestWords() async throws {
        try bed.relay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: bed.clock.now(), origin: bed.fake.origin, toldMacs: [work.relayID]))
        let next = relaunch()
        try next.corrupt("relay.auth")
        towers.moveFails = true
        let deletion = next.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(deletion.state, .finishing(reset: true))
        XCTAssertNil(next.defaults.object(forKey: RelayAccountDeletion.wipeOwedKey), "a reset owes the relay nothing")
    }

    /// A reset after an earlier deletion (a later account that never paid): the deletion's flag and time go, so the
    /// reset's moves never read as that deletion's (P2). And a deletion after a reset drops the reset's flag.
    func testAResetDropsAnEarlierDeletionsFlag() async throws {
        bed.defaults.set(true, forKey: RelayAccountDeletion.accountDeletedKey)
        bed.defaults.set(bed.clock.now(), forKey: RelayAccountDeletion.accountDeletedAtKey)
        try bed.relay.setDeletionMarker(RelayDeletionMarker(
            pressedAt: bed.clock.now(), origin: bed.fake.origin, toldMacs: [work.relayID]))
        let next = relaunch()
        try next.corrupt("relay.auth")
        let deletion = next.makeDeletion(towers: towers)
        await deletion.resume()

        XCTAssertEqual(deletion.state, .deleted(untold: ["Studio Mac"], reset: true))
        XCTAssertFalse(next.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
        XCTAssertNil(next.defaults.object(forKey: RelayAccountDeletion.accountDeletedAtKey))
        XCTAssertNil(deletion.accountDeletedAt)
        XCTAssertTrue(deletion.accountReset)
    }

    /// The wipe's lapse moves on the account its own split read (F6).
    func testTheWipesLapseGetsItsOwnSplitsAccount() async throws {
        towers.account = .some("_owner-wipe")
        await bed.makeDeletion(towers: towers).start()
        XCTAssertEqual(towers.lapseAccounts, [.some("_owner-wipe")])
    }

    /// A press on an unreadable marker writes it again with the Macs the owner just confirmed (M2): those are told, no
    /// other.
    func testAPressOnACorruptMarkerKeepsTheConfirmedMacs() async throws {
        try bed.corrupt("relay.deletePending")
        bed.fake.crash()
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start(confirmed: [work.relayID])
        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertEqual(try marker?.confirmedUnlinked, [work.relayID])
        XCTAssertEqual(towers.sent, [work.relayID], "the confirmed Mac is told, the other is not")
        XCTAssertEqual(try marker?.toldMacs, [work.relayID])
    }

    /// An unreadable marker with a wipe owed to this relay finishes the wipe, with no call (M5).
    func testACorruptMarkerWithAWipeOwedHereWipesWithNoCall() async throws {
        try await deleteOnRelay()
        bed.defaults.set(bed.fake.origin, forKey: RelayAccountDeletion.wipeOwedKey)
        try bed.corrupt("relay.deletePending")
        let callsBefore = deleteCalls

        let deletion = bed.makeDeletion(towers: towers)
        await deletion.resume()

        XCTAssertEqual(deleteCalls, callsBefore, "no delete_account")
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        XCTAssertFalse(try bed.relay.hasIdentity())
        XCTAssertNil(bed.defaults.object(forKey: RelayAccountDeletion.wipeOwedKey))
    }

    /// A tower's move to iCloud that was not saved stops the wipe before the key goes (C6): the marker stays, the wipe
    /// is owed, and the next foreground moves it again and finishes with no call.
    func testAMoveNotSavedKeepsTheWipeOwed() async throws {
        towers.moveFails = true
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        XCTAssertEqual(deletion.state, .finishing(reset: false), "the relay confirmed: it finishes here (F2)")
        XCTAssertNotNil(try marker, "the marker stays")
        XCTAssertTrue(try bed.relay.hasIdentity(), "the key stays")
        XCTAssertEqual(bed.defaults.string(forKey: RelayAccountDeletion.wipeOwedKey), bed.fake.origin)
        let callsBefore = deleteCalls

        towers.moveFails = false
        let next = relaunch().makeDeletion(towers: towers)
        await next.resume()
        XCTAssertEqual(next.state, .deleted(untold: []))
        XCTAssertEqual(deleteCalls, callsBefore, "no second delete_account")
        XCTAssertEqual(towers.lapses, 2, "moved again")
        try assertWiped()
        XCTAssertNil(bed.defaults.object(forKey: RelayAccountDeletion.wipeOwedKey))
    }

    /// While a wipe is owed to this relay, Restore makes no key the owed wipe would then erase (C2): it fails as while
    /// a deletion is pending. Once the wipe ran, Restore makes one, and it stays.
    func testRestoreWaitsForAnOwedWipe() async throws {
        try await deleteOnRelay()
        bed.wipeFails = true
        await bed.makeDeletion(towers: towers).accountWasDeleted()
        XCTAssertEqual(bed.defaults.string(forKey: RelayAccountDeletion.wipeOwedKey), bed.fake.origin)
        let next = relaunch()
        try next.removeItem("relay.auth") // The kill came after the key went.

        let center = next.makeCenter()
        await center.restore()
        XCTAssertEqual(center.purchase, .restoreFailed)
        XCTAssertNil(next.item("relay.auth"), "no key made while the wipe is owed")
        XCTAssertThrowsError(try next.relay.account(press: true), "nor through the session itself")

        let deletion = next.makeDeletion(towers: towers)
        deletion.center = center
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        XCTAssertNil(next.defaults.object(forKey: RelayAccountDeletion.wipeOwedKey))

        await center.restore()
        XCTAssertNotNil(next.item("relay.auth"), "Restore makes the key once the wipe ran")
        await deletion.resume()
        XCTAssertNotNil(next.item("relay.auth"), "and no wipe erases it")
    }

    /// After a corrupt marker was written again, an auth failure answer does not wipe (C1, kept rejected).
    func testAnAuthFailureAfterACorruptMarkerRewriteDoesNotWipe() async throws {
        try bed.corrupt("relay.deletePending")
        bed.fake.failNext("deleteAccount", with: .unauthenticated, times: 8)
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(deletion.state, .refused(unlinked: []))
        XCTAssertTrue(try bed.relay.hasIdentity(), "the key stays")
        XCTAssertNotEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
    }

    /// No identity, no account: Delete writes no marker and sends nothing.
    func testStartWithNoIdentityWritesNoMarker() async throws {
        let next = relaunch()
        try next.removeItem("relay.auth")
        try next.removeItem("relay.account")
        let deletion = next.makeDeletion(towers: towers)
        await deletion.start()

        XCTAssertEqual(deletion.state, .notStarted)
        XCTAssertNil(try marker)
        XCTAssertTrue(towers.sent.isEmpty)
        XCTAssertNil(next.item("relay.auth"), "no key made")
    }

    /// Two untold Macs of one name are two names.
    func testUntoldMacsOfOneNameAreBothNamed() async throws {
        let twin = RelayDeletionMac(relayID: "mac-work-2", name: "Work Mac")
        towers.relayMacs = [work, twin]
        towers.delivers = []
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Work Mac"]))
    }

    /// Killed after the wipe saved the names and before the links went: the next run finishes it, naming each Mac once.
    func testKilledAfterTheNamesWereSavedFinishesTheWipe() async throws {
        towers.delivers = []
        bed.wipeFails = true
        await bed.makeDeletion(towers: towers).start()
        XCTAssertEqual(bed.defaults.stringArray(forKey: RelayAccountDeletion.untoldKey), ["Work Mac", "Studio Mac"])
        towers.relayMacs = [work, studio] // The kill came before the unlinks.

        let next = relaunch()
        next.wipeFails = false
        let deletion = next.makeDeletion(towers: towers)
        await deletion.resume()
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]), "each Mac once")
        try assertWiped()
    }

    /// A renewal StoreKit delivers after the wipe, in the same process: nothing reads or claims, so no key is made and
    /// nothing registers (spec step 5: only Buy or Restore makes a new identity).
    func testRenewalAfterTheWipeInTheSameProcessRegistersNothing() async throws {
        let token = try await bed.register()
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: towers)
        deletion.center = center
        center.start()
        await deletion.start()
        try assertWiped()
        let opsBefore = bed.ops.count

        bed.store.emit(bed.row(id: 7, token: token, renewal: true))
        try await bed.until("the renewal handled") { center.updatesHandled == 1 }
        XCTAssertNil(bed.item("relay.auth"), "no key made")
        XCTAssertEqual(bed.ops.count, opsBefore, "nothing registers or is sent")
        XCTAssertEqual(bed.defaults.object(forKey: RelayAccountCenter.holdsSubscriptionKey) as? Bool, false)
    }

    /// A paying answer to a read asked before the wipe lands after it: it writes no flag of the deleted account.
    func testAPayingAnswerHeldAcrossTheWipeWritesNothing() async throws {
        let token = try await bed.register()
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "active", for: .seconds(86_400 * 30))
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: towers)
        deletion.center = center
        center.start()
        bed.http.holdReadAnswers()
        let pass = center.foreground()
        try await bed.until("the read held") { bed.http.heldReads == 1 }

        await deletion.start()
        bed.http.releaseReads()
        await pass?.value
        try assertWiped()
    }

    /// A paying answer to a read asked before an unsolicited `ACCOUNT_DELETED` lands while the wipe awaits its towers
    /// (after it set the deleted-here flag): it is dropped, so the flag stays and a relaunch makes no new key.
    func testAPayingAnswerLandingInsideTheWipeKeepsTheDeletedFlag() async throws {
        let token = try await bed.register()
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "active", for: .seconds(86_400 * 30))
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: towers)
        deletion.center = center
        center.start()
        bed.http.holdReadAnswers()
        let pass = center.foreground()
        try await bed.until("the read held") { bed.http.heldReads == 1 }
        towers.parksLapse = true
        let wiping = Task { await deletion.accountWasDeleted() }
        try await bed.until("the wipe inside its towers") { towers.lapseParked }
        XCTAssertTrue(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))

        bed.http.releaseReads()
        await pass?.value
        towers.releaseLapse()
        await wiping.value
        XCTAssertTrue(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey), "the old answer cleared nothing")
        XCTAssertNil(bed.item("relay.auth"))
    }

    /// The same, with the answer already in `apply` (a hub's slow write) when the wipe comes.
    func testAPayingAnswerInsideApplyAcrossTheWipeWritesNothing() async throws {
        let token = try await bed.register()
        try await bed.fake.setEntitlement(accountID: token.uuidString.lowercased(), state: "active", for: .seconds(86_400 * 30))
        let target = FakeLapseTarget(isOnRelay: false)
        target.parksAnswer = true
        bed.targets = [target]
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: towers)
        deletion.center = center
        center.start()
        let pass = center.foreground()
        try await bed.until("the answer in apply") { target.answerParked }

        await deletion.start()
        target.releaseAnswer()
        await pass?.value
        try assertWiped()
    }

    // MARK: - Fix round 4 (#3349)

    /// Try Again with no marker left (here a Refused) asks again: nothing starts before the confirmation's Delete, so no
    /// Mac is told on a read made at the press, where one the last dialog said stays may read relay-only now (H1).
    func testTryAgainWithNoMarkerAsksAgainAndTellsNoMac() async throws {
        bed.fake.failNext("deleteAccount", with: .forbidden)
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start(confirmed: [work.relayID])
        XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac"]))

        var asked = false
        await RelaySubscriptionPress.card(
            .retryDeletion, center: nil, deletion: deletion, open: {}, confirmDeletion: { asked = true }
        )?.value
        XCTAssertTrue(asked, "Try Again opens the confirmation")
        await deletion.retry()
        XCTAssertEqual(deleteCalls, 1, "nothing sent before Delete")
        XCTAssertEqual(towers.sent, [work.relayID], "Studio Mac, never confirmed as unlinked, gets no farewell")
        XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac"]))
    }

    /// On a Refused every farewell the deletion kept goes unsent, a confirmed Mac's too though it reads as on iCloud
    /// now: once the marker is gone the launch resend (`retryFarewells`) would send it (H2).
    func testRefusedDropsTheFarewellOfAConfirmedMacNowOnICloud() async throws {
        towers.delivers = [work.relayID]
        bed.fake.crash()
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start(confirmed: [work.relayID, studio.relayID])
        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertEqual(towers.kept, [studio.relayID])

        towers.relayMacs = [work]
        towers.otherRelayMacs = [studio]
        bed.fake.restart()
        bed.fake.failNext("deleteAccount", with: .forbidden)
        await deletion.retry()
        XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac"]))
        XCTAssertTrue(towers.kept.isEmpty, "\(towers.kept)")
    }

    /// Delete tells the Macs of the confirmation on screen, its message and ids one value: a second read meanwhile
    /// (another press of the row) changes neither (H4).
    func testDeleteTellsTheMacsOfTheConfirmationOnScreen() async throws {
        towers.relayMacs = [work]
        let deletion = bed.makeDeletion(towers: towers)
        let shown = await RelaySubscriptionPress.confirmation(deletion)
        XCTAssertEqual(shown, RelayDeletionConfirmation(
            message: RelayAccountDeletionCopy.message(unlinked: ["Work Mac"], onICloud: []), unlinkedIDs: [work.relayID]
        ))

        towers.relayMacs = [work, studio]
        _ = await RelaySubscriptionPress.confirmation(deletion)
        await RelaySubscriptionPress.delete(shown, deletion: deletion)?.value
        XCTAssertEqual(towers.sent, [work.relayID])
        XCTAssertEqual(deletion.state, .deleted(untold: ["Studio Mac"]))
    }

    // MARK: - Fix round 5 (#3349)

    /// A confirmed Mac the owner unlinked by hand while the deletion waited has no link row: its farewell (the hand
    /// unlink's) stays queued after a Refused, so the slot is never freed without telling it. A Mac with a row still
    /// has its farewell dropped (K1).
    func testRefusedKeepsTheFarewellOfAConfirmedMacUnlinkedByHand() async throws {
        towers.delivers = [work.relayID]
        bed.fake.crash()
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.start(confirmed: [work.relayID, studio.relayID])
        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertEqual(towers.kept, [studio.relayID])

        towers.relayMacs = [work]
        bed.fake.restart()
        bed.fake.failNext("deleteAccount", with: .forbidden)
        await deletion.retry()
        XCTAssertEqual(deletion.state, .refused(unlinked: ["Work Mac"]))
        XCTAssertEqual(towers.kept, [studio.relayID], "the hand unlink's farewell stays")
        XCTAssertEqual(towers.dropped, [work.relayID])
    }

    /// `ACCOUNT_DELETED` seen while the Keychain was locked leaves a wipe owed to this relay; Try Again with no marker
    /// then runs that wipe: no dialog, no farewell, no second delete (K2).
    func testTryAgainWithAWipeOwedHereWipesWithNoDialog() async throws {
        try await deleteOnRelay()
        let callsBefore = deleteCalls
        bed.markerLocked = true
        let deletion = bed.makeDeletion(towers: towers)
        await deletion.accountWasDeleted()
        XCTAssertEqual(deletion.state, .waiting)
        XCTAssertEqual(bed.defaults.string(forKey: RelayAccountDeletion.wipeOwedKey), bed.fake.origin)

        bed.markerLocked = false
        XCTAssertFalse(deletion.tryAgainAsks)
        var asked = false
        await RelaySubscriptionPress.card(
            .retryDeletion, center: nil, deletion: deletion, open: {}, confirmDeletion: { asked = true }
        )?.value
        XCTAssertFalse(asked, "no dialog")
        XCTAssertTrue(towers.sent.isEmpty, "no farewell")
        XCTAssertEqual(deleteCalls, callsBefore, "no delete call")
        XCTAssertEqual(deletion.state, .deleted(untold: ["Work Mac", "Studio Mac"]))
        try assertWiped()
        XCTAssertNil(bed.defaults.object(forKey: RelayAccountDeletion.wipeOwedKey))
    }
}
