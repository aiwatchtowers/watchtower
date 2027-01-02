import Foundation
import GRDB
import XCTest
import WatchtowerInterface
import WatchtowerTestSupport

/// Feeds for the Inbox list panel's tests (Inbox redesign Task 9), built
/// from the Go golden `internal/tower/api/testdata/Feed.json` and small
/// edits of its cards, as `WatchtowerInterfaceTests`' `InboxFixtures` does.
/// Sample data only: acme, colleague A/B.
enum InboxListFeeds {
    private static let golden = Result { () throws -> Feed in
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // the repository
            .appendingPathComponent("internal/tower/api/testdata/Feed.json")
        return try JSONDecoder().decode(Feed.self, from: Data(contentsOf: url))
    }

    private static func goldenCard(_ id: String) throws -> Card {
        try XCTUnwrap(golden.get().cards.first { $0.id == id })
    }

    /// The feed's moment and the list's (`InboxListModel` reads `now`).
    static let now = Date(timeIntervalSince1970: 1_763_294_400) // 2025-11-16T12:00:00Z

    static let root = folder(1, kind: .root, parent: nil, title: "Inbox")
    static let approvals = folder(2, kind: .approvals, title: "Needs approval")
    /// The owner folder the mockup's menu shows.
    static let release = folder(10, title: "Release acme 2.0", position: 1)

    static func folder(
        _ id: Int64,
        kind: FolderKind = .owner,
        parent: Int64? = 1,
        title: String? = nil,
        position: Int = 0,
        count: Int = 0,
        waiting: Int = 0,
        hidden: Bool = false
    ) -> Folder {
        Folder(id: id, kind: kind, slug: "f\(id)", title: title ?? "Folder \(id)", icon: "", parentID: parent,
               position: position, hidden: hidden, ownHidden: hidden, count: count, waiting: waiting, waitingOlder: 0)
    }

    static func feed(folders: [Folder] = [root, approvals, release], cards: [Card]) -> Feed {
        Feed(v: 1, builtAt: "2025-11-16T12:00:00Z", folders: folders, cards: cards, more: nil)
    }

    /// An artifact of automation `automation` ("Weekly mail roundup").
    static func artifact(
        _ id: String,
        folder: Int64 = 1,
        automation: Int64 = 2,
        title: String? = nil,
        unread: Bool = false,
        waiting: Int = 0,
        group: CardGroup = .earlier,
        refs: [RefFacts] = []
    ) throws -> Card {
        var card = try goldenCard("o1")
        card.id = id
        card.folderID = folder
        card.title = title ?? "Card \(id)"
        card.stamp = "2025-11-16T11:00:00Z"
        card.unread = unread
        card.waiting = waiting
        // The golden's artifact is older than 7 days; these samples are New.
        card.waitingOlder = 0
        card.group = group
        card.actions = []
        card.refFacts = refs
        card.automation = CardAutomation(id: automation, name: "Weekly mail roundup", builtinID: "", runID: 3)
        return card
    }

    /// A Waiting for me card with `n` waiting threads (inbox items 1...n).
    static func threads(_ id: String = "o7", n: Int) throws -> Card {
        let refs = (1...n).map { index in
            ref(.inboxItem, Int64(index), reply: true) {
                $0.title = "Colleague \(index) · #release-acme"
                $0.subtitle = "Line \(index)"
                $0.triggerType = "mention"
            }
        }
        var card = try artifact(id, automation: 1, title: "Waiting for me", unread: true, waiting: n,
                                group: .waiting, refs: refs)
        card.automation = CardAutomation(id: 1, name: "Waiting for me", builtinID: "waiting-for-me", runID: 7)
        return card
    }

    /// A pending native approval of `tool`.
    static func approval(_ id: String, tool: String = "create_target", title: String) throws -> Card {
        var card = try goldenCard("a5")
        card.id = id
        card.folderID = 2
        card.stamp = "2025-11-16T11:48:00Z"
        card.waiting = 1
        card.group = .waiting
        card.approval?.tool = tool
        card.approval?.status = "pending"
        card.approval?.title = title
        card.approval?.proposer = "agent"
        return card
    }

    /// A pending approval Go flagged older than 7 days (`Card.waitingOlder`).
    static func olderApproval(_ id: String, title: String) throws -> Card {
        var card = try approval(id, title: title)
        card.stamp = "2025-11-01T11:48:00Z"
        card.waitingOlder = 1
        return card
    }

    /// Waiting for you under All with two New approvals (a1, a2) and three
    /// older ones (a3, a4, a5) folded under "Older than 7 days · 3".
    static func olderFold() throws -> Feed {
        feed(cards: [
            try approval("a1", title: "Create target “Upgrade SDK to 4.2”"),
            try approval("a2", title: "Create target “Rotate acme keys”"),
            try olderApproval("a3", title: "Create target “Old one A”"),
            try olderApproval("a4", title: "Create target “Old one B”"),
            try olderApproval("a5", title: "Create target “Old one C”")
        ])
    }

    static func reminder(_ id: String) throws -> Card {
        var card = try artifact(id, folder: 2, title: "Call the contractor", unread: true, waiting: 1,
                                group: .waiting, refs: [ref(.reminder, 9)])
        card.cardKind = .reminder
        card.stamp = "2025-11-16T16:00:00Z"
        card.automation = nil
        return card
    }

