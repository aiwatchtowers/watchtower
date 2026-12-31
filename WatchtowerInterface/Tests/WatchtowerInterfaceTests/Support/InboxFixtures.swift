import Foundation
import WatchtowerInterface
import XCTest

/// Feeds for the screen-model tests, built from the Go golden
/// `internal/tower/api/testdata/Feed.json` and small edits of its records.
enum InboxFixtures {
    private static let testdata = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()  // …/Support
        .deletingLastPathComponent()  // …/WatchtowerInterfaceTests
        .deletingLastPathComponent()  // …/Tests
        .deletingLastPathComponent()  // …/WatchtowerInterface
        .deletingLastPathComponent()  // the repository
        .appendingPathComponent("internal/tower/api/testdata/Feed.json")

    static func golden() throws -> Feed {
        try JSONDecoder().decode(Feed.self, from: Data(contentsOf: testdata))
    }

    /// The golden's Waiting for me artifact (`o1`); none of its waiting is
    /// older unless `waitingOlder` says so.
    static func artifact(
        _ id: String,
        folder: Int64 = 1,
        stamp: String = "2026-11-16T11:50:00Z",
        pinned: Bool = false,
        unread: Bool = false,
        living: Bool = false,
        waiting: Int = 0,
        waitingOlder: Int = 0,
        group: CardGroup = .today,
        actions: [CardAction] = [],
        refs: [RefFacts] = []
    ) throws -> Card {
        var card = try XCTUnwrap(golden().cards.first { $0.id == "o1" })
        card.id = id
        card.folderID = folder
        card.title = "Card \(id)"
        card.stamp = stamp
        card.pinned = pinned
        card.unread = unread
        card.living = living
        card.waiting = waiting
        card.waitingOlder = waitingOlder
        card.group = group
        card.actions = actions
        card.refFacts = refs
        return card
    }

    /// The golden's native approval (`a5`), with `edit`.
    static func approval(_ id: String = "a5", folder: Int64 = 2, edit: (inout Approval) -> Void = { _ in }) throws -> Card {
        var card = try XCTUnwrap(golden().cards.first { $0.id == "a5" })
        card.id = id
        card.folderID = folder
        var approval = try XCTUnwrap(card.approval)
        edit(&approval)
        card.approval = approval
        return card
    }

    /// A due reminder's native card (Go's `reminderCard`), waiting.
    static func reminder(_ id: String, folder: Int64 = 1, stamp: String = "2026-11-16T16:00:00Z") throws -> Card {
        var card = try artifact(id, folder: folder, stamp: stamp, unread: true, waiting: 1, group: .waiting, refs: [ref(.reminder, 9)])
        card.cardKind = .reminder
        card.title = "Call the contractor"
        card.sourceLine = "Reminder"
        card.automation = nil
        return card
    }

    /// The golden's legacy card (`tracks`) as `kind`, with `edit`.
    static func legacy(
        _ id: String,
        kind: LegacyKind,
        stamp: String = "2026-11-16T08:00:00Z",
        unread: Bool = true,
        group: CardGroup = .today,
        edit: (inout Card) -> Void = { _ in }
    ) throws -> Card {
        var card = try XCTUnwrap(golden().cards.first { $0.id == "tracks" })
        card.id = id
        card.stamp = stamp
        card.unread = unread
        card.group = group
        card.legacy?.kind = kind
        card.legacy?.items = []
        edit(&card)
        return card
    }

    /// "Folded by your rules" with rows 1...n, newest first, as Go builds it
    /// (`foldedCard`): each item with its rule's label and an open ref that
    /// does not wait.
    static func folded(_ n: Int) throws -> Card {
        try legacy("legacy:folded", kind: .messages, stamp: "2026-11-16T09:00:00Z", unread: false, group: .folded) { card in
            card.title = "Folded by your rules"
            card.waiting = 0
            card.waitingOlder = 0
            card.legacy?.items = (1...n).map { index in
                LegacyItem(
                    refKind: .inboxItem, id: Int64(index), title: "Colleague \(index) in #release", subtitle: "Slack", preview: "",
                    stamp: "2026-11-16T09:00:00Z", end: "", unread: false, high: false, stopped: false, done: false, date: "",
                    rule: "Thread replies in #release", older: false
                )
            }
            card.refFacts = (1...n).map { index in
                ref(.inboxItem, Int64(index), waits: false, reply: true) { $0.title = "Colleague \(index) in #release" }
            }
        }
    }

    static func folder(
        _ id: Int64,
        kind: FolderKind = .owner,
        parent: Int64? = 1,
        position: Int = 0,
        count: Int = 0,
        waiting: Int = 0,
        waitingOlder: Int = 0,
        hidden: Bool = false
    ) -> Folder {
        Folder(
            id: id, kind: kind, slug: "f\(id)", title: "Folder \(id)", icon: "", parentID: parent,
            position: position, hidden: hidden, ownHidden: hidden, count: count, waiting: waiting, waitingOlder: waitingOlder
        )
    }

    static let root = folder(1, kind: .root, parent: nil)

    static func feed(folders: [Folder], cards: [Card] = [], more: [FolderMore]? = nil) -> Feed {
        Feed(v: 1, builtAt: "2026-11-16T12:00:00Z", folders: folders, cards: cards, more: more)
    }

    static func action(
        _ index: Int,
        kind: String,
        label: String = "Button",
        state: ActionState = .enabled,
        detail: String = "",
        note: String = "",
        until: String = ""
    ) -> CardAction {
        CardAction(index: index, kind: kind, label: label, state: state, detail: detail, note: note, until: until)
    }

    static func ref(
        _ kind: RefKind,
        _ id: Int64,
        open: Bool = true,
        waits: Bool = true,
        reply: Bool = false,
        edit: (inout RefFacts) -> Void = { _ in }
    ) -> RefFacts {
        var facts = RefFacts(
            kind: kind, id: id, open: open, waits: waits, reply: reply, replyWaiting: false, link: "",
            triggerType: "", custom: false, linkedTargetID: 0, ideaKind: "", ideaStatus: "", title: "", subtitle: "", stamp: "", older: false
        )
        edit(&facts)
        return facts
    }

    static func date(_ stamp: String) throws -> Date {
        try Date.ISO8601FormatStyle().parse(stamp)
    }

    static func zone(_ id: String) throws -> TimeZone {
        try XCTUnwrap(TimeZone(identifier: id))
    }
}
