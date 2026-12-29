import Foundation
import WatchtowerInterface
import XCTest

/// "Folded by your rules" (quiet start spec §1.4, INBOX-10): the items the
/// owner's rules fold, apart from the three groups, under All only.
final class InboxFoldedGroupTests: XCTestCase {
    private typealias Fix = InboxFixtures

    private static let approvals = Fix.folder(2, kind: .approvals)

    private func model(
        _ feed: Feed, filter: InboxListFilter = .all, platform: Platform = .mac, hidden: InboxHiddenRows = InboxHiddenRows()
    ) throws -> InboxListModel {
        InboxListModel(
            feed: feed, filter: filter, platform: platform, hidden: hidden,
            now: try Fix.date("2026-11-16T12:00:00Z"), timeZone: try Fix.zone("UTC")
        )
    }

    private func setup(_ state: String) -> FeedSetup {
        FeedSetup(state: state, freshStart: "none", freshStartAt: 0, freshStartError: "", waiting: 1)
    }

    /// One waiting thread, a card of today, and `rows` folded rows of `total`.
    private func feed(rows: Int = 2, total: Int = 2, state: String? = "rules") throws -> Feed {
        var feed = Fix.feed(folders: [Fix.root, Self.approvals, Fix.folder(10, position: 1)], cards: [
            try Fix.artifact("o1", waiting: 1, group: .waiting, refs: [Fix.ref(.inboxItem, 900)]),
            try Fix.artifact("t1", group: .today),
            try Fix.folded(rows)
        ])
        feed.folded = total
        feed.setup = state.map(setup)
        return feed
    }

    func testFoldedGroupIsApartFromTheThreeGroups() throws {
        let list = try model(try feed())
        XCTAssertEqual(list.groups.map(\.group), [.waiting, .today], "never a card of Today or Earlier")
        let folded = try XCTUnwrap(list.folded)
        XCTAssertEqual(folded.count, 2)
        XCTAssertEqual(folded.more, 0)
        XCTAssertEqual(folded.label, "Folded by your rules · 2")
        XCTAssertEqual(folded.entries.map(\.id), ["legacy:folded#inbox_item:1", "legacy:folded#inbox_item:2"], "the feed's order")
    }

    /// The row: the message's title, then the label of the rule that folds
    /// it; read, with no step: it waits for nothing.
    func testFoldedRowWords() throws {
        let row = try XCTUnwrap(try model(try feed()).folded?.entries.first)
        XCTAssertEqual(row.title, "Colleague 1 in #release")
        XCTAssertEqual(row.detail, "Thread replies in #release")
        XCTAssertEqual(row.style, .session)
        XCTAssertEqual(row.dot, .read)
        XCTAssertNil(row.nextStep)
        XCTAssertNil(row.status)
        XCTAssertEqual(row.meta, "09:00")
        XCTAssertEqual(row.refKey, "inbox_item:1")
        XCTAssertFalse(row.canDecideInline)
        // Its presses act on that message, like any row's (spec §1.4).
        let request = try XCTUnwrap(row.refRequest(.resolve, requestID: "q1"))
        XCTAssertEqual(request.target, "legacy:folded")
        XCTAssertEqual(request.params.refID, 1)
    }

    func testFoldedCardNeverCountsAsWaiting() throws {
        let feed = try feed()
        let list = try model(feed)
        XCTAssertEqual(list.groups.first { $0.group == .waiting }?.count, 1)
        XCTAssertFalse(try model(feed, filter: .waitingForMe).groups.flatMap(\.entries).contains { $0.cardID == "legacy:folded" },
                       "by its kind it is Messages, which Waiting for me lists")
        XCTAssertEqual(InboxRootModel(feed: feed, platform: .phone).badge, 0, "the folders' own counts, untouched")
    }

    /// Under All only: the other filters draw neither the group nor its card.
    func testFoldedGroupUnderAllOnly() throws {
        let feed = try feed()
        for filter in [InboxListFilter.needsApproval, .waitingForMe, .folder(10)] {
            let list = try model(feed, filter: filter)
            XCTAssertNil(list.folded, "\(filter)")
            XCTAssertFalse(list.groups.flatMap(\.entries).contains { $0.cardID == "legacy:folded" }, "\(filter)")
        }
    }

    /// Before the setup nothing is offered; a tower that sends no `setup`
    /// but folds still shows what it folds.
    func testNoFoldedGroupWhileNew() throws {
        XCTAssertNil(try model(try feed(state: "new")).folded)
        for state in ["rules", "skipped", nil] {
            XCTAssertNotNil(try model(try feed(state: state)).folded, state ?? "none")
        }
    }

    /// N and the rest come from `Feed.folded`, past the rows sent.
    func testCountsPastTheRowsSent() throws {
        let folded = try XCTUnwrap(try model(try feed(rows: 3, total: 450)).folded)
        XCTAssertEqual(folded.count, 450)
        XCTAssertEqual(folded.more, 447)
        XCTAssertEqual(folded.received, 3)
    }

    /// A row answered here leaves the group and its number at once; the rows
    /// still on the Mac are counted as before. A closed row is not drawn.
    func testHiddenRowLeavesTheGroup() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("inbox_item:1")
        let folded = try XCTUnwrap(try model(try feed(rows: 2, total: 5), platform: .phone, hidden: hidden).folded)
        XCTAssertEqual(folded.entries.map(\.refKey), ["inbox_item:2"])
        XCTAssertEqual(folded.count, 4)
        XCTAssertEqual(folded.more, 3)
        hidden.hideOnOK("inbox_item:2")
        XCTAssertNil(try model(try feed(), hidden: hidden).folded, "nothing left: no group")
    }

    func testNoFoldedGroupWithoutTheCard() throws {
        var feed = try feed()
        feed.cards.removeAll { $0.id == "legacy:folded" }
        feed.folded = nil
        XCTAssertNil(try model(feed).folded)
    }

    /// A build that does not know the group reads it as unknown: an ordinary
    /// Messages card of its day, waiting for nothing (P4g).
    func testOldClientDrawsFoldedCardAsMessages() throws {
        var feed = try feed()
        feed.cards = try feed.cards.map { card in
            guard card.id == "legacy:folded" else { return card }
            var card = card
            // Any name this build does not know: "folded" is that to an older one.
            card.group = .unknown("newer")
            card.refFacts = card.refFacts.map { var ref = $0; ref.waits = true; return ref }
            return card
        }
        let list = try model(feed)
        XCTAssertNil(list.folded)
        XCTAssertEqual(list.groups.first { $0.group == .waiting }?.count, 1, "it adds nothing to what waits")
        XCTAssertEqual(list.groups.first { $0.group == .today }?.entries.map(\.id), ["t1", "legacy:folded"])
    }

    /// An older tower sends neither field: the list is as before.
    func testFeedWithoutNewFieldsDecodes() throws {
        var feed = try feed()
        feed.cards.removeAll { $0.id == "legacy:folded" }
        feed.folded = nil
        feed.setup = nil
        let data = try JSONEncoder().encode(feed)
        let text = try XCTUnwrap(String(data: data, encoding: .utf8))
        XCTAssertFalse(text.contains("\"setup\"") || text.contains("\"folded\""))
        let decoded = try JSONDecoder().decode(Feed.self, from: data)
        XCTAssertNil(decoded.setup)
        XCTAssertNil(decoded.folded)
        let list = try model(decoded)
        XCTAssertEqual(list.groups.map(\.group), [.waiting, .today])
        XCTAssertNil(list.folded)
    }
}
