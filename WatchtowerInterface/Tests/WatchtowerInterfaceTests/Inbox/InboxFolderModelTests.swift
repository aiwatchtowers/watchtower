import WatchtowerInterface
import XCTest

final class InboxFolderModelTests: XCTestCase {
    private typealias Fix = InboxFixtures

    private func model(
        _ feed: Feed,
        folder: Int64 = 1,
        now: String = "2026-11-16T12:00:00Z",
        zone: String = "UTC",
        hidden: InboxHiddenRows = InboxHiddenRows(),
        platform: Platform = .phone
    ) throws -> InboxFolderModel {
        InboxFolderModel(
            feed: feed, folderID: folder, platform: platform, hidden: hidden,
            now: try Fix.date(now), timeZone: try Fix.zone(zone)
        )
    }

    /// The sections follow `Card.group` as Go set it, not the stamp: a card
    /// Go grouped `earlier` stays Earlier even with a stamp from today. The
    /// time drawn is still in the client's zone.
    func testSectionsReadCardGroup() throws {
        // 23:30 UTC on the 15th is the 16th 08:30 in Tokyo and the 15th 15:30 in Los Angeles.
        let cards = [
            try Fix.artifact("o1", stamp: "2026-11-15T23:30:00Z", group: .earlier),
            try Fix.artifact("o2", stamp: "2026-11-14T09:00:00Z", group: .today)
        ]
        let feed = Fix.feed(folders: [Fix.root], cards: cards)
        let now = "2026-11-16T09:00:00Z"
        let tokyo = try model(feed, now: now, zone: "Asia/Tokyo")
        XCTAssertEqual(tokyo.sections.map(\.title), ["Today", "Earlier"])
        XCTAssertEqual(tokyo.sections.map { $0.cards.map(\.id) }, [["o2"], ["o1"]])
        XCTAssertEqual(tokyo.cards.first?.stamp, "08:30")
        let losAngeles = try model(feed, now: now, zone: "America/Los_Angeles")
        XCTAssertEqual(losAngeles.sections.map { $0.cards.map(\.id) }, [["o2"], ["o1"]])
        XCTAssertEqual(losAngeles.cards.first?.sourceLine, "Waiting for me · Nov 15")
    }

    /// An unpinned artifact whose rows wait is in Waiting for you: the phone's
    /// old client heuristic (`waitsOnTheOwner`: pinned, approval, reminder)
    /// missed it.
    func testUnpinnedArtifactWithWaitingRowsIsWaiting() throws {
        let card = try Fix.artifact("o1", pinned: false, waiting: 2, group: .waiting, refs: [Fix.ref(.inboxItem, 1), Fix.ref(.inboxItem, 2)])
        let folder = try model(Fix.feed(folders: [Fix.root], cards: [card, try Fix.artifact("o2", pinned: true)]))
        XCTAssertEqual(folder.sections.map(\.title), ["Waiting for you", "Today"])
        XCTAssertEqual(folder.sections.map { $0.cards.map(\.id) }, [["o1"], ["o2"]])
    }

    /// A card from an older tower carries no group: it is grouped from its
    /// stamp in the client's zone, or Waiting for you while it waits.
    func testUnknownGroupFallsBackToTheStamp() throws {
        let blank = CardGroup(rawValue: "")
        let cards = [
            try Fix.artifact("o1", stamp: "2026-11-15T23:30:00Z", group: blank),
            try Fix.artifact("o2", stamp: "2026-11-14T09:00:00Z", waiting: 1, group: blank)
        ]
        let feed = Fix.feed(folders: [Fix.root], cards: cards)
        let now = "2026-11-16T09:00:00Z"
        XCTAssertEqual(try model(feed, now: now, zone: "Asia/Tokyo").sections.map(\.title), ["Waiting for you", "Today"])
        XCTAssertEqual(try model(feed, now: now, zone: "America/Los_Angeles").sections.map(\.title), ["Waiting for you", "Earlier"])
    }

