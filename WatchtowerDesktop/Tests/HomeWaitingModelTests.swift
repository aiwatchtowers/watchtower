import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// Home's Waiting for you split into New and Older (Home switches spec §1):
/// New newest first, Older oldest first and Review only, a row without a
/// stamp last, Slack drafts named by their addressee, the counts Go's, and
/// the row cap that fills Day's floor (D15). Times are seeded from now.
@MainActor
final class HomeWaitingModelTests: XCTestCase {
    private let now = Date()

    private static let utc: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .current
        return calendar
    }()

    private func stamp(_ ago: TimeInterval) -> String {
        ISO8601DateFormatter().string(from: now.addingTimeInterval(-ago))
    }

    private func model(_ cards: [Card], records: [Int64: AgentAction] = [:]) -> HomeWaitingModel {
        HomeWaitingModel(
            feed: InboxListFeeds.counted(InboxListFeeds.feed(cards: cards)), records: records, now: now,
            calendar: Self.utc)
    }

    /// Two pending proposals the approve gate allows (ids 1 and 2).
    private func approvable() throws -> [Int64: AgentAction] {
        let rows = try TestDatabase.create().write { db in
            try TestDatabase.insertAgentAction(db)
            try TestDatabase.insertAgentAction(db)
            return try AgentActionQueries.fetch(db, ids: [1, 2])
        }
        return Dictionary(rows.map { ($0.id, $0) }) { first, _ in first }
    }

    func testNewestFirst() throws {
        var approval = try InboxListFeeds.approval("a1", title: "Create target “Upgrade SDK to 4.2”")
        approval.stamp = stamp(3 * 3600)
        var reminder = try InboxListFeeds.reminder("r1")
        reminder.stamp = stamp(25 * 60)
        var thread = try InboxListFeeds.threads(n: 1)
        thread.refFacts[0].stamp = stamp(2 * 86400)
        let waiting = model([approval, reminder, thread])
        XCTAssertEqual(waiting.newRows.map(\.entry.cardID), ["r1", "a1", "o7"])
        let due = FeedTime.string(now.addingTimeInterval(-25 * 60), "HH:mm", Self.utc)
        XCTAssertEqual(waiting.newRows.map(\.age), [due, "3 h", "2 d"], "a due reminder shows its time")
        XCTAssertTrue(waiting.olderRows.isEmpty)
    }

    /// Spec §1 "newest first by row stamp" across a card's rows: the Inbox
    /// folds a card after five thread rows, Home does not, so a seventh row
    /// that is the newest leads New and every row is listed.
    func testNewestThreadRowPastTheInboxFoldLeads() throws {
        var thread = try InboxListFeeds.threads(n: 7)
        for index in thread.refFacts.indices {
            thread.refFacts[index].stamp = stamp(TimeInterval(10 - index) * 3600)
        }
        thread.refFacts[6].stamp = stamp(60)
        let waiting = model([thread])
        XCTAssertEqual(waiting.newRows.count, 7)
        XCTAssertEqual(waiting.newRows.first?.entry.refKey, InboxRefRowModel.key(thread.refFacts[6]))
        XCTAssertEqual(waiting.newRows.first?.age, HomeAge.short(from: now.addingTimeInterval(-60), now: now))
    }

    func testOlderOldestFirstReviewOnly() throws {
        let records = try approvable()
        var recent = try InboxListFeeds.olderApproval("a1", title: "Create target “Rotate acme keys”")
        recent.stamp = stamp(10 * 86400)
        var oldest = try InboxListFeeds.olderApproval("a2", title: "Create target “Old one”")
        oldest.stamp = stamp(20 * 86400)
        let waiting = model([recent, oldest], records: records)
        XCTAssertEqual(waiting.olderRows.map(\.entry.cardID), ["a2", "a1"])
        XCTAssertEqual(waiting.olderRows.map(\.press), [.review, .review])
        XCTAssertEqual(waiting.olderRows.map(\.age), ["20 d", "10 d"])
        XCTAssertTrue(waiting.newRows.isEmpty)

        // The same proposal, New, would offer Approve: Older never does.
        var fresh = recent
        fresh.waitingOlder = 0
        XCTAssertEqual(model([fresh], records: records).newRows.first?.press.label, "Approve")
    }

    /// I1: a recipe-drawn approval's age and sort place come from its
    /// proposal's `created_at` (the action ref `Approval.actionID` names),
    /// never its artifact's write: a redrawn 40-day proposal sits under
    /// Older reading "40 d", and an old artifact over a fresh proposal stays
    /// New reading its own age.
    func testRecipeDrawnApprovalAgedByItsAction() throws {
        func recipe(_ id: String, action: Int64, artifactAgo: TimeInterval, actionAgo: TimeInterval) throws -> Card {
            var card = try InboxListFeeds.artifact(id, folder: 2, title: "Recipe \(id)", unread: true, waiting: 1, group: .waiting,
                                                   refs: [InboxListFeeds.ref(.action, action) { $0.stamp = stamp(actionAgo) }])
            card.stamp = stamp(artifactAgo)
            card.automation = CardAutomation(id: 9, name: "Needs approval", builtinID: "needs-approval", runID: 1)
            card.approval = try InboxListFeeds.approval("a\(action)", title: "Create target “Recipe \(id)”").approval
            card.approval?.actionID = action
            card.waitingOlder = actionAgo > 7 * 86400 ? 1 : 0
            return card
        }
        var older = try InboxListFeeds.olderApproval("a1", title: "Create target “Native”")
        older.stamp = stamp(20 * 86400)
        let waiting = model([
            older,
            try recipe("o40", action: 40, artifactAgo: 3600, actionAgo: 40 * 86400),
            try recipe("o41", action: 41, artifactAgo: 40 * 86400, actionAgo: 2 * 3600),
            try InboxListFeeds.approval("a2", title: "Create target “New native”")
        ])
        XCTAssertEqual(waiting.olderRows.map(\.entry.cardID), ["o40", "a1"], "oldest first by the proposal's time")
        XCTAssertEqual(waiting.olderRows.first?.age, "40 d")
        let fresh = try XCTUnwrap(waiting.newRows.first { $0.entry.cardID == "o41" })
        XCTAssertEqual(fresh.age, "2 h")
    }

    /// M-a: an Older reminder shows its age, never a clock time that reads
    /// as today's; a New one keeps its due time.
    func testOlderReminderShowsItsAge() throws {
        var reminder = try InboxListFeeds.reminder("r1")
        reminder.stamp = stamp(9 * 86400)
        reminder.waitingOlder = 1
        let waiting = model([reminder])
        XCTAssertEqual(waiting.olderRows.map(\.age), ["9 d"])
        XCTAssertTrue(waiting.newRows.isEmpty)
    }

    /// Review Focus 1: a row with no stamp reads as New, sorts last and shows no age.
    func testRowWithoutStampSortsLast() throws {
        var unstamped = try InboxListFeeds.approval("a1", title: "Create target “No stamp”")
        unstamped.stamp = ""
        var stamped = try InboxListFeeds.approval("a2", title: "Create target “Stamped”")
        stamped.stamp = stamp(2 * 86400)
        let waiting = model([unstamped, stamped])
        XCTAssertEqual(waiting.newRows.map(\.entry.cardID), ["a2", "a1"])
        XCTAssertEqual(waiting.newRows.last?.age, "")
    }

    func testSlackDraftNamedByRecipient() throws {
        var addressed = try InboxListFeeds.approval("a1", tool: "send_slack_message", title: "Send to Slack")
        addressed.approval?.recipient = "#release-acme"
        var unparsed = try InboxListFeeds.approval("a2", tool: "send_slack_message", title: "Send to Slack")
        unparsed.approval?.recipient = ""
        let waiting = model([addressed, unparsed])
        let byCard = Dictionary(waiting.newRows.map { ($0.entry.cardID, $0) }) { first, _ in first }
        XCTAssertEqual(byCard["a1"]?.who, "→ #release-acme")
        XCTAssertNotEqual(byCard["a1"]?.who, byCard["a1"]?.entry.title, "never the tool title when a recipient exists")
        XCTAssertEqual(byCard["a2"]?.who, byCard["a2"]?.entry.title)
    }

    /// The counts are Go's sums from the folders, never the rows listed.
    func testMoreCountsFromGo() throws {
        var cards = try (1...5).map { try InboxListFeeds.approval("a\($0)", title: "Create target “New \($0)”") }
        cards += try (6...10).map { try InboxListFeeds.olderApproval("a\($0)", title: "Create target “Old \($0)”") }
        var approvals = InboxListFeeds.approvals
        approvals.count = 246
        approvals.waiting = 246
        approvals.waitingOlder = 234
        let feed = InboxListFeeds.feed(folders: [InboxListFeeds.root, approvals, InboxListFeeds.release], cards: cards)
        let waiting = HomeWaitingModel(feed: feed, records: [:], now: now)
        XCTAssertEqual(waiting.newCount, 12)
        XCTAssertEqual(waiting.olderCount, 234)
        XCTAssertEqual(waiting.rows(.new, cap: 5).count, 5)
        XCTAssertEqual(waiting.more(.new, cap: 5), 7)
        XCTAssertEqual(waiting.more(.older, cap: 5), 229)
        XCTAssertEqual(waiting.more(.new, cap: 50), 7, "never more rows than listed")
        XCTAssertFalse(waiting.showsDismiss, "no proposal past 30 days before the read")
    }

    func testRowCap() {
        XCTAssertEqual(HomeWaitingModel.rowCap(available: 600, chrome: 80, rowHeight: 40), 13)
        XCTAssertEqual(HomeWaitingModel.rowCap(available: 100, chrome: 80, rowHeight: 40), 5)
        XCTAssertEqual(HomeWaitingModel.rowCap(available: 600, chrome: 80, rowHeight: 0), 5, "before a row is measured")
    }

    /// The approve gate's records: every New approval row's proposal, never an older one's.
    func testNewApprovalIDs() throws {
        let feed = InboxListFeeds.counted(InboxListFeeds.feed(cards: [
            try InboxListFeeds.approval("a1", title: "Create target “New”"),
            try InboxListFeeds.olderApproval("a2", title: "Create target “Old”"),
            try InboxListFeeds.reminder("r1")
        ]))
        XCTAssertEqual(HomeWaitingModel.newApprovalIDs(feed, now: now), [1])
    }

    // MARK: - Messages the owner's Inbox rules raise (quiet start D24, C25)

    /// Messages by id, `top` raised, each `minutes` old at the list's moment.
    private func threads(_ messages: [(id: Int64, minutes: Double, top: Bool)]) throws -> Card {
        let refs = messages.map { message in
            InboxListFeeds.ref(.inboxItem, message.id) {
                $0.title = "Colleague \(message.id)"
                $0.triggerType = "mention"
                $0.top = message.top ? true : nil
                $0.stamp = InboxListFeeds.now.addingTimeInterval(-60 * message.minutes).formatted(.iso8601)
            }
        }
        return try InboxListFeeds.artifact(
            "o7", automation: 1, title: "Waiting for me", waiting: refs.count, group: .waiting, refs: refs)
    }

    private func rows(_ cards: [Card]) -> [String] {
        HomeWaitingModel(feed: InboxListFeeds.feed(cards: cards), records: [:], now: InboxListFeeds.now)
            .newRows.map(\.entry.id)
    }

    func testTopMessagesLeadAmongMessages() throws {
        let card = try threads([(1, 5, false), (2, 300, true), (3, 10, false), (4, 200, true)])
        XCTAssertEqual(rows([card]), ["o7#inbox_item:4", "o7#inbox_item:2", "o7#inbox_item:1", "o7#inbox_item:3"])
    }

    /// The approval is 12 minutes old: it stays between the messages of 5
    /// and 60 minutes.
    func testTopMovesNoApprovalOrReminder() throws {
        let approval = try InboxListFeeds.approval("a1", title: "Create target")
        let before = rows([approval, try threads([(1, 5, false), (2, 60, false), (3, 300, false)])])
        let after = rows([approval, try threads([(1, 5, false), (2, 60, false), (3, 300, true)])])
        XCTAssertEqual(before, ["o7#inbox_item:1", "a1", "o7#inbox_item:2", "o7#inbox_item:3"])
        XCTAssertEqual(after, ["o7#inbox_item:3", "a1", "o7#inbox_item:1", "o7#inbox_item:2"])
    }
}

extension InboxListFeeds {
    /// `feed` with each folder's `waiting` and `waitingOlder` summed from
    /// its cards, as Go counts them.
    static func counted(_ feed: Feed) -> Feed {
        var feed = feed
        feed.folders = feed.folders.map { folder in
            var folder = folder
            let cards = feed.cards.filter { $0.folderID == folder.id }
            folder.waiting = cards.reduce(0) { $0 + $1.waiting }
            folder.waitingOlder = cards.reduce(0) { $0 + $1.waitingOlder }
            return folder
        }
        return feed
    }
}
