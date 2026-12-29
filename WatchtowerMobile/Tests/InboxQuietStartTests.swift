import Foundation
import SwiftUI
import WatchtowerInterface
import XCTest
@testable import WatchtowerMobile

/// The quiet start on the phone (quiet start spec §1.4, §1.5, §1.8; mockup screens 8 and 13): "Folded by your
/// rules" last and closed under All, the line about the one-time clearing on top of the Inbox with this phone's own
/// Close, kept per hub, and the setup line below what waits while the Inbox is not set up.
@MainActor
final class InboxQuietStartTests: XCTestCase {
    typealias Seed = DemoSeed.Inbox

    /// A fixed afternoon, so Today and Earlier never depend on when the test runs.
    private let now: Date = {
        var parts = DateComponents(year: 2026, month: 11, day: 28, hour: 15)
        parts.timeZone = .current
        return Calendar.current.date(from: parts) ?? Date(timeIntervalSince1970: 1_795_000_000)
    }()

    private func list(_ feed: Feed, _ filter: InboxListFilter = .all, foldedOpen: Bool = false) -> InboxPhoneList {
        InboxPhoneList(
            feed: feed, filter: filter, hidden: InboxHiddenRows(), now: now, expanding: [], earlierFolded: true, olderOpen: false,
            foldedOpen: foldedOpen
        )
    }

    /// The demo feed (Waiting for you, Today), one card from three days ago (Earlier), and the folded card of
    /// `foldedFeed`, in an Inbox that is set up.
    private func feedWithFolded(total: Int = 252, sent: Int = 2) throws -> Feed {
        var feed = Seed.feed(now: now)
        feed.cards.append(Seed.card(
            "o950", Seed.rootID, .artifact, "Quarterly planning notes", source: "Planning notes", at: now.addingTimeInterval(-3 * 86_400)
        ))
        let folded = Seed.foldedFeed(now: now, total: total, sent: sent)
        feed.cards.append(try XCTUnwrap(folded.cards.first { $0.id == Seed.foldedCard }))
        feed.setup = folded.setup
        feed.folded = folded.folded
        return feed
    }

    private func center(_ defaults: UserDefaults, hub: String) -> InboxCenter {
        InboxCenter(
            transport: HubTransport(records: { InboxRecords() }, enqueue: { _ in throw CancellationError() }),
            freshStartClosed: InboxFreshStartClosed(defaults: defaults, hubID: hub)
        )
    }

    private func rows(_ section: InboxPhoneList.Section) -> [InboxPhoneRow] {
        section.items.compactMap { if case let .row(row) = $0 { row } else { nil } }
    }

    // MARK: - Folded by your rules

    func testFoldedGroupIsLastAndClosed() throws {
        let feed = try feedWithFolded()
        let closed = list(feed)
        XCTAssertEqual(closed.sections.map(\.title), ["Waiting for you", "Today", "Earlier"], "the folded card is in no group")
        XCTAssertEqual(closed.parts.map(\.id), ["section-Waiting for you", "section-Today", "section-Earlier", "folded"])
        let group = try XCTUnwrap(closed.folded)
        XCTAssertFalse(group.isOpen, "closed until opened")
        XCTAssertEqual(group.label, "▸ Folded by your rules · 252")
        XCTAssertEqual(group.count, 252)
        XCTAssertEqual(group.rows, [], "no row while closed")
        XCTAssertNil(group.moreLine, "the Mac's rest is named only once the group is open")
        XCTAssertFalse(closed.sections.flatMap(rows).contains { $0.entry.cardID == Seed.foldedCard }, "nor a row of any group")

        // Under All only.
        for filter in [InboxListFilter.needsApproval, .waitingForMe, .folder(Seed.releaseID)] {
            XCTAssertNil(list(feed, filter, foldedOpen: true).folded, "\(filter)")
        }
        // Never while the Inbox is not set up, and nothing from a Mac that folds nothing.
        var new = feed
        new.setup = Seed.setup("new")
        XCTAssertNil(list(new, foldedOpen: true).folded)
        XCTAssertNil(list(Seed.feed(now: now), foldedOpen: true).folded)
    }

