import Foundation
import GRDB
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Settings → Macs' decisions (multi-hub spec §5.6): one destructive action
/// per row, its confirmation copy, and the move's registry index.
@MainActor
final class MacsModelTests: XCTestCase {
    private func item(removed: Bool = false, unopened: Bool = false, canForget: Bool = false, isActive: Bool = false) -> HubListItem {
        HubListItem(
            id: "hub-acme", name: "Acme Mac", flavor: nil, online: false, offlineDays: nil, openAsks: 0,
            isActive: isActive, removedByMac: removed, unopened: unopened, canForget: canForget, problem: nil
        )
    }

    func testOneActionPerRow() {
        XCTAssertEqual(MacsModel.action(for: item()), .unlink, "a healthy linked Mac")
        XCTAssertEqual(MacsModel.action(for: item(canForget: true)), .forget, "long offline")
        XCTAssertEqual(MacsModel.action(for: item(removed: true, canForget: true)), .forget, "removed by the tower")
    }

    func testConfirmationCopy() {
        let unlink = MacsModel.Ask(action: .unlink, item: item())
        XCTAssertEqual(unlink.title, "Unlink Acme Mac?")
        XCTAssertEqual(unlink.button, "Unlink")
        XCTAssertEqual(unlink.message, "This phone forgets the tower's data. Changes still waiting for the tower are not sent.")
        let removed = MacsModel.Ask(action: .forget, item: item(removed: true, canForget: true))
        XCTAssertEqual(removed.title, "Forget Acme Mac?")
        XCTAssertEqual(removed.button, "Forget")
        XCTAssertEqual(removed.message, "Its data on this iPhone is deleted.")
        let offline = MacsModel.Ask(action: .forget, item: item(canForget: true))
        XCTAssertEqual(offline.message, "This unlinks the tower and deletes its data on this iPhone.")
    }

    /// A Mac whose data could not be opened at launch is listed with its
    /// problem and offers Forget only (spec §6.3).
    func testAnUnopenedMacIsListedWithItsProblemAndOffersForget() throws {
        let rows = [
            HubRow(
                link: LinkRecord(
                    hubID: "hub-acme", macName: "Acme Mac", scope: .private, ownerName: "_owner-acme", userRecordName: "_owner-acme",
                    nonce: "nonce-acme", dataShareURL: nil, relayShareURL: nil, deviceID: "device-acme-1", linkedAt: nil
                ),
                flavor: nil, sortOrder: 0, state: .linked, grantMissingSince: nil,
                lastHeartbeatAt: Date(), linkedOn: Date()
            )
        ]

        let items = HubListModel.items(rows: rows, sessions: [:], unopened: ["hub-acme"], activeHubID: nil, now: Date())

        let broken = try XCTUnwrap(items.first)
        XCTAssertTrue(broken.unopened)
        XCTAssertEqual(broken.problem, "Couldn't open this tower's data on this iPhone")
        XCTAssertTrue(broken.canForget, "online by its last heartbeat, but nothing else can be done with it")
        XCTAssertEqual(MacsModel.action(for: broken), .forget)
        XCTAssertEqual(
            HubListModel.items(rows: rows, sessions: [:], activeHubID: nil, now: Date()).first?.unopened, false,
            "a row is unopened only when the boot said so"
        )
    }

    /// Settings' button for the Mac on screen is its Macs row's action, with
    /// the same copy: Forget for a Mac that removed this phone, never an
    /// "Unlink" that behaves like Forget.
    func testSettingsOffersTheSameActionAsTheMacsRow() {
        let removed = SettingsView.removalAsk(for: item(removed: true, canForget: true, isActive: true))
        XCTAssertEqual(removed?.action, .forget)
        XCTAssertEqual(removed?.button, "Forget")
        XCTAssertEqual(removed?.title, "Forget Acme Mac?")
        XCTAssertEqual(removed?.message, "Its data on this iPhone is deleted.")

        let healthy = SettingsView.removalAsk(for: item(isActive: true))
        XCTAssertEqual(healthy?.action, .unlink)
        XCTAssertEqual(healthy?.title, "Unlink Acme Mac?")

        XCTAssertEqual(SettingsView.removalAsk(for: item(canForget: true, isActive: true))?.action, .forget, "long offline")
        XCTAssertNil(SettingsView.removalAsk(for: nil))
    }

