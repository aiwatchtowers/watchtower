import Foundation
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
        XCTAssertEqual(group.rows.map(\.title), ["Colleague B in #release", "Colleague C in #release"])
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