    func testOpenFoldedRowsShowTheirRuleAndActOnTheirMessage() throws {
        let feed = try feedWithFolded()
        let open = list(feed, foldedOpen: true)
        let group = try XCTUnwrap(open.folded)
        XCTAssertTrue(group.isOpen)
        XCTAssertEqual(group.label, "▾ Folded by your rules · 252")
        XCTAssertEqual(open.parts.last?.id, "folded", "still last")
        XCTAssertEqual(group.rows.map(\.title), [
            "Done, the notes are in the release thread.", "Reacted to your release summary"
        ], "the message, as Go titles the item")
        // The title, then the rule's label as the second line: no step, no status between them.
        XCTAssertEqual(group.rows.map(\.detail), ["Thread replies in #release", "Reactions in #release"])
        XCTAssertEqual(group.rows.map(\.metaItems), [[], []])
        XCTAssertEqual(group.rows.map(\.icon), [.session(tone: .secondary, isRing: true), .session(tone: .secondary, isRing: true)],
                       "drawn read: it waits for nothing")
        XCTAssertFalse(open.toneUses.contains { $0.element.contains(Seed.foldedCard) && $0.tone == .waitingForYou }, "never orange")

        // It opens its message, like a thread row, and keeps the row's own swipes and menu.
        let row = try XCTUnwrap(group.rows.first)
        XCTAssertEqual(row.route, .row(cardID: Seed.foldedCard, row: "inbox_item:800"))
        let models = InboxListView.models(for: open, feed: feed, grants: .all, now: now, hidden: InboxHiddenRows())
        let card = try XCTUnwrap(models[Seed.foldedCard], "the folded card's model is built for its rows")
        XCTAssertEqual(InboxSwipeActions.leading(row.entry, card: card), [.reply])
        XCTAssertEqual(InboxSwipeActions.trailing(row.entry, card: card), [.snooze])
        XCTAssertEqual(InboxSwipeActions.title(.snooze), "Later")
        XCTAssertEqual(InboxSwipeActions.pressRows(row.entry, card: card), ["inbox_item:800"])
        guard case let .send(build)? = InboxSwipeActions.press(.snooze, row.entry, card: card, now: now) else {
            return XCTFail("Later snoozes the folded message")
        }
        let request = build("r1")
        XCTAssertEqual(request.target, Seed.foldedCard)
        XCTAssertEqual(request.params.refID, 800)
        XCTAssertEqual(request.params.refVerb, .snooze)
    }

