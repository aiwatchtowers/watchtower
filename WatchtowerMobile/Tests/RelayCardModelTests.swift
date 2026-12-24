import Foundation
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Settings → Macs' Relay card (relay client Phase 4 Task 7, mockup S01–S06, S41, S55): every phase's rows, line and
/// action, with the mockup's exact texts.
@MainActor
final class RelayCardModelTests: XCTestCase {
    private func available() throws -> RelayAvailability {
        .available(try RelayOrigin("https://relay.example.com"))
    }

    private func card(
        _ phase: RelayAccountCenter.Phase, unconfirmed: Bool = false, availability: RelayAvailability? = nil
    ) throws -> RelayCardModel {
        try XCTUnwrap(RelayCardModel(
            availability: try availability ?? self.available(), phase: phase, unconfirmedPurchase: unconfirmed
        ))
    }

    private func rows(_ model: RelayCardModel) -> [[String]] {
        model.rows.map { [$0.title, $0.value ?? ""] }
    }

    /// The subscription's three slots, never the phone's four Macs (`HubRegistry.limit`): the card takes no limit, so the
    /// view cannot hand it the wrong one.
    func testTheCardCountsAgainstTheRelaysSlots() throws {
        let model = try card(.paying(grace: false, macs: ["a", "b"]))
        XCTAssertEqual(model.rows.last?.value, "2 of 3")
        XCTAssertEqual(HostedRelayLimits.maxMacSlots, 3)
        XCTAssertNotEqual(HubRegistry.limit, HostedRelayLimits.maxMacSlots, "the two limits differ: keep them apart")
    }

    func testOnlyACardWithNoLinkRowIsItselfThePress() throws {
        XCTAssertEqual(try card(.free(ended: false)).cardAction, .openSubscription)
        XCTAssertEqual(try card(.free(ended: false), unconfirmed: true).cardAction, .openSubscription)
        XCTAssertNil(try card(.free(ended: true)).cardAction, "Subscribe is its own link row")
        XCTAssertNil(try card(.unknown).cardAction, "Retry is its own link row")
        XCTAssertNil(try card(.moved).cardAction)
        XCTAssertNil(try card(.paying(grace: false, macs: [])).cardAction)
    }

    func testEveryPhaseHasItsRowsAndAction() throws {
        struct Case {
            let phase: RelayAccountCenter.Phase
            let rows: [[String]]
            let line: String?
            let action: RelayCardModel.Action?
            let actionTitle: String?
        }
        let table: [Case] = [
            Case(phase: .free(ended: false), rows: [["Relay", "Not subscribed"]], line: nil, action: .openSubscription, actionTitle: nil),
            Case(phase: .checking, rows: [["Relay", "Checking…"]], line: nil, action: nil, actionTitle: nil),
            Case(phase: .unknown, rows: [["Relay", ""]], line: "Couldn't reach Relay.", action: .retry, actionTitle: "Retry"),
            Case(
                phase: .paying(grace: false, macs: ["a", "b"]),
                rows: [["Subscription", "Active"], ["Towers on this subscription", "2 of 3"]], line: nil, action: nil, actionTitle: nil
            ),
            Case(
                phase: .paying(grace: true, macs: ["a", "b"]),
                rows: [["Subscription", "Active"], ["Towers on this subscription", "2 of 3"]],
                line: "Active. Check your payment in the App Store.", action: nil, actionTitle: nil
            ),
            Case(
                phase: .free(ended: true), rows: [["Subscription", "Ended"]], line: "Your subscription ended.",
                action: .openSubscription, actionTitle: "Subscribe"
            ),
            Case(
                phase: .moved, rows: [["Subscription", "Moved"]], line: "Your subscription moved to another iPhone.",
                action: .restore, actionTitle: "Restore Purchases"
            )
        ]
        for entry in table {
            let model = try card(entry.phase)
            XCTAssertEqual(rows(model), entry.rows, "\(entry.phase)")
            XCTAssertEqual(model.line, entry.line, "\(entry.phase)")
            XCTAssertEqual(model.action, entry.action, "\(entry.phase)")
            XCTAssertEqual(model.actionTitle, entry.actionTitle, "\(entry.phase)")
        }
    }

