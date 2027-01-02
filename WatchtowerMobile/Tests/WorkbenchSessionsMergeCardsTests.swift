import Foundation
import SwiftUI
import UIKit
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Watchman's merge cards on top of Sessions (#3058, One Watchman spec "Phone"): drawn from the
/// `orchestrator_feed` record above the session rows, none without a record, and each tap a `watchman.merged`. Failure
/// modes: no record (an older Mac, none yet), a garbled record, a tap refused or too old, a tap never delivered.
@MainActor
final class WorkbenchSessionsMergeCardsTests: XCTestCase {
    private typealias Fixture = WatchmanFeedFixture

    private static let prLine = "PR #42 is approved and green. Merging into main is yours on this project."

    /// The command's own request, nested under `params` as `watchman_act` carries it.
    private func inner(_ outbox: FakeWatchmanOutbox) -> [String: JSONValue] {
        guard case let .object(params)? = outbox.enqueued.first?.params["params"] else { return [:] }
        return params
    }

    private func host(_ root: AppRoot, feed: OrchestratorRecord?) -> HostedStack {
        HostedStack(NavigationStack {
            WorkbenchView(
                replica: root.env.workbenchReplica, writer: root.env.boardWriter, workbenchID: DemoSeed.acmeID,
                feed: feed.map { WatchmanFeedSource(record: $0) })
        }, env: root.env, linking: root.linking)
    }

