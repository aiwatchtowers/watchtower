import Foundation
import WatchtowerInterface
import XCTest

final class InboxRootModelTests: XCTestCase {
    private typealias Fix = InboxFixtures

    func testBadgeIsTheSumOfWaiting() throws {
        let model = InboxRootModel(feed: try Fix.golden(), platform: .phone)
        // Root waits 1, Needs approval 1; the hidden Work folder never counts.
        XCTAssertEqual(model.badge, 2)
        XCTAssertEqual(model.countBadge, 4)
        let feed = Fix.feed(folders: [
            Fix.root, Fix.folder(2, kind: .approvals, count: 3, waiting: 3),
            Fix.folder(10, position: 1, count: 5, waiting: 2), Fix.folder(11, position: 2, count: 4, waiting: 4, hidden: true)
        ])
        XCTAssertEqual(InboxRootModel(feed: feed, platform: .phone).badge, 5)
        XCTAssertEqual(InboxRootModel(feed: feed, platform: .mac).countBadge, 8)
    }

    /// A folder under a hidden one is hidden with it, flagged or not: it leaves the menu and both badges.
    func testAHiddenFolderHidesItsWholeSubtree() {
        let feed = Fix.feed(folders: [
            Fix.root, Fix.folder(2, kind: .approvals, count: 1, waiting: 1),
            Fix.folder(10, position: 1, count: 2, waiting: 2, hidden: true),
            Fix.folder(13, parent: 10, count: 3, waiting: 3), Fix.folder(14, parent: 13, count: 4, waiting: 4)
        ])
        let phone = InboxRootModel(feed: feed, platform: .phone)
        XCTAssertEqual(phone.badge, 1, "only Needs approval is shown")
        XCTAssertEqual(phone.rows.map(\.folder.id), [2])
        XCTAssertEqual(InboxRootModel(feed: feed, platform: .mac).countBadge, 1)
        XCTAssertTrue(InboxFolderModel(feed: feed, folderID: 13, platform: .phone, hidden: InboxHiddenRows(), now: Date()).cards.isEmpty)
    }

    func testFoldersOrderedByPosition() throws {
        let feed = Fix.feed(folders: [
            Fix.root, Fix.folder(12, position: 2), Fix.folder(2, kind: .approvals, count: 1, waiting: 1),
            Fix.folder(10, position: 1), Fix.folder(11, position: 1), Fix.folder(13, parent: 10, position: 1),
            Fix.folder(14, parent: 10, position: 0)
        ])
        let model = InboxRootModel(feed: feed, platform: .mac)
        XCTAssertEqual(model.rootFolderID, 1)
        XCTAssertEqual(model.rows.map(\.folder.id), [2, 10, 11, 12])
        XCTAssertEqual(model.rows[1].children.map(\.folder.id), [14, 13])
        XCTAssertEqual(model.rows[1].children.map(\.depth), [1, 1])
    }

    func testNeedsApprovalIsListedOnThePhoneOnlyWhileItHoldsSomething() {
        let feed = Fix.feed(folders: [Fix.root, Fix.folder(2, kind: .approvals), Fix.folder(10, position: 1)])
        XCTAssertEqual(InboxRootModel(feed: feed, platform: .phone).rows.map(\.folder.id), [10])
        XCTAssertEqual(InboxRootModel(feed: feed, platform: .mac).rows.map(\.folder.id), [2, 10])
    }

    func testFoldersPastThreeLevelsRollUpIntoTheThirdLevel() throws {
        let feed = Fix.feed(folders: [
            Fix.root,
            Fix.folder(10, count: 1, waiting: 1),
            Fix.folder(11, parent: 10, count: 1),
            Fix.folder(12, parent: 11, count: 2, waiting: 1),
            Fix.folder(13, parent: 12, count: 3, waiting: 2),
            Fix.folder(14, parent: 13, count: 4, waiting: 4)
        ])
        let model = InboxRootModel(feed: feed, platform: .phone)
        let third = try XCTUnwrap(model.rows.first?.children.first?.children.first)
        XCTAssertEqual(third.folder.id, 12)
        XCTAssertEqual(third.depth, 2)
        XCTAssertEqual(third.count, 9)
        XCTAssertEqual(third.waiting, 7)
        XCTAssertEqual(third.children, [])
        XCTAssertEqual(model.badge, 8)

        // The deeper folders' cards are listed in the level-3 folder.
        let cards = [try Fix.artifact("o13", folder: 13), try Fix.artifact("o14", folder: 14), try Fix.artifact("o12", folder: 12)]
        let withCards = Fix.feed(
            folders: feed.folders, cards: cards, more: [FolderMore(folderID: 14, count: 5, group: "", waiting: 0, waitingOlder: 0)]
        )
        let folder = InboxFolderModel(
            feed: withCards, folderID: 12, platform: .phone, hidden: InboxHiddenRows(),
            now: try Fix.date("2026-11-16T12:00:00Z"), timeZone: try Fix.zone("UTC")
        )
        XCTAssertEqual(Set(folder.cards.map(\.id)), ["o12", "o13", "o14"])
        XCTAssertEqual(folder.olderLine, "5 older cards are on your Mac.")
    }

    // MARK: - The New-only badge (Home switches D7, D12)

    func testNewBadgeLeavesOutOlder() {
        let feed = Fix.feed(folders: [
            Fix.root, Fix.folder(10, position: 1, count: 5, waiting: 5, waitingOlder: 2),
            Fix.folder(11, position: 2, count: 3, waiting: 3),
            Fix.folder(12, position: 3, count: 4, waiting: 4, waitingOlder: 4, hidden: true)
        ])
        let model = InboxRootModel(feed: feed, platform: .mac)
        XCTAssertEqual(model.badge, 8, "badge still counts everything waiting")
        XCTAssertEqual(model.newBadge, 6, "newBadge leaves the older part out; a hidden folder counts in neither")
    }

    /// An older tower sends no `waiting_older`: everything waiting is New.
    func testNewBadgeWithoutWaitingOlder() throws {
        let json = """
        {"v": 1, "built_at": "2026-11-16T12:00:00Z", "folders": [
          {"id": 1, "kind": "root", "slug": "inbox", "title": "Inbox", "icon": "", "position": 0,
           "hidden": false, "own_hidden": false, "count": 4, "waiting": 3}
        ]}
        """
        let feed = try JSONDecoder().decode(Feed.self, from: Data(json.utf8))
        let model = InboxRootModel(feed: feed, platform: .phone)
        XCTAssertEqual(model.badge, 3)
        XCTAssertEqual(model.newBadge, model.badge)
    }

    /// The phone's feed is cut by the hub's limit, but Go sums a folder's
    /// `waiting_older` before the cut: the phone's New badge equals the Mac's.
    func testPhoneBadgeCountsNew() {
        let feed = Fix.feed(
            folders: [Fix.root, Fix.folder(10, position: 1, count: 9, waiting: 7, waitingOlder: 3)],
            more: [FolderMore(folderID: 10, count: 6, group: "", waiting: 5, waitingOlder: 2)]
        )
        let phone = InboxRootModel(feed: feed, platform: .phone)
        XCTAssertEqual(phone.newBadge, 4)
        XCTAssertEqual(phone.newBadge, InboxRootModel(feed: feed, platform: .mac).newBadge)
    }
}