    /// The row's detail: Go's folded card has no list row for it, so who and the text come from its typed item
    /// ("who · where" and the message), and Reply…, Done and Snooze act on that message.
    func testAFoldedRowOpensItsMessage() async throws {
        let hub = FakeInboxHub(feed: Seed.foldedFeed(now: now, total: 3, sent: 3))
        let center = try await startedInboxCenter(hub)
        let card = try XCTUnwrap(center.card(Seed.foldedCard))
        XCTAssertTrue(card.refFacts.allSatisfy { $0.title.isEmpty && $0.subtitle.isEmpty }, "as Go sends them: no words in the facts")
        guard case let .document(document) = ArtifactDocument.decode(card.blocks) else { return XCTFail("the note reads") }
        XCTAssertTrue(card.refFacts.allSatisfy { InboxRowDetailModel.row($0, in: document) == nil }, "the note lists no row")

        func open(_ id: Int64) throws -> (card: InboxCardModel, row: InboxRefRowModel, detail: InboxRowDetailModel) {
            try XCTUnwrap(InboxRowDetailView.found(
                center: center, cardID: Seed.foldedCard, rowKey: "inbox_item:\(id)", grants: .all, now: now
            ))
        }
        let first = try open(800)
        XCTAssertEqual(first.detail.who, "Colleague B · #release")
        XCTAssertEqual(first.detail.initials, "CB")
        XCTAssertEqual(first.detail.text, "Done, the notes are in the release thread.")
        XCTAssertEqual(first.detail.openTitle, "Open in Slack ↗")
        XCTAssertNil(first.detail.badge)
        XCTAssertEqual(try open(801).detail.who, "Colleague C · #release", "each row its own item")
        XCTAssertEqual(try open(801).detail.text, "Reacted to your release summary")

        // The bar's three verbs, each on its own row: a press makes its row busy.
        XCTAssertTrue(first.row.canReply)
        XCTAssertTrue(first.row.menu.contains(.resolve))
        XCTAssertTrue(first.row.menu.contains(.snooze))
        let actions = InboxRefRowActions(center: center, card: first.card, now: now, onReply: { _ in }, openURL: { _ in })
        actions.press(.resolve, first.row)
        try await pollBounded({ hub.requests.count == 1 }, "Done went out")
        actions.press(.snooze, try open(801).row, snooze: .day)
        try await pollBounded({ hub.requests.count == 2 }, "Snooze went out")
        let reply = Task { [row = try open(802).row] in
            await InboxReplySheet.send("Thanks, noted.", center: center, cardID: Seed.foldedCard, row: row)
        }
        try await pollBounded({ hub.requests.count == 3 }, "Reply went out")
        reply.cancel()
        let sent = hub.requests
        XCTAssertEqual(sent.map(\.target), Array(repeating: Seed.foldedCard, count: 3))
        XCTAssertEqual(sent.map(\.params.refKind), [.inboxItem, .inboxItem, .inboxItem])
        XCTAssertEqual(sent.map(\.params.refID), [800, 801, 802])
        XCTAssertEqual(sent.map(\.verb), [.ref, .ref, .replyPropose])
        XCTAssertEqual(sent.map(\.params.refVerb), [.resolve, .snooze, nil])
        XCTAssertEqual(sent[1].params.until, InboxSnooze.day.until(from: now))
        XCTAssertEqual(sent[2].params.text, "Thanks, noted.")
    }