    func testMoveIndexMath() {
        XCTAssertEqual(MacsModel.targetIndex(from: 2, destination: 0), 0, "up")
        XCTAssertEqual(MacsModel.targetIndex(from: 0, destination: 3), 2, "down: the offset counts the row itself")
        XCTAssertNil(MacsModel.targetIndex(from: 1, destination: 1), "dropped where it was")
        XCTAssertNil(MacsModel.targetIndex(from: 1, destination: 2), "just below itself")
    }

    /// Review round 1 (F9): an unreadable registry row is listed at its own
    /// place, so a drag writes the order it shows: registry [X (unreadable),
    /// A, B], A dragged below B.
    func testADragOverAnUnreadableRowSavesTheShownOrder() throws {
        let path = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString + ".sqlite").path
        addTeardownBlock { try? FileManager.default.removeItem(atPath: path) }
        let registry = try HubRegistry(path: path)
        for hubID in ["hub-x", "hub-a", "hub-b"] {
            try registry.upsert(LinkRecord(
                hubID: hubID, macName: hubID, scope: .private, ownerName: "_owner-acme", userRecordName: "_owner-acme",
                nonce: "n", dataShareURL: nil, relayShareURL: nil, deviceID: nil, linkedAt: nil
            ), now: Date(timeIntervalSince1970: 1_000))
        }
        try DatabaseQueue(path: path).write { db in
            try db.execute(sql: "UPDATE hubs SET link_json = ? WHERE hub_id = 'hub-x'", arguments: [Data("{not json".utf8)])
        }
        func items() throws -> [HubListItem] {
            HubListModel.items(
                rows: try registry.rows(), unreadable: try registry.unreadableHubIDs(), sessions: [:], activeHubID: nil, now: Date()
            )
        }
        XCTAssertEqual(try items().map(\.id), ["hub-x", "hub-a", "hub-b"], "the registry's order")

        let move = try XCTUnwrap(MacsModel.registryMove(try items(), from: [1], to: 3))
        try registry.move(move.hubID, to: move.index)