    func testAnUnconfirmedPurchaseIsNeverNotSubscribed() throws {
        for phase: RelayAccountCenter.Phase in [.free(ended: false), .free(ended: true), .unknown] {
            let model = try card(phase, unconfirmed: true)
            XCTAssertEqual(rows(model), [["Subscription", "Not confirmed"]], "\(phase)")
            XCTAssertEqual(model.line, "Your purchase isn't confirmed yet.", "\(phase)")
            XCTAssertEqual(model.action, .openSubscription, "\(phase)")
            XCTAssertNil(model.actionTitle, "the line row itself opens it")
        }
        XCTAssertEqual(try card(.paying(grace: false, macs: []), unconfirmed: true).rows.first?.value, "Active")
        XCTAssertEqual(try card(.moved, unconfirmed: true).action, .restore)
        XCTAssertEqual(try card(.checking, unconfirmed: true).rows.first?.value, "Checking…")
    }

    func testAnUnavailableRelayHasNoCard() {
        for availability in [RelayAvailability.off(.notConfigured), .off(.unsupportedDevice)] {
            XCTAssertNil(RelayCardModel(
                availability: availability, phase: .free(ended: false), unconfirmedPurchase: true
            ))
        }
    }

    func testTheSlotCountReadsNOfThree() throws {
        for (macs, text) in [([], "0 of 3"), (["a"], "1 of 3"), (["a", "b", "c"], "3 of 3")] {
            XCTAssertEqual(try card(.paying(grace: false, macs: macs)).rows.last?.value, text)
        }
    }

    func testCardTonesAreDeclared() throws {
        for phase: RelayAccountCenter.Phase in [
            .checking, .unknown, .free(ended: false), .free(ended: true), .paying(grace: false, macs: []),
            .paying(grace: true, macs: []), .moved
        ] {
            let model = try card(phase)
            XCTAssertFalse(model.toneUses.isEmpty, "\(phase)")
            XCTAssertTrue(model.toneUses.allSatisfy { $0.tone != .orange }, "Relay is never a waiting-for-you element")
        }
        let grace = try card(.paying(grace: true, macs: []))
        XCTAssertTrue(grace.toneUses.contains { $0.element == "relay card line" && $0.tone == .secondary })
        XCTAssertTrue(try card(.unknown).toneUses.contains { $0.element == "relay card line" && $0.tone == .red })
    }

