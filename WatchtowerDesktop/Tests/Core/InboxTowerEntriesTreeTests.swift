import XCTest
import WatchtowerInterface
@testable import WatchtowerCore

/// The Inbox menu's folders are Go's (`Feed.folders`), not the local read's:
/// a folder the feed lists shows, one only the local tree has does not, and
/// a folder is drawn hidden only where its own flag hid it.
final class InboxTowerEntriesTreeTests: XCTestCase {
    private func folder(
        _ id: Int64, _ kind: FolderKind, parent: Int64?, slug: String, hidden: Bool = false, own: Bool = false
    ) -> Folder {
        Folder(id: id, kind: kind, slug: slug, title: slug.capitalized, icon: "", parentID: parent, position: Int(id),
               hidden: hidden, ownHidden: own, count: 0, waiting: 0, waitingOlder: 0)
    }

    func testTheMenuFoldersAreTheFeeds() {
        let local = InboxFolderTree(revision: 7, folders: [
            InboxFolder(id: 1, kind: .root, parentID: nil, slug: "inbox", title: "Inbox"),
            InboxFolder(id: 9, kind: .owner, parentID: 1, slug: "gone", title: "Gone")
        ], routes: [3: 9])
        let feed = Feed(v: 1, builtAt: "", folders: [
            folder(1, .root, parent: nil, slug: "inbox"),
            folder(2, .approvals, parent: 1, slug: "needs-approval"),
            folder(3, .owner, parent: 1, slug: "release", hidden: true, own: true),
            folder(4, .owner, parent: 3, slug: "blockers", hidden: true),
            // Hidden by its own flag under a hidden parent: still drawn hidden.
            folder(5, .owner, parent: 3, slug: "old", hidden: true, own: true)
        ], cards: [])

        let tree = InboxTowerEntries.tree(local, feed: feed)

        XCTAssertEqual(tree.folders.map(\.id), [1, 2, 3, 4, 5], "Go's folders in Go's order; the local-only one is gone")
        XCTAssertEqual(tree.folders.map(\.hidden), [false, false, true, false, true],
                       "hidden where its own flag hid it, under a hidden parent too; 4 is hidden only through it")
        XCTAssertEqual(tree.approvals?.id, 2)
        XCTAssertEqual(tree.revision, 7, "the CLI's revision stays the local read's")
        XCTAssertEqual(tree.routes, [3: 9])
        XCTAssertEqual(InboxTowerEntries.tree(local, feed: Feed(v: 1, builtAt: "", folders: [], cards: [])), local,
                       "no feed folders yet: the local tree")
    }

    /// A folded row Go hides in Waiting for me's edited copy (`open` false:
    /// its row buttons keep the document as stored) stays hidden there though
    /// another automation's card and the folded card list the same message;
    /// the other card keeps its row. The folded card opens no Messages list.
    func testAHiddenRowIsHiddenInItsOwnCardOnly() throws {
        let object: [String: Any] = [
            "v": 1, "built_at": "", "folders": [],
            "cards": [card("o7", group: "waiting", open: [1: false, 2: true]), card("o8", group: "today", open: [1: true]),
                      card("legacy:folded", group: "folded", open: [1: true])]
        ]
        let feed = try JSONDecoder().decode(Feed.self, from: JSONSerialization.data(withJSONObject: object))
        let read = InboxFolderMenuSnapshot(tree: InboxFolderTree(revision: 1, folders: [], routes: [:]))
        let state = InboxTowerEntries.folders(read, feed: feed).refState
        XCTAssertFalse(state.isShown(InboxRef(kind: .inboxItem, id: 1), in: 7))
        XCTAssertTrue(state.isShown(InboxRef(kind: .inboxItem, id: 2), in: 7))
        XCTAssertTrue(state.isShown(InboxRef(kind: .inboxItem, id: 1), in: 8))
        XCTAssertNil(InboxTowerEntries.entry(cardID: "legacy:folded", feed: feed, records: InboxFeedSnapshot()))
    }

    private func card(_ id: String, group: String, open: [Int: Bool]) -> [String: Any] {
        let legacy = id.hasPrefix("legacy")
        let facts = open.keys.sorted().map { key -> [String: Any] in
            ["kind": "inbox_item", "id": key, "open": open[key] ?? false, "waits": false, "reply": false, "reply_waiting": false,
             "link": "", "trigger_type": "mention", "custom": false, "linked_target_id": 0, "idea_kind": "", "idea_status": "",
             "title": "", "subtitle": ""]
        }
        var card: [String: Any] = [
            "id": id, "folder_id": 1, "card_kind": legacy ? "legacy" : "artifact", "title": id, "source_line": "", "preview": "",
            "stamp": "2026-11-16T12:00:00Z", "living": true, "unread": false, "priority": "medium", "pinned": false, "waiting": 0,
            "group": group, "blocks": "", "body": "", "body_clipped": false, "link": "", "content_hash": "", "actions": [String](),
            "ref_facts": facts
        ]
        if legacy { card["legacy"] = ["kind": "messages", "items": [String]()] }
        return card
    }
}