    static func brief(history days: Int) throws -> Card {
        var card = try goldenCard("tracks")
        card.id = "brief-2025-11-16"
        card.title = "Morning brief"
        card.stamp = "2025-11-16T08:00:00Z"
        card.unread = true
        card.group = .today
        card.legacy?.kind = .morningBrief
        card.legacy?.items = []
        // No briefing row stands behind the day: Go's title of an empty day
        // (`briefDay`), so the row and the card agree.
        card.legacy?.dayTitle = "Your day"
        // The days before the brief's, newest first, as Go sends History:
        // Nov 15, Nov 14, … (30 days reach back to Oct 17).
        card.legacy?.history = (0..<days).map {
            BriefDay(date: historyDay($0 + 1), stamp: "", unread: false, title: "Your day")
        }
        return card
    }

    /// Today's brief card on `date` with its plan's meetings (title, start
    /// and end as RFC 3339 UTC; an empty start is a backlog item) and its
    /// attention items (text, priority), as Go builds it.
    static func todaysBrief(
        date: String,
        dayTitle: String,
        meetings: [(String, String, String)],
        attention: [(String, String)] = []
    ) throws -> Card {
        var card = try brief(history: 0)
        card.id = "brief-\(date)"
        card.legacy?.dayTitle = dayTitle
        card.legacy?.items = meetings.enumerated().map { index, meeting in
            LegacyItem(refKind: .planItem, id: Int64(index + 1), title: meeting.0, subtitle: "", preview: "",
                       stamp: meeting.1, end: meeting.2, unread: false, high: false, stopped: false, done: false,
                       date: date, older: false)
        }
        card.legacy?.attention = attention.map {
            LegacyAttention(text: $0.0, reason: "", priority: $0.1, sourceType: "", sourceID: "")
        }
        return card
    }

    /// The UTC date `back` days before the feed's day (2025-11-16).
    static func historyDay(_ back: Int) -> String {
        let formatter = DateFormatter()
        formatter.calendar = Calendar(identifier: .gregorian)
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = TimeZone(identifier: "UTC")
        formatter.dateFormat = "yyyy-MM-dd"
        return formatter.string(from: now.addingTimeInterval(-Double(back) * 86_400))
    }

    static func legacy(_ id: String, kind: LegacyKind, title: String, group: CardGroup = .today) throws -> Card {
        var card = try goldenCard("tracks")
        card.id = id
        card.title = title
        card.stamp = "2025-11-16T09:00:00Z"
        card.group = group
        card.legacy?.kind = kind
        card.legacy?.items = []
        return card
    }

    /// "Folded by your rules" with rows 1...n of the owner's `inbox_items`,
    /// newest first, a minute apart, as Go builds the card (`foldedCard`).
    static func folded(_ n: Int) throws -> Card {
        func stamp(_ index: Int) -> String {
            String(format: "2025-11-16T%02d:%02d:00Z", (9 * 60 - index) / 60, (9 * 60 - index) % 60)
        }
        var card = try legacy("legacy:folded", kind: .messages, title: "Folded by your rules", group: .folded)
        card.unread = false
        card.waiting = 0
        card.waitingOlder = 0
        card.legacy?.items = (1...n).map { index in
            LegacyItem(refKind: .inboxItem, id: Int64(index), title: "Colleague \(index) in #release", subtitle: "Slack",
                       preview: "", stamp: stamp(index), end: "", unread: false, high: false, stopped: false,
                       done: false, date: "", rule: "Thread replies in #release", older: false)
        }
        card.refFacts = (1...n).map { index in
            ref(.inboxItem, Int64(index), waits: false, reply: true) { $0.title = "Colleague \(index) in #release" }
        }
        return card
    }

    /// One waiting thread, today's brief, an earlier digest, then `rows`
    /// folded rows of `total`, in an Inbox that is set up.
    static func withFolded(rows: Int, total: Int, state: String = "rules") throws -> Feed {
        var feed = feed(cards: [
            try threads(n: 1), try brief(history: 3), try artifact("o101", title: "Digest 1"), try folded(rows)
        ])
        // The waiting thread is another item than the folded ones.
        feed.cards[0].refFacts[0].id = 900
        feed.folded = total
        feed.setup = FeedSetup(state: state, freshStart: "none", freshStartAt: 0, freshStartError: "", waiting: 1)
        return feed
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

    /// The mockup's list: six rows waiting (an approval, two threads, a
    /// save, a Confluence edit, a reminder), three today, nine earlier.
    static func mockup() throws -> Feed {
        var cards = [
            try approval("a1", title: "Create target “Upgrade SDK to 4.2”"),
            try threads(n: 2),
            try approval("a3", tool: "save_automation", title: "Save “Weekly mail roundup”"),
            try approval("a10", tool: "edit_confluence_page", title: "Page edit “Runbook acme”"),
            try reminder("r1"),
            try brief(history: 30),
            try legacy("watchman", kind: .watchman, title: "Watchman — night of Nov 15"),
            try legacy("ideas", kind: .ideas, title: "Idea finder")
        ]
        cards += try (1...9).map { try artifact("o\(100 + $0)", title: "Digest \($0)") }
        return feed(cards: cards)
    }
}

extension FeedCaseTransport {
    /// A tower serving `feed` (no Go case behind it) over `pool`, whose
    /// folder tree is seeded to match the feed's folders.
    static func serving(_ feed: Feed, pool: DatabasePool) throws -> FeedCaseTransport {
        try pool.write { db in
            for folder in feed.folders {
                try db.execute(
                    sql: """
                        INSERT OR REPLACE INTO inbox_folders (id, kind, parent_id, slug, title, icon, position)
                        VALUES (?, ?, ?, ?, ?, '', ?)
                        """,
                    arguments: [folder.id, folder.kind.rawValue, folder.parentID, folder.slug, folder.title,
                                folder.position])
            }
            try db.execute(sql: "INSERT OR IGNORE INTO inbox_folder_state (id, revision) VALUES (1, 1)")
        }
        return FeedCaseTransport(serving: feed, pool: pool)
    }
}