    /// The folded card exactly as Go builds it (`internal/inboxfeed/testdata/inbox_feed_cases.json`, read through
    /// `#filePath` as `InboxBriefHistoryTests` reads its record): its row opens with a name and its text.
    func testGosOwnFoldedCardOpens() throws {
        let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let data = try Data(contentsOf: repo.appendingPathComponent("internal/inboxfeed/testdata/inbox_feed_cases.json"))
        let cases = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [[String: Any]])
        let cards = cases.compactMap { ($0["expect"] as? [String: Any])?["cards"] as? [[String: Any]] }.joined()
        let raw = try XCTUnwrap(cards.first { $0["id"] as? String == Seed.foldedCard }, "a case with folded items")
        let card = try JSONDecoder().decode(InboxCard.self, from: JSONSerialization.data(withJSONObject: raw))
        let item = try XCTUnwrap(card.legacy?.items.first)
        let center = InboxCenter.detached()
        center.showForTour(feed: Feed(v: 1, builtAt: "", folders: [], cards: [card]))
        let found = try XCTUnwrap(InboxRowDetailView.found(
            center: center, cardID: card.id, rowKey: "inbox_item:\(item.id)", grants: .all, now: now
        ))
        XCTAssertFalse(found.detail.who.isEmpty)
        XCTAssertEqual(found.detail.who, item.subtitle)
        XCTAssertFalse(found.detail.text.isEmpty)
        XCTAssertEqual(found.detail.text, item.title)
    }

    func testMoreFoldedOnTheMacLine() throws {
        // 450 folded, the newest 200 sent: the open group ends with the Mac's rest.
        let feed = try feedWithFolded(total: 450, sent: 200)
        let open = try XCTUnwrap(list(feed, foldedOpen: true).folded)
        XCTAssertEqual(open.label, "▾ Folded by your rules · 450")
        XCTAssertEqual(open.rows.count, 200)
        XCTAssertEqual(open.moreLine, "250 more on your Mac")
        XCTAssertNil(try XCTUnwrap(list(feed).folded).moreLine, "closed, the line is not drawn")
        // Every folded item is here: no line.
        let whole = try XCTUnwrap(list(try feedWithFolded(total: 2, sent: 2), foldedOpen: true).folded)
        XCTAssertEqual(whole.label, "▾ Folded by your rules · 2")
        XCTAssertNil(whole.moreLine)
        XCTAssertEqual(InboxPhoneText.moreOnYourMac(1), "1 more on your Mac")
    }

    func testFoldedGroupClosesWhenItLeavesTheFeed() throws {
        let center = InboxCenter.detached()
        let feed = try feedWithFolded()
        center.showForTour(feed: feed)
        XCTAssertFalse(center.listFoldedOpen, "closed at launch")
        center.listFoldedOpen = true
        center.showForTour(feed: feed)
        XCTAssertTrue(center.listFoldedOpen, "a feed that still has the group keeps it open")

        center.showForTour(feed: Seed.feed(now: now))
        XCTAssertFalse(center.listFoldedOpen, "the group left: closed")
        center.showForTour(feed: feed)
        XCTAssertFalse(center.listFoldedOpen, "and it does not reopen by itself when the group comes back")

        // A hub switch closes it with the Older fold.
        center.listFoldedOpen = true
        center.listOlderOpen = true
        center.listFilter = .waitingForMe
        center.resetList()
        XCTAssertFalse(center.listFoldedOpen)
        XCTAssertFalse(center.listOlderOpen)
        XCTAssertEqual(center.listFilter, .all)
    }

    func testFoldedGroupStaysOpenOverAFilterChange() throws {
        let center = InboxCenter.detached()
        let feed = try feedWithFolded()
        center.showForTour(feed: feed)
        center.listFoldedOpen = true
        // A publish under a filter that never draws the group: All still has it.
        for filter in [InboxListFilter.needsApproval, .waitingForMe, .folder(Seed.releaseID)] {
            center.listFilter = filter
            center.showForTour(feed: feed)
            XCTAssertTrue(center.listFoldedOpen, "\(filter)")
        }
        // All itself lost it, whatever the filter: closed.
        center.showForTour(feed: Seed.feed(now: now))
        XCTAssertFalse(center.listFoldedOpen)
        // The Older fold keeps its own rule: another filter's feed closes it.
        center.listFilter = .all
        center.showForTour(feed: Seed.olderFoldFeed(now: now))
        center.listOlderOpen = true
        center.listFilter = .waitingForMe
        center.showForTour(feed: Seed.olderFoldFeed(now: now))
        XCTAssertFalse(center.listOlderOpen)
    }

    /// The drawn list: All, Needs approval and All again leave the group open.
    func testTheDrawnFoldedGroupStaysOpenOverAFilterChange() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let center = InboxCenter.detached()
        center.showForTour(feed: try feedWithFolded(total: 450))
        center.listFoldedOpen = true
        let root = try await WorkbenchHostedDemo.root(self)
        let host = HostedStack(FilteredList(center: center, now: now), env: root.env, linking: root.linking)
        defer { host.close() }
        func shows(_ text: String) -> Bool {
            host.pump { HostedStack.accessibilityLabels(in: host.window).contains { $0.contains(text) } }
        }
        XCTAssertTrue(shows("448 more on your Mac"), "open under All")
        center.listFilter = .needsApproval
        XCTAssertTrue(host.pump {
            !HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("Folded by your rules") }
        }, "no group under Needs approval")
        XCTAssertTrue(center.listFoldedOpen)
        center.listFilter = .all
        XCTAssertTrue(shows("448 more on your Mac"), "still open back under All")
        XCTAssertTrue(center.listFoldedOpen)
    }

    /// The root's list under the center's own filter, as `InboxRootScreen` draws it.
    private struct FilteredList: View {
        let center: InboxCenter
        let now: Date

        var body: some View {
            if let feed = center.feed {
                InboxRootList(
                    center: center, feed: feed, inputs: InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: now),
                    filter: center.listFilter
                )
            }
        }
    }

    /// Every folded row answered here: All has no group left, so it is closed.
    func testFoldedGroupClosesOnceItsLastRowIsAnswered() async throws {
        let hub = FakeInboxHub(feed: Seed.foldedFeed(now: now, total: 1, sent: 1))
        let center = try await startedInboxCenter(hub)
        center.listFoldedOpen = true
        let model = InboxCardModel(
            card: try XCTUnwrap(center.card(Seed.foldedCard)), platform: .phone, grants: .all, blocksReadable: true, now: now
        )
        let row = try XCTUnwrap(model.refRows.first)
        let press = Task { await center.press { row.request(.resolve, cardID: Seed.foldedCard, requestID: $0) } }
        try await pollBounded({ hub.requests.count == 1 }, "Done went out")
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        await press.value
        XCTAssertTrue(center.hidden.isHidden(row.key))
        XCTAssertFalse(center.listFoldedOpen)
    }

    func testFoldedAddsNothingToAnyCount() throws {
        var plain = Seed.feed(now: now)
        plain.cards.append(Seed.card(
            "o950", Seed.rootID, .artifact, "Quarterly planning notes", source: "Planning notes", at: now.addingTimeInterval(-3 * 86_400)
        ))
        let folded = try feedWithFolded(total: 450, sent: 200)
        let hidden = InboxHiddenRows()

        XCTAssertEqual(InboxRootModel(feed: folded, platform: .phone).newBadge, InboxRootModel(feed: plain, platform: .phone).newBadge)
        XCTAssertEqual(InboxRootModel(feed: folded, platform: .phone).newBadge, 7, "the demo's seven, as before")
        XCTAssertEqual(
            InboxFilterMenu(feed: folded, hidden: hidden, now: now).items, InboxFilterMenu(feed: plain, hidden: hidden, now: now).items,
            "the filter menu's numbers"
        )
        let (with, without) = (InboxCenter.detached(), InboxCenter.detached())
        with.showForTour(feed: folded)
        without.showForTour(feed: plain)
        XCTAssertEqual(with.badge(capability: "on"), without.badge(capability: "on"), "the tab badge")
        for open in [false, true] {
            let list = list(folded, foldedOpen: open)
            XCTAssertEqual(list.sections, self.list(plain).sections, "the groups and their counts, open \(open)")
            XCTAssertNil(list.waitingMoreLine)
        }
    }

    // MARK: - The setup line

    func testSetupLineOnlyWhileNew() throws {
        // Mockup screen 8: the approval and the waiting message above it.
        let screen = list(Seed.notSetUpFeed(now: now))
        XCTAssertTrue(screen.showsSetupLine)
        XCTAssertEqual(screen.parts.map(\.id), ["section-Waiting for you", "setup-line"])
        XCTAssertEqual(screen.sections.first.map { rows($0).map(\.id) }, ["a111", "\(Seed.waitingForMe)#inbox_item:311"])
        XCTAssertEqual(screen.sections.first?.count, 2, "what waits is still counted")

        // Below what waits, before Today.
        var feed = Seed.feed(now: now)
        feed.setup = Seed.setup("new")
        XCTAssertEqual(list(feed).parts.map(\.id), ["section-Waiting for you", "setup-line", "section-Today"])
        // At the top when nothing waits.
        var quiet = feed
        quiet.cards = feed.cards.filter { $0.id == Seed.brief }
        XCTAssertEqual(list(quiet).parts.map(\.id), ["setup-line", "section-Today"])
        // Under All only.
        XCTAssertFalse(list(feed, .waitingForMe).showsSetupLine)
        XCTAssertFalse(list(feed, .needsApproval).parts.contains(.setupLine))

        // Gone once the Inbox is set up or skipped, and never from a Mac that sends no setup.
        for state in ["rules", "skipped"] {
            feed.setup = Seed.setup(state)
            XCTAssertFalse(list(feed).showsSetupLine, state)
            XCTAssertEqual(list(feed).parts.map(\.id), ["section-Waiting for you", "section-Today"], state)
        }
        feed.setup = nil
        XCTAssertFalse(list(feed).showsSetupLine, "an older Mac")
        XCTAssertEqual(InboxPhoneText.setupTitle, "Set up the Inbox on your Mac")
        XCTAssertEqual(InboxPhoneText.setupText, "Tell it what matters to you, and it shows here too.")
    }

    // MARK: - The line about the clearing

    func testClearingLineWhenAlreadySetUp() throws {
        let defaults = try makeDefaults()
        let at = Seed.freshStartAt
        let coming = "Watchtower will clear the old Inbox once, with its folders. Your words and rules stay. "
            + "A folder you make before that is deleted too."
        func line(_ setup: FeedSetup, _ center: InboxCenter, state: InboxTabState = .ready) -> InboxFreshStartNotice? {
            InboxQuietStart(state: state, setup: setup, closedAt: center.freshStartClosedAt).clearing
        }
        let phone = center(defaults, hub: "hub-a")
        XCTAssertEqual(phone.freshStartClosedAt, 0)

        // Before the clearing: that it will come, with no Close.
        let pending = try XCTUnwrap(line(Seed.setup("rules", freshStart: "pending"), phone))
        XCTAssertEqual(pending, InboxFreshStartNotice(title: nil, text: coming, failure: nil, closes: nil))
        // After a failed try: the reason, and when the next try comes.
        let failed = try XCTUnwrap(line(Seed.setup("rules", freshStart: "pending", error: "the disk is full."), phone))
        XCTAssertEqual(failed.text, coming)
        XCTAssertEqual(failed.failure, "It did not work last time: the disk is full. It tries again when Watchtower starts.")
        XCTAssertNil(failed.closes)
        // After it: the "starts fresh" line, with Close.
        let done = Seed.setup("rules", freshStart: "done", at: at)
        let fresh = try XCTUnwrap(line(done, phone))
        XCTAssertEqual(fresh.title, "The Inbox starts fresh in this version")
        XCTAssertEqual(fresh.text, "Everything that was in it is deleted, including folders. Your targets, workbenches, "
            + "automations, rules, chats and synced messages are where they were.")
        XCTAssertEqual(fresh.closes, at)
        // In every setup state, also while the Mac is away; nothing where no clearing is told.
        for state in ["new", "rules", "skipped"] {
            XCTAssertNotNil(line(Seed.setup(state, freshStart: "pending"), phone), state)
            XCTAssertNotNil(line(Seed.setup(state, freshStart: "done", at: at), phone, state: .macAway(hub: "Acme Mac", asOf: now)), state)
        }
        XCTAssertNil(line(Seed.setup("rules"), phone))

        // Close: gone at once, and it stays closed after a restart (a new center over the same defaults).
        phone.closeFreshStart(try XCTUnwrap(fresh.closes))
        XCTAssertEqual(phone.freshStartClosedAt, at)
        XCTAssertNil(line(done, phone))
        let relaunched = center(defaults, hub: "hub-a")
        XCTAssertEqual(relaunched.freshStartClosedAt, at)
        XCTAssertNil(line(done, relaunched), "closed stays closed")
        // A later clearing (a restored backup) shows it again.
        let later = try XCTUnwrap(line(Seed.setup("rules", freshStart: "done", at: at + 86_400), relaunched))
        XCTAssertEqual(later.closes, at + 86_400)
        // Another linked hub keeps its own.
        let other = center(defaults, hub: "hub-b")
        XCTAssertEqual(other.freshStartClosedAt, 0)
        XCTAssertNotNil(line(done, other), "closing it for one hub leaves the other's")
        other.closeFreshStart(at + 1)
        XCTAssertEqual(center(defaults, hub: "hub-a").freshStartClosedAt, at)

        // A removed link forgets it with the hub's other choices.
        DeviceSettings.removeChoices(of: "hub-a", defaults: defaults)
        XCTAssertEqual(center(defaults, hub: "hub-a").freshStartClosedAt, 0)
        XCTAssertEqual(center(defaults, hub: "hub-b").freshStartClosedAt, at + 1)

        // A center over nothing (the tour's) closes it for its own life.
        let detached = InboxCenter.detached()
        detached.closeFreshStart(at)
        XCTAssertNil(line(done, detached))
    }

    func testBothLinesInTheEmptyState() throws {
        // A new user's Inbox: nothing in it, the clearing still to come.
        let root = Seed.folder(Seed.rootID, .root, "Inbox", parent: nil, position: 0, count: 0)
        let setup = Seed.setup("new", freshStart: "pending")
        let feed = Feed(v: 1, builtAt: "", folders: [root], cards: [], setup: setup)
        let state = InboxTabState.resolve(capability: "on", fetched: true, feed: feed, hubName: "Acme Mac", macAway: nil)
        XCTAssertEqual(state, .empty(hub: "Acme Mac"))
        let empty = InboxQuietStart(state: state, setup: feed.setup, closedAt: 0)
        XCTAssertNotNil(empty.clearing)
        XCTAssertTrue(empty.showsSetupLine)

        // Set up and empty: only the clearing's line.
        let done = Seed.setup("rules", freshStart: "done", at: Seed.freshStartAt)
        let after = InboxQuietStart(state: state, setup: done, closedAt: 0)
        XCTAssertEqual(after.clearing?.closes, Seed.freshStartAt)
        XCTAssertFalse(after.showsSetupLine)
        let closed = InboxQuietStart(state: state, setup: done, closedAt: Seed.freshStartAt)
        XCTAssertNil(closed.clearing, "closed: the empty Inbox draws no line")
        XCTAssertFalse(closed.showsSetupLine)

        // With cards the list draws the setup line (below what waits), so the root draws only the clearing's.
        let ready = InboxQuietStart(state: .ready, setup: setup, closedAt: 0)
        XCTAssertNotNil(ready.clearing)
        XCTAssertFalse(ready.showsSetupLine)
        // The Mac asleep over an empty Inbox draws the list, whose All carries the setup line.
        XCTAssertTrue(list(feed).showsSetupLine)
        XCTAssertEqual(list(feed).parts, [.setupLine])

        // No Inbox drawn, no line; and an older Mac, which sends no setup, draws neither anywhere.
        for state in [InboxTabState.loading(hub: "Acme Mac"), .tooOld(hub: "Acme Mac"), .policyOff] {
            let none = InboxQuietStart(state: state, setup: setup, closedAt: 0)
            XCTAssertNil(none.clearing, "\(state)")
            XCTAssertFalse(none.showsSetupLine, "\(state)")
        }
        for state in [InboxTabState.ready, .empty(hub: "Acme Mac"), .macAway(hub: "Acme Mac", asOf: now)] {
            let older = InboxQuietStart(state: state, setup: nil, closedAt: 0)
            XCTAssertNil(older.clearing, "\(state)")
            XCTAssertFalse(older.showsSetupLine, "\(state)")
        }
    }

    /// The hub's records carry the feed's own fields on the root (`DemoSeed.Inbox.records`), and the phone's feed
    /// reads them back: the tour's quiet start frames are what a hub would publish.
    func testTheDemoRecordsCarrySetupAndFolded() throws {
        let feed = Seed.foldedFeed(now: now, total: 450, sent: 3)
        let records = try Seed.records(of: feed, now: now)
        let payloads = { (kind: String) in records.filter { $0.kind == kind }.map(\.payload) }
        let read = try HubTransport.assemble(InboxRecords(folders: payloads("inbox_folder"), cards: payloads("inbox_card")))
        XCTAssertEqual(read.setup, feed.setup)
        XCTAssertEqual(read.folded, 450)
        let group = try XCTUnwrap(list(read, foldedOpen: true).folded)
        XCTAssertEqual(group.rows.count, 3)
        XCTAssertEqual(group.moreLine, "447 more on your Mac")
    }
}