        XCTAssertEqual(try registry.hubIDs(), ["hub-x", "hub-b", "hub-a"])
        XCTAssertEqual(try items().map(\.id), try registry.hubIDs(), "the saved order is the shown one")
    }

    // MARK: - Finishing Relay links (relay client Phase 3 Task 10, mockup 7.4)

    private func promoted(_ state: PromotedLink.State, hubID: String = "hub-build") -> PromotedLink {
        var record = LinkRecord(
            hubID: hubID, macName: "build-box", scope: .private, ownerName: "", userRecordName: "", nonce: "n",
            dataShareURL: nil, relayShareURL: nil
        )
        record.setRelay(mac: String(repeating: "m", count: 52))
        return PromotedLink(link: record, slot: "slot-1", slotExpiresAt: Date(), state: state, since: Date())
    }

    func testEveryNeedsOwnerReasonHasItsRowCopyAndActions() {
        let expected: [PromotedLink.Reason: (String, [MacsModel.FinishingRow.Action])] = [
            .slotExpired: ("The link timed out on Relay. Try again, or cancel it.", [.tryAgain, .cancel]),
            .slotsFull: ("Relay already has 3 towers. Remove one, then try again, or cancel this link.", [.manageMacs, .tryAgain, .cancel]),
            .replacementLimit: ("Too many tower changes on Relay. Try again later, or cancel this link.", [.tryAgain, .cancel]),
            .notPaying: ("Relay isn't active on this iPhone. Try again when it is, or cancel this link.", [.tryAgain, .cancel]),
            .hubNotOnRelay: (
                "build-box isn't on Relay yet. Keep Watchtower open on it and try again, or cancel this link.", [.tryAgain, .cancel]
            ),
            .notConfirmed: ("Relay didn't confirm the link. Try again, or cancel it.", [.tryAgain, .cancel]),
            .updateApp: ("Update Watchtower to finish this link, or cancel it.", [.tryAgain, .cancel]),
            .tooManyMacs: ("You can link up to 4 towers. Unlink one, then try again, or cancel this link.", [.tryAgain, .cancel])
        ]
        XCTAssertEqual(Set(expected.keys), Set(PromotedLink.Reason.allCases))
        for (reason, (line, actions)) in expected {
            let row = MacsModel.finishingRows([promoted(.needsOwner(reason))], running: [], failed: []).first
            XCTAssertEqual(row?.line, line, "\(reason)")
            XCTAssertEqual(row?.actions, actions, "\(reason)")
            XCTAssertNil(row?.note)
            XCTAssertEqual(row?.showsProgress, false)
        }
        XCTAssertEqual(MacsModel.FinishingRow.Action.manageMacs.title, "Manage towers")
        XCTAssertEqual(MacsModel.FinishingRow.Action.tryAgain.title, "Try Again")
        XCTAssertEqual(MacsModel.FinishingRow.Action.cancel.title, "Cancel")
    }

    func testABusyRowHasNoActionsAndAFailedOneOffersTryAgain() {
        let link = promoted(.promoteSent)
        let busy = MacsModel.finishingRows([link], running: [link.hubID], failed: []).first
        XCTAssertEqual(busy?.status, .busy)
        XCTAssertEqual(busy?.line, "Finishing the link…")
        XCTAssertEqual(busy?.note, "No actions while an attempt runs.")
        XCTAssertEqual(busy?.showsProgress, true)
        XCTAssertEqual(busy?.actions, [])
        let failed = MacsModel.finishingRows([link], running: [], failed: [link.hubID]).first
        XCTAssertEqual(failed?.line, "Couldn't finish the link. Watchtower tries again when it opens.")
        XCTAssertEqual(failed?.actions, [.tryAgain, .cancel])
        let resting = MacsModel.finishingRows([link], running: [], failed: []).first
        XCTAssertEqual(resting?.status, .finishing)
        XCTAssertEqual(resting?.line, "Finishing the link…")
        XCTAssertTrue(failed?.toneUses.allSatisfy { $0.tone != .orange } ?? false)
    }

    func testTheCancelConfirmationCopy() {
        XCTAssertEqual(MacsModel.cancelQuestion("build-box"), "Cancel the link to build-box? It frees its Relay slot.")
        XCTAssertEqual(MacsModel.cancelLink, "Cancel Link")
        XCTAssertEqual(MacsModel.keepTrying, "Keep Trying")
    }

    // MARK: - Transport lines (relay client Phase 4 Task 7, mockup S07)

    private var calendar: Calendar { .current }

    /// Today at 10:42, with "now" at noon: the line's time reads "Today 10:42".
    private var morning: (at: Date, now: Date) {
        let start = calendar.startOfDay(for: Date())
        return (start.addingTimeInterval(10 * 3_600 + 42 * 60), start.addingTimeInterval(12 * 3_600))
    }

    private func link(_ transport: TransportKind?, by: String? = nil, at: Date? = nil) -> LinkRecord {
        var record = LinkRecord(
            hubID: "hub-acme", macName: "Acme Mac", scope: .private, ownerName: "", userRecordName: "", nonce: "n",
            dataShareURL: nil, relayShareURL: nil, deviceID: "device-1"
        )
        if transport == .relay { record.setRelay(mac: String(repeating: "m", count: 52)) }
        record.switchedBy = by
        record.switchedAt = at
        return record
    }

    func testTransportLines() {
        let (at, now) = morning
        let own = "device-1"
        let table: [(LinkRecord, Bool, String)] = [
            (link(nil), false, "iCloud"),
            (link(.cloudKit), false, "iCloud"),
            (link(.relay), false, "Relay"),
            (link(.relay, by: "device-1", at: at), false, "Relay · switched by this iPhone, Today 10:42"),
            (link(.relay, by: "device-2", at: at), false, "Relay · switched by another iPhone, Today 10:42"),
            (link(.cloudKit, by: "device-1", at: at), false, "iCloud · switched by this iPhone, Today 10:42"),
            (link(.cloudKit, by: "device-2", at: at), false, "iCloud · switched by another iPhone, Today 10:42"),
            (link(.cloudKit, by: "entitlement_expired", at: at), false, "iCloud · your subscription ended, Today 10:42"),
            (link(.relay, by: "entitlement_expired", at: at), false, "Relay · your subscription ended, Today 10:42"),
            (link(.relay, by: "device-1"), false, "Relay · switched by this iPhone"),
            (link(.cloudKit, by: "entitlement_expired"), false, "iCloud · your subscription ended"),
            (link(.relay, at: at), false, "Relay"),
            (link(.relay, by: "device-1", at: at), true, "Switching…"),
            (link(nil), true, "Switching…")
        ]
        for (record, inFlight, expected) in table {
            XCTAssertEqual(MacsModel.transportLine(record, ownDeviceID: own, inFlight: inFlight, subscriptionEnded: true, now: now), expected)
        }
        XCTAssertEqual(
            MacsModel.transportLine(link(.relay, by: "device-1", at: at), ownDeviceID: nil, inFlight: false, subscriptionEnded: true, now: now),
            "Relay · switched by another iPhone, Today 10:42", "no own id: nobody is this iPhone"
        )
    }

    /// A paying phone, and one that never subscribed, is not told its subscription ended (relay-client-subscription.md: a charged
    /// owner is never told "ended"): a move for a lapse reads the plain name, in the line and in the footnote.
    func testALapseMoveIsToldOnlyToAPhoneWhoseSubscriptionEnded() {
        let (at, now) = morning
        let record = link(.cloudKit, by: "entitlement_expired", at: at)
        let phases: [(RelayAccountCenter.Phase, Bool)] = [
            (.free(ended: true), true), (.moved, true), (.free(ended: false), false),
            (.paying(grace: false, macs: []), false), (.paying(grace: true, macs: []), false),
            (.checking, false), (.unknown, false)
        ]
        for (phase, ended) in phases {
            XCTAssertEqual(phase.subscriptionEnded, ended, "\(phase)")
            XCTAssertEqual(
                MacsModel.transportLine(
                    record, ownDeviceID: "device-1", inFlight: false, subscriptionEnded: phase.subscriptionEnded, now: now
                ),
                ended ? "iCloud · your subscription ended, Today 10:42" : "iCloud", "\(phase)"
            )
            XCTAssertEqual(
                MacsModel.switchedByText(record, ownDeviceID: "device-1", subscriptionEnded: phase.subscriptionEnded),
                ended ? "when your subscription ended" : nil, "\(phase)"
            )
        }
    }

    /// After this phone deleted its Relay account (#3349, D4) the move it made says so, in every phase and over "your
    /// subscription ended": the wipe's stamp, or the Mac's lapse move at or after the wipe. A lapse move from before the
    /// wipe keeps its own reason, a move by a phone is told as before, and the stamp alone (no deletion on record) says
    /// nothing.
    func testAMoveTheDeletionMadeSaysTheAccountWasDeleted() {
        let (at, now) = morning
        let stamped = link(.cloudKit, by: RelayAccountDeletion.deletedReason, at: at)
        let answered = link(.cloudKit, by: "entitlement_expired", at: at)
        for moved in [stamped, answered] {
            for ended in [true, false] {
                XCTAssertEqual(
                    MacsModel.transportLine(
                        moved, ownDeviceID: "device-1", inFlight: false, subscriptionEnded: ended, accountDeletedAt: at, now: now
                    ),
                    "iCloud · your Relay account was deleted, Today 10:42"
                )
                XCTAssertEqual(
                    MacsModel.switchedByText(moved, ownDeviceID: "device-1", subscriptionEnded: ended, accountDeletedAt: at),
                    "when your Relay account was deleted"
                )
            }
        }
        let earlier = link(.cloudKit, by: "entitlement_expired", at: at.addingTimeInterval(-60))
        XCTAssertEqual(
            MacsModel.transportLine(
                earlier, ownDeviceID: "device-1", inFlight: false, subscriptionEnded: true, accountDeletedAt: at, now: now
            ),
            "iCloud · your subscription ended, Today 10:41",
            "an earlier lapse keeps its own reason"
        )
        XCTAssertEqual(
            MacsModel.transportLine(
                link(.cloudKit, by: "device-1", at: at), ownDeviceID: "device-1", inFlight: false, subscriptionEnded: false,
                accountDeletedAt: at, now: now
            ),
            "iCloud · switched by this iPhone, Today 10:42"
        )
        XCTAssertEqual(
            MacsModel.transportLine(answered, ownDeviceID: "device-1", inFlight: false, subscriptionEnded: true, now: now),
            "iCloud · your subscription ended, Today 10:42"
        )
        XCTAssertEqual(
            MacsModel.transportLine(stamped, ownDeviceID: "device-1", inFlight: false, subscriptionEnded: true, now: now),
            "iCloud",
            "a later account paid: the stamp says nothing"
        )
        XCTAssertNil(MacsModel.switchedByText(stamped, ownDeviceID: "device-1", subscriptionEnded: true))
    }

    /// A move a reset's wipe made (`resetReason`, I1) says Relay was reset on this iPhone, never that the account was
    /// deleted: no relay confirmed anything, and a reset sets no deletion time.
    func testAMoveTheResetMadeNeverSaysTheAccountWasDeleted() {
        let (at, now) = morning
        let reset = link(.cloudKit, by: RelayAccountDeletion.resetReason, at: at)
        for ended in [true, false] {
            let line = MacsModel.transportLine(
                reset, ownDeviceID: "device-1", inFlight: false, subscriptionEnded: ended, accountReset: true, now: now
            )
            XCTAssertEqual(line, "iCloud · Relay was reset on this iPhone, Today 10:42")
            XCTAssertFalse(line.contains(RelayAccountDeletionCopy.routeDeleted))
            let footnote = MacsModel.switchedByText(
                reset, ownDeviceID: "device-1", subscriptionEnded: ended, accountReset: true
            )
            XCTAssertEqual(footnote, "when Relay was reset on this iPhone")
            XCTAssertFalse(footnote?.contains(RelayAccountDeletionCopy.routeDeleted) ?? false)
        }
    }

    /// Once a later account pays (`accountReset` false), a reset's move reads the plain route name, as a deletion's does
    /// (F3): the reset is no longer the last word on the account.
    func testAResetsMoveReadsThePlainNameOnceALaterAccountPays() {
        let (at, now) = morning
        let reset = link(.cloudKit, by: RelayAccountDeletion.resetReason, at: at)
        for ended in [true, false] {
            XCTAssertEqual(
                MacsModel.transportLine(reset, ownDeviceID: "device-1", inFlight: false, subscriptionEnded: ended, now: now),
                "iCloud"
            )
            XCTAssertNil(MacsModel.switchedByText(reset, ownDeviceID: "device-1", subscriptionEnded: ended))
        }
    }

    /// The hub writes the phone's device id lower-case (`b.id.String()`); the link keeps `UUID.uuidString`.
    func testThisIPhoneIsTheGrantDeviceIDWhateverItsCase() {
        let (at, now) = morning
        let id = UUID()
        var record = link(.relay, by: id.uuidString.lowercased(), at: at)
        XCTAssertEqual(
            MacsModel.transportLine(record, ownDeviceID: id.uuidString, inFlight: false, subscriptionEnded: true, now: now),
            "Relay · switched by this iPhone, Today 10:42"
        )
        record.switchedBy = UUID().uuidString.lowercased()
        XCTAssertEqual(
            MacsModel.transportLine(record, ownDeviceID: id.uuidString, inFlight: false, subscriptionEnded: true, now: now),
            "Relay · switched by another iPhone, Today 10:42"
        )
    }

    func testAnotherPhonesIDNeverShows() {
        let (at, now) = morning
        for by in ["device-2", "7B1E5C0A-1234-4F6A-9B1F-0123456789AB", "entitlement_expired", "device-1"] {
            let line = MacsModel.transportLine(
                link(.relay, by: by, at: at), ownDeviceID: "device-1", inFlight: false, subscriptionEnded: true, now: now
            )
            XCTAssertFalse(line.contains("device-"), line)
            XCTAssertFalse(line.contains("7B1E5C0A"), line)
            XCTAssertFalse(line.contains("entitlement_expired"), line)
        }
    }

    func testTheRowsInFlightFollowTheUpgradeAndTheRequest() {
        var record = link(nil)
        XCTAssertFalse(HubListModel.isSwitching(record))
        record.relayUpgrade = RelayUpgradeRecord(step: .vouching)
        XCTAssertTrue(HubListModel.isSwitching(record), "an upgrade under way")
        record.relayUpgrade = RelayUpgradeRecord(step: .switched)
        XCTAssertFalse(HubListModel.isSwitching(record))
        record.relayUpgrade = RelayUpgradeRecord(step: .requested, refusal: .relayOff)
        XCTAssertFalse(HubListModel.isSwitching(record), "a refused upgrade is over")
        record.relayUpgrade = nil
        var request = TransportRequestRecord(target: .cloudKit, controlID: "c1", reason: nil, at: Date())
        record.transportRequest = request
        XCTAssertTrue(HubListModel.isSwitching(record), "an open request")
        request.refusal = .lapseNoAnswer
        record.transportRequest = request
        XCTAssertFalse(HubListModel.isSwitching(record), "a lapse nobody answered shows nothing of its own")
    }
}