    func testClosedRefRowsAreHidden() throws {
        let card = try Fix.artifact("o1", refs: [Fix.ref(.inboxItem, 1), Fix.ref(.inboxItem, 2, open: false), Fix.ref(.track, 3)])
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("track:3")
        let folder = try model(Fix.feed(folders: [Fix.root], cards: [card]), hidden: hidden)
        XCTAssertEqual(folder.cards.first?.refRows.map(\.key), ["inbox_item:1"])
    }

    func testOlderLineWhenMoreIsPositive() throws {
        let folder = try model(try Fix.golden())
        XCTAssertEqual(folder.olderLine, "42 older cards are on your Mac.")
        let none = try model(Fix.feed(folders: [Fix.root], more: [FolderMore(folderID: 1, count: 0, group: "", waiting: 0, waitingOlder: 0)]))
        XCTAssertNil(none.olderLine)
    }

    func testEmptyFolderCopy() throws {
        let folder = try model(Fix.feed(folders: [Fix.root, Fix.folder(10)]), folder: 10)
        XCTAssertEqual(folder.empty?.title, "No cards in Folder 10")
        XCTAssertEqual(
            folder.empty?.body,
            "Automations routed here write their cards into this folder. Routes are set on your Mac."
        )
        XCTAssertNil(try model(Fix.feed(folders: [Fix.root])).empty)
        XCTAssertNil(try model(Fix.feed(folders: [Fix.root, Fix.folder(10)], cards: [try Fix.artifact("o1", folder: 10)]), folder: 10).empty)
    }

    func testApprovalsAndWaitingFirst() throws {
        // The feed's order (Go's: what waits first, then newest first) is kept as is.
        let cards = [
            try Fix.approval("a5", folder: 1),
            try Fix.artifact("o3", stamp: "2026-11-16T09:00:00Z", waiting: 1, group: .waiting),
            try Fix.artifact("o4", stamp: "2026-11-16T11:30:00Z"),
            try Fix.artifact("o1", stamp: "2026-11-16T11:00:00Z"),
            try Fix.artifact("o2", stamp: "2026-11-14T09:00:00Z", group: .earlier)
        ]
        let folder = try model(Fix.feed(folders: [Fix.root], cards: cards))
        XCTAssertEqual(folder.sections.map(\.title), ["Waiting for you", "Today", "Earlier"])
        XCTAssertEqual(folder.sections.map { $0.cards.map(\.id) }, [["a5", "o3"], ["o4", "o1"], ["o2"]])
        XCTAssertEqual(folder.cards.map(\.id), ["a5", "o3", "o4", "o1", "o2"])
    }

    func testThePhoneGroupsWithoutReordering() throws {
        // An older card the feed lists first stays first in its group: no client sort.
        let cards = [
            try Fix.artifact("o1", stamp: "2026-11-16T08:00:00Z"),
            try Fix.artifact("o2", stamp: "2026-11-16T11:00:00Z"),
            try Fix.artifact("o3", stamp: "2026-11-16T08:00:00Z")
        ]
        let folder = try model(Fix.feed(folders: [Fix.root], cards: cards))
        XCTAssertEqual(folder.sections.map { $0.cards.map(\.id) }, [["o1", "o2", "o3"]])
        XCTAssertEqual(folder.cards.map(\.id), ["o1", "o2", "o3"])
    }

    func testTheMacListIsFlatInTheFeedOrder() throws {
        let cards = [
            try Fix.artifact("o2", stamp: "2026-11-14T09:00:00Z"),
            try Fix.approval("a5", folder: 1),
            try Fix.artifact("o1", stamp: "2026-11-16T11:00:00Z")
        ]
        let folder = try model(Fix.feed(folders: [Fix.root], cards: cards), platform: .mac)
        XCTAssertEqual(folder.sections, [])
        XCTAssertEqual(folder.cards.map(\.id), ["o2", "a5", "o1"])
    }

    func testCardsHiddenOnOKAreLeftOut() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("o1")
        let folder = try model(Fix.feed(folders: [Fix.root], cards: [try Fix.artifact("o1"), try Fix.artifact("o2")]), hidden: hidden)
        XCTAssertEqual(folder.cards.map(\.id), ["o2"])
    }
}