    func testAnEmptyOriginShowsNoRelayUI() throws {
        XCTAssertNil(RelayCardModel(
            availability: .off(.notConfigured), phase: .free(ended: false), unconfirmedPurchase: false
        ))
        // The Macs list is today's: no transport line on any row.
        var link = LinkRecord(
            hubID: "hub-acme", macName: "Acme Mac", scope: .private, ownerName: "o", userRecordName: "o", nonce: "n",
            dataShareURL: nil, relayShareURL: nil, deviceID: "device-1"
        )
        link.switchedBy = "device-1"
        link.switchedAt = Date()
        let row = HubRow(
            link: link, flavor: nil, sortOrder: 0, state: .linked, grantMissingSince: nil, lastHeartbeatAt: Date(), linkedOn: Date()
        )
        let off = HubListModel.items(rows: [row], sessions: [:], activeHubID: nil, now: Date())
        XCTAssertNil(off.first?.transportLine)
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: try XCTUnwrap(UserDefaults(suiteName: "p4t7-\(UUID())")))
        XCTAssertNil(env.relayAccount, "no center without a relay")
        XCTAssertTrue(env.hubListItems([row], now: Date()).allSatisfy { $0.transportLine == nil })
        let shown = HubListModel.items(rows: [row], sessions: [:], showsTransport: true, activeHubID: nil, now: Date())
        XCTAssertEqual(shown.first?.transportLine?.hasPrefix("iCloud · switched by this iPhone"), true)
    }

    // MARK: - Delete Relay Account (#3349, spec §4.1, mockup D1–D8)

    private static let everyPhase: [RelayAccountCenter.Phase] = [
        .checking, .unknown, .free(ended: false), .free(ended: true), .paying(grace: false, macs: ["a"]),
        .paying(grace: true, macs: []), .moved
    ]

    private func deletionCard(
        _ phase: RelayAccountCenter.Phase,
        _ deletion: RelayAccountDeletion.State,
        identity: Bool = true,
        subscription: StoreKitSubscription = .inactive,
        unconfirmed: Bool = false
    ) throws -> RelayCardModel {
        try XCTUnwrap(RelayCardModel(
            availability: try available(), phase: phase, unconfirmedPurchase: unconfirmed, deletion: deletion,
            hasIdentity: identity, subscription: subscription
        ))
    }

    private func lineTone(_ model: RelayCardModel) -> PhoneTone? {
        model.toneUses.first { $0.element == "relay card line" }?.tone
    }

    /// D1: the red last row, in every phase while the phone holds an identity; with none there is no account and no row.
    func testTheDeleteRowShowsInEveryPhaseOnlyWithAnIdentity() throws {
        for phase in Self.everyPhase {
            for unconfirmed in [false, true] {
                let model = try deletionCard(phase, .idle, unconfirmed: unconfirmed)
                XCTAssertEqual(model.deleteRow, RelayCardModel.DeleteRow(title: "Delete Relay Account", busy: false), "\(phase)")
                XCTAssertTrue(model.toneUses.contains { $0.element == "relay card delete row" && $0.tone == .red }, "\(phase)")
                XCTAssertNil(try deletionCard(phase, .idle, identity: false, unconfirmed: unconfirmed).deleteRow, "\(phase)")
                let plain = try card(phase, unconfirmed: unconfirmed)
                XCTAssertEqual(rows(model), rows(plain), "the row adds to the card and changes nothing else")
                XCTAssertEqual(model.line, plain.line)
                XCTAssertEqual(model.action, plain.action)
                XCTAssertEqual(model.actionTitle, plain.actionTitle)
            }
        }
    }

    /// #3548: the towers row opens the slots at any count, so a dead tower goes with 1 of 3 taken; not with none taken,
    /// nor while a deletion runs, waits or finishes (the slots go with the account).
    func testTheTowersRowOpensTheSlotsAtAnyCount() throws {
        for macs in [["a"], ["a", "b"], ["a", "b", "c"]] {
            let model = try card(.paying(grace: false, macs: macs))
            XCTAssertEqual(model.rows.map(\.action), [nil, .manageTowers])
            XCTAssertNil(model.cardAction, "only that row is pressed, never the card")
        }
        XCTAssertEqual(try card(.paying(grace: false, macs: [])).rows.map(\.action), [nil, nil])
        let paying = RelayAccountCenter.Phase.paying(grace: false, macs: ["a"])
        for deletion in [RelayAccountDeletion.State.deleting, .waiting, .finishing(reset: false)] {
            XCTAssertEqual(try deletionCard(paying, deletion).rows.map(\.action), [nil, nil], "\(deletion)")
        }
        XCTAssertEqual(try deletionCard(paying, .notStarted).rows.last?.action, .manageTowers)
    }

    /// D3: the row reads Deleting… with a spinner and cannot be pressed; the rows stay the phase's.
    func testDeletingDisablesTheRow() throws {
        let model = try deletionCard(.paying(grace: false, macs: ["a"]), .deleting)
        XCTAssertEqual(rows(model), [["Subscription", "Active"], ["Towers on this subscription", "1 of 3"]])
        XCTAssertNil(model.line)
        XCTAssertEqual(model.deleteRow, RelayCardModel.DeleteRow(title: "Deleting…", busy: true))
        XCTAssertTrue(model.toneUses.contains { $0.element == "relay card delete row" && $0.tone == .secondary })
    }

    /// D6: no answer; the row is hidden and **Try Again** is the same action.
    func testWaitingHidesTheRowAndOffersTryAgain() throws {
        for phase in Self.everyPhase {
            let model = try deletionCard(phase, .waiting)
            XCTAssertEqual(model.line, "Your account will be deleted when Relay is reachable.", "\(phase)")
            XCTAssertEqual(lineTone(model), .secondary, "\(phase)")
            XCTAssertEqual(model.action, .retryDeletion, "\(phase)")
            XCTAssertEqual(model.actionTitle, "Try Again", "\(phase)")
            XCTAssertNil(model.deleteRow, "\(phase)")
        }
        XCTAssertEqual(rows(try deletionCard(.paying(grace: false, macs: []), .waiting)), [
            ["Subscription", "Active"], ["Towers on this subscription", "0 of 3"]
        ])
    }

    /// F2: a wipe that stopped on this iPhone (a move not saved) says it finishes here, never that Relay must be
    /// reachable; a reset's line promises no deletion. The row is hidden, buys wait, **Try Again** finishes it.
    func testFinishingSaysItFinishesOnThisIPhone() throws {
        for phase in Self.everyPhase {
            let deleted = try deletionCard(phase, .finishing(reset: false))
            XCTAssertEqual(deleted.line, "Relay account deleted. Finishing on this iPhone…", "\(phase)")
            let reset = try deletionCard(phase, .finishing(reset: true))
            XCTAssertEqual(reset.line, "Finishing on this iPhone…", "\(phase)")
            for model in [deleted, reset] {
                XCTAssertEqual(lineTone(model), .secondary, "\(phase)")
                XCTAssertEqual(model.action, .retryDeletion, "\(phase)")
                XCTAssertEqual(model.actionTitle, "Try Again", "\(phase)")
                XCTAssertNil(model.deleteRow, "\(phase)")
            }
        }
        XCTAssertTrue(RelayCardModel.buysBlocked(.finishing(reset: false)))
        XCTAssertTrue(RelayCardModel.buysBlocked(.finishing(reset: true)))
    }

    /// D5: red, the told Macs named, **Try Again**, the row stays.
    func testRefusedNamesTheUnlinkedMacsAndOffersTryAgain() throws {
        let table: [([String], String)] = [
            ([], "Relay didn't confirm the deletion."),
            (["Home Mac"], "Relay didn't confirm the deletion. Home Mac was unlinked."),
            (["Home Mac", "Lab Mac"], "Relay didn't confirm the deletion. Home Mac was unlinked. Lab Mac was unlinked.")
        ]
        for (unlinked, line) in table {
            let model = try deletionCard(.paying(grace: false, macs: []), .refused(unlinked: unlinked))
            XCTAssertEqual(model.line, line)
            XCTAssertEqual(lineTone(model), .red)
            XCTAssertEqual(model.action, .retryDeletion)
            XCTAssertEqual(model.actionTitle, "Try Again")
            XCTAssertEqual(model.deleteRow, RelayCardModel.DeleteRow(title: "Delete Relay Account", busy: false))
        }
    }

    /// D8: the marker could not be saved; nothing was sent.
    func testNotStartedSaysNothingWasDeletedInRed() throws {
        let model = try deletionCard(.paying(grace: false, macs: ["a"]), .notStarted)
        XCTAssertEqual(rows(model), [["Subscription", "Active"], ["Towers on this subscription", "1 of 3"]])
        XCTAssertEqual(model.line, "Nothing was deleted. Try again.")
        XCTAssertEqual(lineTone(model), .red)
        XCTAssertEqual(model.action, .retryDeletion)
        XCTAssertEqual(model.actionTitle, "Try Again")
        XCTAssertEqual(model.deleteRow, RelayCardModel.DeleteRow(title: "Delete Relay Account", busy: false))
    }

    /// A reset (an identity that never signs again) says so instead of "deleted": no relay confirmed it.
    func testAResetSaysRelayWasResetHere() throws {
        let model = try deletionCard(
            .free(ended: false), .deleted(untold: ["Home Mac"], reset: true), identity: false, subscription: .active)
        XCTAssertEqual(model.line, "Relay was reset on this iPhone. Its Relay data is erased 7 days after the "
            + "subscription ends — cancel it in Apple's subscriptions. "
            + "Home Mac wasn't told — remove this iPhone in Watchtower on that Mac.")
        XCTAssertEqual(model.action, .manageSubscription)
    }

    /// D4 and D7: the free phone's card, the result line, and **Manage Subscription** only while StoreKit reports a
    /// current subscription; without one the card opens the subscription screen as a free phone's does.
    func testDeletedIsTheFreeCardWithTheResultLine() throws {
        for phase: RelayAccountCenter.Phase in [.free(ended: false), .checking, .unknown] {
            let plain = try deletionCard(phase, .deleted(untold: []), identity: false)
            XCTAssertEqual(rows(plain), [["Relay", "Not subscribed"]], "\(phase)")
            XCTAssertEqual(plain.line, "Relay account deleted.")
            XCTAssertEqual(lineTone(plain), .secondary)
            XCTAssertEqual(plain.action, .openSubscription)
            XCTAssertNil(plain.actionTitle)
            XCTAssertEqual(plain.cardAction, .openSubscription)
            XCTAssertNil(plain.deleteRow)

            let billed = try deletionCard(phase, .deleted(untold: []), identity: false, subscription: .active)
            XCTAssertEqual(billed.line, "Relay account deleted. Your Apple subscription is still active.")
            XCTAssertEqual(billed.action, .manageSubscription)
            XCTAssertEqual(billed.actionTitle, "Manage Subscription")
            XCTAssertNil(billed.cardAction)
        }
        let untold = try deletionCard(.free(ended: false), .deleted(untold: ["Home Mac"]), identity: false, subscription: .active)
        XCTAssertEqual(
            untold.line,
            "Relay account deleted. Home Mac wasn't told — remove this iPhone in Watchtower on that Mac. "
                + "Your Apple subscription is still active."
        )
        let two = try deletionCard(.free(ended: false), .deleted(untold: ["Home Mac", "Lab Mac"]), identity: false)
        XCTAssertEqual(
            two.line,
            "Relay account deleted. Home Mac wasn't told — remove this iPhone in Watchtower on that Mac. "
                + "Lab Mac wasn't told — remove this iPhone in Watchtower on that Mac."
        )
    }

    /// StoreKit gave no answer in time (or none yet): the Deleted card still offers **Manage Subscription**, with no
    /// claim that the subscription is active; only StoreKit's definite none leaves the plain card (#3349).
    func testAnUnknownSubscriptionStillOffersManageSubscription() throws {
        let unknown = try deletionCard(.free(ended: false), .deleted(untold: []), identity: false, subscription: .unknown)
        XCTAssertEqual(unknown.line, "Relay account deleted.")
        XCTAssertEqual(unknown.action, .manageSubscription)
        XCTAssertEqual(unknown.actionTitle, "Manage Subscription")
        XCTAssertNil(unknown.cardAction)
        let none = try deletionCard(.free(ended: false), .deleted(untold: []), identity: false, subscription: .inactive)
        XCTAssertEqual(none.action, .openSubscription)
        XCTAssertNil(none.actionTitle)
    }

    /// A later Buy or Restore made a new account: its own card, with its own delete row.
    func testANewAccountAfterADeletionShowsItsOwnCard() throws {
        let model = try deletionCard(.paying(grace: false, macs: []), .deleted(untold: ["Home Mac"]), identity: true)
        XCTAssertEqual(rows(model), [["Subscription", "Active"], ["Towers on this subscription", "0 of 3"]])
        XCTAssertNil(model.line)
        XCTAssertEqual(model.deleteRow?.title, "Delete Relay Account")
    }

    /// Buy and Restore wait while a deletion runs or waits for its answer; a Refused gives them back.
    func testBuyAndRestoreAreDisabledWhileADeletionRunsOrWaits() throws {
        let blocked: [(RelayAccountDeletion.State, Bool)] = [
            (.idle, false), (.deleting, true), (.waiting, true), (.notStarted, false), (.refused(unlinked: []), false),
            (.deleted(untold: []), false)
        ]
        for (state, blocks) in blocked {
            XCTAssertEqual(RelayCardModel.buysBlocked(state), blocks, "\(state)")
        }
        XCTAssertFalse(try deletionCard(.moved, .deleting).actionEnabled, "Restore Purchases")
        XCTAssertFalse(try deletionCard(.free(ended: true), .deleting).actionEnabled, "Subscribe")
        XCTAssertTrue(try deletionCard(.unknown, .deleting).actionEnabled, "Retry reads the account, it buys nothing")
        XCTAssertTrue(try deletionCard(.moved, .idle).actionEnabled)
        XCTAssertTrue(try deletionCard(.moved, .refused(unlinked: [])).actionEnabled)
        XCTAssertTrue(try deletionCard(.moved, .waiting).actionEnabled, "Try Again")

        func screen(_ blocks: Bool) -> RelaySubscriptionModel {
            RelaySubscriptionModel(
                purchase: .ready(RelayProduct(id: "p", displayPrice: "$1")), unconfirmed: nil, phase: .free(ended: false),
                config: RelayConfig(origin: nil), buysBlocked: blocks
            )
        }
        XCTAssertEqual(screen(false).primary?.action, .subscribe)
        XCTAssertTrue(screen(false).showsRestore)
        let waiting = screen(true)
        XCTAssertEqual(waiting.primary?.title, screen(false).primary?.title, "the button stays, dimmed")
        XCTAssertNil(waiting.primary?.action, "Subscribe cannot be pressed")
        XCTAssertFalse(waiting.showsRestore, "Restore Purchases cannot be pressed")
        XCTAssertEqual(waiting.restoreTone, .secondary)
    }
}