    /// The feed's one merge draws one card, above the first session section.
    func testCardsShownAboveSessions() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let menu = try XCTUnwrap(WorkbenchMenuModel(
            workbenchID: DemoSeed.acmeID, snapshot: root.env.workbenchReplica.snapshot, now: Date(), asOf: nil))
        let section = try XCTUnwrap(menu.sections.first?.title, "the demo's acme has sessions")
        let feed = Fixture.record([
            Fixture.group(1, at: "2026-12-12T12:00:00Z", session: 57),
            Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42, prURL: "https://github.com/acme/app/pull/42")
        ], workbenchID: DemoSeed.acmeID)
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = host(root, feed: feed)
        defer { host.close() }
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains(Self.prLine) && labels.contains { $0.contains(section) }
        }, "the card and the sessions drew: \(labels)")
        XCTAssertEqual(labels.filter { $0 == Self.prLine }.count, 1, "one merge, one card")
        let card = try XCTUnwrap(labels.firstIndex(of: Self.prLine))
        let rows = try XCTUnwrap(labels.firstIndex { $0.contains(section) })
        XCTAssertLessThan(card, rows, "the card stands above the session rows")
        XCTAssertFalse(labels.contains("Watchman"), "no Watchman segment")
    }

    /// No `orchestrator_feed` record (an older Mac, none written yet): no cards, the list as before.
    func testNoFeedNoCards() async throws {
        XCTAssertEqual(WatchmanMergeRow.rows(nil, taps: []), [])
        XCTAssertEqual(
            WatchmanMergeRow.rows(Fixture.record([Fixture.group(1, at: "2026-12-12T12:00:00Z", session: 57)]), taps: []), [],
            "a Watchman group draws no card on Sessions")
        let root = try await WorkbenchHostedDemo.root(self)
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        // Over the replica: the demo hub writes no orchestrator_feed record.
        let host = host(root, feed: nil)
        defer { host.close() }
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains("Switch workbench")
        }, "the screen drew: \(labels)")
        XCTAssertFalse(labels.contains(WatchmanMergeText.merged), "no merge card")
        XCTAssertFalse(labels.contains { $0.contains("Merging") })
    }

    /// "I merged it" on the card sends `watchman_act` `watchman.merged` for the card's item, and the card reads
    /// Checking… until the record settles it.
    func testTapSendsMerged() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let feed = Fixture.record([
            Fixture.merge(9, at: "2026-12-12T13:00:00Z", pr: 42, prURL: "https://github.com/acme/app/pull/42")
        ], workbenchID: DemoSeed.acmeID)
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = host(root, feed: feed)
        defer { host.close() }
        XCTAssertTrue(host.pump { HostedStack.accessibilityLabels(in: host.window).contains(WatchmanMergeText.merged) })
        XCTAssertTrue(WorkbenchHostedDemo.activate(WatchmanMergeText.merged), "the button is there")
        let client = root.env.watchmanChat
        let tapOnItem9 = { client.taps.last { $0.params.params.item == 9 } }
        try await poll({ tapOnItem9().map { $0.state == .queued } ?? false }, "the tap is in the outbox")
        let tap = try XCTUnwrap(tapOnItem9())
        XCTAssertEqual(tap.command, .merged)
        XCTAssertFalse(tap.params.params.anyway)
        let row = try XCTUnwrap(root.env.store.pendingActions().first { $0.id == tap.id })
        XCTAssertEqual(row.action.kind, .watchmanAct)
        XCTAssertEqual(row.action.params["command"], .string("watchman.merged"))
        guard case let .object(params)? = row.action.params["params"] else { return XCTFail("no params") }
        XCTAssertEqual(params["item"], .integer(9))
        XCTAssertTrue(host.pump { HostedStack.accessibilityLabels(in: host.window).contains(WatchmanMergeText.checking) })

        // Settle anyway on a card Watchman could not see land: the same command with `anyway`.
        let outbox = FakeWatchmanOutbox()
        let fake = WatchmanChatClient(link: outbox.link)
        await fake.tap(.merged(requestID: "m1", item: 3, anyway: true))
        XCTAssertEqual(outbox.enqueued.first?.kind, .watchmanAct)
        XCTAssertEqual(outbox.enqueued.first?.params["command"], .string("watchman.merged"))
        XCTAssertEqual(inner(outbox)["item"], .integer(3))
        XCTAssertEqual(inner(outbox)["anyway"], .bool(true))
        XCTAssertNil(inner(outbox)["workbench_id"], "a merge tap names no workbench")
    }

    /// A tap never delivered (listed under Not delivered): the card stays — only the record settles it — with its
    /// buttons back, and the Not delivered line reads "Tell Watchman a merge is done".
    func testTapNotDeliveredKeepsCardAndShowsLine() async throws {
        let feed = Fixture.record([Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 0)])
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(.merged(requestID: "m1", item: 1, anyway: false))
        XCTAssertEqual(WatchmanMergeRow.rows(feed, taps: client.taps).first?.checking, true)
        let rows = outbox.rows(undelivered: ["m1": "Your Mac did not answer in 24 hours"])
        client.receive(rows: rows)
        let cards = WatchmanMergeRow.rows(feed, taps: client.taps)
        XCTAssertEqual(cards.map(\.itemID), [1], "the card stays")
        XCTAssertEqual(cards.first?.buttons, [.copy, .merged])
        XCTAssertEqual(cards.first?.failure, "Your Mac did not answer in 24 hours")
        let notDelivered = NotDeliveredModel(
            items: OutboxItem.rows(rows, .undelivered), snapshot: try demoSnapshot(now: Fixture.now), macName: "Acme Mac",
            now: Fixture.now, calendar: .current, retrying: [], errors: [:])
        XCTAssertEqual(notDelivered.rows.map(\.summary), ["Tell Watchman a merge is done"])
    }

    // MARK: - The card

    func testMergeCardButtons() async throws {
        let feed = Fixture.record([
            Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42, prURL: "https://github.com/acme/app/pull/42"),
            Fixture.merge(2, at: "2026-12-12T13:01:00Z", pr: 0, base: "feature/umbrella", hasCI: false),
            Fixture.merge(3, at: "2026-12-12T13:02:00Z", pr: 0, notLanded: "2026-12-12T13:30:00Z"),
            Fixture.merge(4, at: "2026-12-12T13:03:00Z", pr: 43, notLanded: "2026-12-12T13:30:00Z",
                          prURL: "https://github.com/acme/app/pull/43"),
            Fixture.merge(5, at: "2026-12-12T13:04:00Z", pr: 44, ask: "ask-9"),
            Fixture.merge(6, at: "2026-12-12T13:05:00Z", pr: -1)
        ])
        let cards = WatchmanMergeRow.rows(feed, taps: [])
        XCTAssertEqual(cards[0].line, Self.prLine)
        XCTAssertEqual(cards[0].buttons, [.openPR, .merged])
        XCTAssertEqual(cards[0].prURL?.absoluteString, "https://github.com/acme/app/pull/42")
        XCTAssertEqual(cards[1].line, "Task Billing is approved (this repo has no CI). Merging it into feature/umbrella is yours:")
        XCTAssertEqual(
            cards[1].command, "git switch feature/umbrella && git pull --ff-only && git merge feature/billing && git push")
        XCTAssertEqual(cards[1].buttons, [.copy, .merged])
        XCTAssertEqual(cards[2].line, "Not in main yet. Watchman could not see this merge. Settle it on your word?")
        XCTAssertEqual(cards[2].buttons, [.settleAnyway, .checkAgain])
        XCTAssertEqual(cards[3].buttons, [.openPR, .merged], "a PR card has no Settle anyway")
        XCTAssertTrue(cards[4].checking)
        XCTAssertEqual(cards[4].buttons, [])
        XCTAssertEqual(cards[5].buttons, [.merged])
        XCTAssertEqual(cards[5].line, "Billing is approved. Merging it into main is yours.", "-1 names no PR")

        // A refusal brings the buttons back with the tower's words.
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(.merged(requestID: "m1", item: 3, anyway: true))
        XCTAssertEqual(WatchmanMergeRow.rows(feed, taps: client.taps)[2].buttons, [])
        client.receive(rows: outbox.rows(failing: ["m1": (.invalidParams, "Item 3 is settled already")]))
        let refused = WatchmanMergeRow.rows(feed, taps: client.taps)[2]
        XCTAssertEqual(refused.buttons, [.settleAnyway, .checkAgain])
        XCTAssertEqual(refused.failure, "Item 3 is settled already")
    }

    /// A "Settle anyway" git holds up says why, as on the Mac, with nothing to press; a check on the same card reads
    /// Checking….
    func testHeldSettleSaysWhy() {
        let at = "2026-12-12T13:00:00Z"
        let cards = WatchmanMergeRow.rows(Fixture.record([
            Fixture.merge(1, at: at, pr: 0, notLanded: at, ask: "settle", settleHeld: true),
            Fixture.merge(2, at: at, pr: 0, notLanded: at, ask: "check", settleHeld: true),
            Fixture.merge(3, at: at, pr: 0, notLanded: at, settleHeld: true)
        ]), taps: [])
        XCTAssertEqual(cards.map(\.waiting), [
            "Not settled yet: Watchman could not read the umbrella task's repository. It keeps trying.",
            WatchmanMergeText.checking, nil
        ])
        XCTAssertEqual(cards.map(\.buttons), [[], [], [.settleAnyway, .checkAgain]])
    }

    /// The owner wrote after the review: the card says that is why the merge is theirs, as on the Mac, with today's buttons.
    func testCardSaysTheOwnerWrote() {
        let at = "2026-12-12T13:00:00Z"
        let url = "https://github.com/acme/app/pull/12"
        let umbrella = "feature/quiet-start"
        let cards = WatchmanMergeRow.rows(Fixture.record([
            Fixture.merge(1, at: at, pr: 12, prURL: url, reason: "owner_wrote"),
            Fixture.merge(2, at: at, pr: 0, base: umbrella, branch: "task/inbox-cleanup", title: "Inbox cleanup", reason: "owner_wrote"),
            Fixture.merge(3, at: at, pr: 12, hasCI: false, prURL: url, reason: "owner_wrote"),
            Fixture.merge(4, at: at, pr: 0, hasCI: false, reason: "owner_wrote")
        ]), taps: [])
        XCTAssertEqual(cards.map(\.line), [
            "PR #12 is approved and green. You wrote after the review, so merging into main is yours.",
            "Task Inbox cleanup is approved. You wrote after the review, so merging it into feature/quiet-start is yours:",
            "PR #12 is approved (this repo has no CI). You wrote after the review, so merging into main is yours.",
            "Task Billing is approved (this repo has no CI). You wrote after the review, so merging it into main is yours:"
        ])
        XCTAssertEqual(cards.map(\.buttons), [[.openPR, .merged], [.copy, .merged], [.openPR, .merged], [.copy, .merged]])
        XCTAssertEqual(
            cards[1].command, "git switch feature/quiet-start && git pull --ff-only && git merge task/inbox-cleanup && git push")
    }

    /// No reason (an older tower), or one this app does not know: today's text. "Not in … yet" and "Checking…" never
    /// name it.
    func testCardKeepsItsTextWithoutAKnownReason() {
        let at = "2026-12-12T13:00:00Z"
        for reason in [nil, "", "later_reason"] {
            let cards = WatchmanMergeRow.rows(
                Fixture.record([Fixture.merge(1, at: at, pr: 42, reason: reason), Fixture.merge(2, at: at, pr: 0, reason: reason)]),
                taps: [])
            XCTAssertEqual(cards.map(\.line), [Self.prLine, "Task Billing is approved. Merging it into main is yours:"])
        }
        let cards = WatchmanMergeRow.rows(Fixture.record([
            Fixture.merge(1, at: at, pr: 0, notLanded: at, reason: "owner_wrote"),
            Fixture.merge(2, at: at, pr: 42, ask: "check", reason: "owner_wrote")
        ]), taps: [])
        XCTAssertEqual(cards[0].line, "Not in main yet. Watchman could not see this merge. Settle it on your word?")
        XCTAssertEqual(cards[0].buttons, [.settleAnyway, .checkAgain])
        XCTAssertEqual(cards[1].waiting, WatchmanMergeText.checking)
        XCTAssertEqual(cards[1].buttons, [])
    }

    /// Open PR needs the PR's page: a card without one (an older tower, a link gh did not give) hides it.
    func testOpenPRNeedsTheURL() {
        let feed = Fixture.record([
            Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42),
            Fixture.merge(2, at: "2026-12-12T13:01:00Z", pr: 43, prURL: "javascript:alert(1)")
        ])
        let cards = WatchmanMergeRow.rows(feed, taps: [])
        XCTAssertEqual(cards.map(\.buttons), [[.merged], [.merged]])
        XCTAssertEqual(cards.map(\.prURL), [nil, nil])
    }

    /// The copied command quotes a ref the shell would read: a plain one stays bare.
    func testMergeCommandQuotesRefs() {
        let feed = Fixture.record([Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 0, base: "feature/umb;echo hi", branch: "it's$(x)")])
        XCTAssertEqual(
            WatchmanMergeRow.rows(feed, taps: []).first?.command,
            #"git switch 'feature/umb;echo hi' && git pull --ff-only && git merge 'it'\''s$(x)' && git push"#)
        XCTAssertEqual(WatchmanMergeText.shellWord("feature/billing-2"), "feature/billing-2")
        XCTAssertEqual(WatchmanMergeText.shellWord(""), "''")
    }

    /// A tap the tower took after its 10 minutes changed nothing: the card stays, with the words to tap again.
    func testExpiredTapKeepsCard() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(.merged(requestID: "m2", item: 1, anyway: false))
        client.receive(rows: outbox.rows(failing: ["m2": (.expired, nil)]))
        let feed = Fixture.record([Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42, prURL: "https://github.com/acme/app/pull/42")])
        let card = try XCTUnwrap(WatchmanMergeRow.rows(feed, taps: client.taps).first)
        XCTAssertEqual(card.failure, "Too old — nothing changed. Tap again.")
        XCTAssertEqual(card.buttons, [.openPR, .merged])
        XCTAssertEqual(client.taps.first?.expired, true)
        // A new tap on the item gives the failed one way.
        await client.tap(.merged(requestID: "m3", item: 1, anyway: false))
        XCTAssertEqual(client.taps.map(\.id), ["m3"])
        XCTAssertEqual(outbox.dismissed, ["m2"])
    }

    /// A record that does not decode keeps the last one; a deleted record clears the cards.
    func testGarbledRecordKeepsTheLast() {
        let last = Fixture.record([Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42)])
        XCTAssertEqual(WatchmanFeedSource.next(Data("garbage".utf8), last), last)
        XCTAssertNil(WatchmanFeedSource.next(nil, last), "a deleted record clears")
    }

    /// An older Mac's console record (`orchestrator_chat`) or console tap rows read as nothing here.
    func testOldConsoleRowsAreNotTaps() {
        let undo = ActionRequestPayload(
            id: "u1", kind: .watchmanAct, entityID: nil,
            params: ["command": .string("orchestrator.undo"),
                     "params": .object(["request_id": .string("u1"), "workbench_id": .integer(7), "action_id": .integer(4)])],
            createdAt: Fixture.now, deviceID: "phone")
        let client = WatchmanChatClient(link: FakeWatchmanOutbox().link)
        client.receive(rows: [PendingAction(
            id: "u1", action: undo, entityRecordName: nil, createdAt: Fixture.now, state: .failed, errorMessage: "x",
            reason: nil, result: nil, echoStatus: nil, actionSeq: nil, epoch: nil, delivery: nil, undeliveredReason: nil)])
        XCTAssertEqual(client.taps, [])
    }
}
