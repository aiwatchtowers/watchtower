import Foundation
import WatchtowerInterface
import XCTest

/// The one Inbox list the Mac, the phone and Home draw (Inbox redesign plan
/// Task 6, P1–P4, Review Focus 2 and 3).
final class InboxListModelTests: XCTestCase {
    private typealias Fix = InboxFixtures

    private let now = "2026-11-16T12:00:00Z"

    private func model(
        _ feed: Feed,
        filter: InboxListFilter = .all,
        platform: Platform = .mac,
        hidden: InboxHiddenRows = InboxHiddenRows(),
        now: String? = nil,
        zone: String = "UTC",
        expanding: Set<String> = [],
        olderOpen: Bool = false
    ) throws -> InboxListModel {
        InboxListModel(
            feed: feed, filter: filter, platform: platform, hidden: hidden,
            now: try Fix.date(now ?? self.now), timeZone: try Fix.zone(zone), expanding: expanding, olderOpen: olderOpen
        )
    }

    private func ids(_ list: InboxListModel, _ group: CardGroup) -> [String] {
        list.groups.first { $0.group == group }?.entries.map(\.id) ?? []
    }

    private static let approvals = Fix.folder(2, kind: .approvals)

    /// A Waiting for me card with `n` waiting thread rows (inbox items 1...n).
    private func waitingForMe(_ id: String = "o1", folder: Int64 = 1, threads n: Int) throws -> Card {
        let refs = (1...n).map { i in
            Fix.ref(.inboxItem, Int64(i), reply: true) {
                $0.title = "Colleague \(i) · #release-acme"
                $0.subtitle = "Line \(i)"
                $0.triggerType = "mention"
            }
        }
        return try Fix.artifact(id, folder: folder, unread: true, waiting: n, group: .waiting, refs: refs)
    }

    // MARK: - P1: what All lists

    func testAllListsRootApprovalsAndEveryWaitingCard() throws {
        let feed = Fix.feed(folders: [Fix.root, Self.approvals, Fix.folder(10, position: 1)], cards: [
            try Fix.approval("a5", folder: 2),
            try Fix.artifact("w10", folder: 10, waiting: 1, group: .waiting, refs: [Fix.ref(.inboxItem, 4)]),
            try Fix.artifact("t10", folder: 10, group: .today),
            try Fix.artifact("t1", folder: 1, group: .today),
            try Fix.artifact("e1", folder: 1, group: .earlier)
        ])
        let all = try model(feed)
        XCTAssertEqual(all.title, "All")
        XCTAssertEqual(all.groups.map(\.group), [.waiting, .today, .earlier])
        XCTAssertEqual(ids(all, .waiting), ["a5", "w10#inbox_item:4"])
        XCTAssertEqual(ids(all, .today), ["t1"], "an owner folder's non-waiting card stays in its folder")
        XCTAssertEqual(ids(all, .earlier), ["e1"])
        XCTAssertEqual(all.groups.map(\.title), ["Waiting for you", "Today", "Earlier"])
    }

    /// A settled approval row (approved, never waiting) and a failed built-in
    /// notice stay in Needs approval: All takes only its waiting cards.
    func testAllLeavesSettledApprovalsInNeedsApproval() throws {
        var settled = try Fix.approval("a7", folder: 2) { $0.status = "approved" }
        settled.waiting = 0
        settled.group = .today
        var notice = try Fix.artifact("n1", folder: 2, group: .today)
        notice.cardKind = .notice
        let feed = Fix.feed(folders: [Fix.root, Self.approvals], cards: [try Fix.approval("a5", folder: 2), settled, notice])
        XCTAssertEqual(try model(feed).groups.flatMap { $0.entries.map(\.id) }, ["a5"])
        XCTAssertEqual(try model(feed, filter: .needsApproval).groups.flatMap { $0.entries.map(\.id) }, ["a5", "a7", "n1"])
    }

    func testWaitingCountEqualsBadge() throws {
        let feed = Fix.feed(
            folders: [Fix.root, Fix.folder(2, kind: .approvals, count: 1, waiting: 1), Fix.folder(10, position: 1, count: 3, waiting: 3)],
            cards: [
                try Fix.approval("a5", folder: 2),
                try waitingForMe(folder: 10, threads: 2),
                try Fix.reminder("r1", folder: 10)
            ]
        )
        let waiting = try XCTUnwrap(try model(feed).groups.first { $0.group == .waiting })
        XCTAssertEqual(waiting.count, 4)
        XCTAssertEqual(waiting.count, InboxRootModel(feed: feed, platform: .phone).badge)
        XCTAssertEqual(waiting.entries.count, 4)
    }

    func testHiddenFolderWaitingLeavesAllAndBadge() throws {
        let feed = Fix.feed(
            folders: [Fix.root, Fix.folder(10, position: 1, count: 1, waiting: 1, hidden: true), Fix.folder(13, parent: 10, count: 1, waiting: 1)],
            cards: [try waitingForMe("w10", folder: 10, threads: 1), try waitingForMe("w13", folder: 13, threads: 1)]
        )
        let all = try model(feed)
        XCTAssertEqual(all.groups, [], "a hidden folder's (and its subtree's) waiting cards are not in All")
        XCTAssertEqual(InboxRootModel(feed: feed, platform: .phone).badge, 0)
        XCTAssertEqual(try model(feed, filter: .waitingForMe).groups, [])
    }

    // MARK: - P3: one entry per waiting ref row

    func testExplodedRowsOnePerWaitingRef() throws {
        let refs = [
            Fix.ref(.inboxItem, 7, reply: true) {
                $0.title = "Colleague A · #release-acme"
                $0.subtitle = "Can you look at the release review before tonight?"
                $0.triggerType = "mention"
            },
            Fix.ref(.inboxItem, 8) {
                $0.title = "Colleague B · mail"
                $0.subtitle = "Please confirm the Q1 budget by Monday"
                $0.triggerType = "email_received"
            },
            Fix.ref(.inboxItem, 9, waits: false) { $0.title = "Not waiting" },
            Fix.ref(.inboxItem, 10, open: false) { $0.title = "Closed" }
        ]
        let card = try Fix.artifact("o1", stamp: "2026-11-16T11:35:00Z", unread: true, waiting: 2, group: .waiting, refs: refs)
        let entries = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [card])).groups.first?.entries)
        XCTAssertEqual(entries.map(\.id), ["o1#inbox_item:7", "o1#inbox_item:8"])
        XCTAssertEqual(entries.map(\.cardID), ["o1", "o1"])
        XCTAssertEqual(entries.map(\.refKey), ["inbox_item:7", "inbox_item:8"])
        XCTAssertEqual(entries.map(\.title), ["Colleague A · #release-acme", "Colleague B · mail"])
        XCTAssertEqual(entries.map(\.meta), ["Slack", "Mail"], "a ref row has no time of its own: no age")
        XCTAssertEqual(entries.map(\.nextStep), ["Reply", "Done"])
        XCTAssertEqual(entries.map(\.detail), [
            "Can you look at the release review before tonight?", "Please confirm the Q1 budget by Monday"
        ])
        XCTAssertEqual(entries.map(\.symbol), ["quote.bubble", "bolt"])
        XCTAssertEqual(entries.map(\.style), [.ask, .ask])
        XCTAssertEqual(entries.map(\.canDecideInline), [false, false])
    }

    /// A thread row's title is Go's row title whole, on the phone as on the Mac: no client parses Go's display
    /// strings. The message is the description; a ref row has no age.
    func testThreadRowTitleIsTheWholeRefTitle() throws {
        let refs = [
            Fix.ref(.inboxItem, 7, reply: true) {
                $0.title = "Colleague A in #release-acme"
                $0.subtitle = "Can you look at the release review before tonight?"
                $0.triggerType = "mention"
            },
            Fix.ref(.inboxItem, 8) {
                $0.title = "partner@example.com — Q1 · budget"
                $0.subtitle = "Need your answer this week"
                $0.triggerType = "email_received"
            }
        ]
        let card = try Fix.artifact("o1", stamp: "2026-11-16T11:35:00Z", unread: true, waiting: 2, group: .waiting, refs: refs)
        let feed = Fix.feed(folders: [Fix.root], cards: [card])
        for platform in [Platform.phone, .mac] {
            let entries = try XCTUnwrap(try model(feed, platform: platform).groups.first?.entries)
            XCTAssertEqual(entries.map(\.title), ["Colleague A in #release-acme", "partner@example.com — Q1 · budget"],
                           "a mail subject with \" · \" stays whole too")
            XCTAssertEqual(entries.map(\.detail), ["Can you look at the release review before tonight?", "Need your answer this week"])
            XCTAssertEqual(entries.map(\.meta), ["Slack", "Mail"], "no age on a ref row")
        }
    }

    func testExplodedRowHiddenOnOKLeavesTheGroupAndItsCount() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("inbox_item:1")
        let feed = Fix.feed(folders: [Fix.root], cards: [try waitingForMe(threads: 2)])
        let waiting = try XCTUnwrap(try model(feed, hidden: hidden).groups.first)
        XCTAssertEqual(waiting.entries.map(\.id), ["o1#inbox_item:2"])
        XCTAssertEqual(waiting.count, 1)
    }

    /// Go counts each document row that waits (`waitingRows`), so two rows of
    /// one record count two while the record is one ref row on the wire: the
    /// header follows `Card.waiting`.
    func testCountFollowsCardWaitingForRowsOfOneRecord() throws {
        let card = try Fix.artifact("o1", waiting: 2, group: .waiting, refs: [Fix.ref(.inboxItem, 4)])
        let waiting = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [card])).groups.first)
        XCTAssertEqual(waiting.entries.map(\.id), ["o1#inbox_item:4"])
        XCTAssertEqual(waiting.count, 2)
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("inbox_item:4")
        XCTAssertEqual(try model(Fix.feed(folders: [Fix.root], cards: [card]), hidden: hidden).groups, [])
    }

    /// Rows A, A, B (Go counts 3) with A hidden on `ok`: the client cannot
    /// know A's multiplicity, so the card counts its shown rows (1), a lower
    /// bound the next feed corrects.
    func testPartialHideCountsTheShownRows() throws {
        let card = try Fix.artifact("o1", waiting: 3, group: .waiting, refs: [Fix.ref(.inboxItem, 1), Fix.ref(.inboxItem, 2)])
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("inbox_item:1")
        let waiting = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [card]), hidden: hidden).groups.first)
        XCTAssertEqual(waiting.entries.map(\.id), ["o1#inbox_item:2"])
        XCTAssertEqual(waiting.count, 1)
    }

    /// A ref row's next step follows the buttons it offers: Reply only while
    /// no reply waits, an idea's verdicts, Done, else Open.
    func testThreadNextStepByRefKind() throws {
        let refs = [
            Fix.ref(.inboxItem, 1, reply: true),
            Fix.ref(.inboxItem, 2, reply: true) { $0.replyWaiting = true },
            Fix.ref(.idea, 3) { $0.ideaKind = "idea" },
            Fix.ref(.idea, 4) { $0.ideaKind = "note" },
            Fix.ref(.track, 5),
            Fix.ref(.planItem, 6),
            Fix.ref(.action, 7)
        ]
        let card = try Fix.artifact("o1", waiting: refs.count, group: .waiting, refs: refs)
        let entries = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [card]), expanding: ["o1"]).groups.first?.entries)
        XCTAssertEqual(entries.map(\.nextStep), [
            "Reply", "Done", "Approve, not now or reject", "Approve or reject", "Done", "Done", "Open"
        ])
        XCTAssertEqual(entries[2].symbol, "sparkles")
    }

    /// A waiting card with no ref on the wire adds a row only while it waits.
    func testFallbackRowOnlyWhileTheCardWaits() throws {
        let waits = try Fix.artifact("o1", waiting: 1, group: .waiting)
        let stale = try Fix.artifact("o2", waiting: 0, group: .waiting)
        let waiting = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [waits, stale])).groups.first)
        XCTAssertEqual(waiting.entries.map(\.id), ["o1"])
        XCTAssertEqual(waiting.count, 1)
        XCTAssertNil(waiting.entries.first?.nextStep)
    }

    // MARK: - P3a: five thread rows, then the fold

    func testWaitingForMeShowsFiveThreadsThenFold() throws {
        let feed = Fix.feed(folders: [Fix.root], cards: [try waitingForMe(threads: 8)])
        let folded = try XCTUnwrap(try model(feed).groups.first)
        XCTAssertEqual(folded.entries.map(\.id), (1...5).map { "o1#inbox_item:\($0)" })
        XCTAssertEqual(folded.folds, [InboxThreadFold(cardID: "o1", hidden: 3)])
        XCTAssertEqual(folded.count, 8)

        let open = try XCTUnwrap(try model(feed, expanding: ["o1"]).groups.first)
        XCTAssertEqual(open.entries.map(\.id), (1...8).map { "o1#inbox_item:\($0)" })
        XCTAssertEqual(open.folds, [])
        XCTAssertEqual(open.count, 8)
    }

    // MARK: - P3b: a thread row acts on its ref only

    func testThreadRowRequestsTargetTheRefRow() throws {
        let feed = Fix.feed(folders: [Fix.root], cards: [try waitingForMe(threads: 2)])
        let entries = try XCTUnwrap(try model(feed).groups.first?.entries)
        let second = try XCTUnwrap(entries.last)
        let request = try XCTUnwrap(second.refRequest(.resolve, requestID: "r1"))
        XCTAssertEqual(request.requestID, "r1")
        XCTAssertEqual(request.target, "o1")
        XCTAssertEqual(request.verb, .ref)
        XCTAssertEqual(request.params.refKind, .inboxItem)
        XCTAssertEqual(request.params.refID, 2)
        XCTAssertEqual(request.params.refVerb, .resolve)
        let snooze = try XCTUnwrap(second.refRequest(.snooze, requestID: "r2", until: "2026-11-17T09:00:00Z"))
        XCTAssertEqual(snooze.params.until, "2026-11-17T09:00:00Z")
        for verb in [RefVerb.resolve, .dismiss, .snooze, .done] {
            for entry in entries {
                let sent = try XCTUnwrap(entry.refRequest(verb, requestID: "x"))
                XCTAssertEqual(sent.verb, .ref, "an exploded row never sends the card's own done or dismiss")
            }
        }
        // A card-level entry has no ref to act on.
        let approval = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [try Fix.approval("a5", folder: 1)])).groups.first?.entries.first)
        XCTAssertNil(approval.refRequest(.resolve, requestID: "x"))
    }

    // MARK: - P4: approvals, reminders, then the rest

    /// P4 across folders: Go ranks waiting cards within one folder and
    /// `compose` lays the folders out root first, so All meets the ranks only
    /// here. A feed as `compose` builds it (the root's Waiting for me, then
    /// Needs approval's approval and recipe reminder, then an owner folder's
    /// approval and waiting card) lists approvals, then reminders, then the
    /// rest, each rank in the feed's order.
    func testWaitingPartitionsAcrossFolders() throws {
        var recipe = try Fix.artifact("o102", folder: 2, unread: true, waiting: 1, group: .waiting)
        recipe.automation?.builtinID = "needs-approval"
        let feed = Fix.feed(folders: [Fix.root, Self.approvals, Fix.folder(10, position: 1)], cards: [
            try waitingForMe("o1", folder: 1, threads: 2),
            try Fix.approval("a5", folder: 2),
            recipe,
            try Fix.approval("a6", folder: 10),
            try waitingForMe("o10", folder: 10, threads: 1)
        ])
        XCTAssertEqual(ids(try model(feed), .waiting), [
            "a5", "a6", "o102", "o1#inbox_item:1", "o1#inbox_item:2", "o10#inbox_item:1"
        ])
    }

    /// A card with a waiting message the owner's rules raise comes before the
    /// rest under All, from whatever folder, and after the approvals.
    func testWaitingRaisedCardComesFirstAcrossFolders() throws {
        var raised = try waitingForMe("o10", folder: 10, threads: 1)
        raised.refFacts[0].top = true
        let feed = Fix.feed(folders: [Fix.root, Self.approvals, Fix.folder(10, position: 1)], cards: [
            try waitingForMe("o1", folder: 1, threads: 1), try Fix.approval("a5", folder: 2), raised
        ])
        XCTAssertEqual(ids(try model(feed), .waiting), ["a5", "o10#inbox_item:1", "o1#inbox_item:1"])
    }

    /// Needs approval keeps Go's own order, natives above the recipe's cards
    /// (`approvalCards`, APPROVAL-01): a native due reminder listed before a
    /// recipe-backed action stays first there; only All partitions.
    func testNeedsApprovalKeepsTheFeedOrder() throws {
        var action = try Fix.artifact("o101", folder: 2, unread: true, waiting: 1, group: .waiting)
        action.automation?.builtinID = "needs-approval"
        action.approval = try XCTUnwrap(try Fix.approval().approval)
        let feed = Fix.feed(folders: [Fix.root, Self.approvals], cards: [try Fix.reminder("r1", folder: 2), action])
        XCTAssertEqual(ids(try model(feed, filter: .needsApproval), .waiting), ["r1", "o101"])
        XCTAssertEqual(ids(try model(feed, filter: .folder(2)), .waiting), ["r1", "o101"])
        XCTAssertEqual(ids(try model(feed), .waiting), ["o101", "r1"], "All partitions across folders (P4)")
    }

    /// Home switches §1 "The split": a row the Needs approval recipe draws is
    /// aged by its proposal's `created_at` (the stamp of the action ref Go
    /// names in `Approval.actionID`), never by its artifact's write, which
    /// every redraw moves forward. Both directions: a fresh artifact over a
    /// 40-day proposal reads 40 days old, an old artifact over a fresh
    /// proposal reads fresh; a card without that ref keeps its own stamp.
    func testRecipeApprovalIsStampedByItsAction() throws {
        func recipe(_ id: String, artifact: String, action: String, older: Int) throws -> Card {
            var card = try Fix.artifact(
                id, folder: 2, stamp: artifact, unread: true, waiting: 1, waitingOlder: older, group: .waiting,
                refs: [Fix.ref(.inboxItem, 7), Fix.ref(.action, Int64(id.dropFirst()) ?? 0) { $0.stamp = action }]
            )
            card.automation?.builtinID = "needs-approval"
            card.approval = try XCTUnwrap(try Fix.approval().approval)
            card.approval?.actionID = Int64(id.dropFirst())
            return card
        }
        let stale = try recipe("o41", artifact: "2026-11-16T11:00:00Z", action: "2026-10-07T12:00:00Z", older: 1)
        let fresh = try recipe("o42", artifact: "2026-10-07T12:00:00Z", action: "2026-11-16T11:00:00Z", older: 0)
        var unnamed = try recipe("o43", artifact: "2026-11-15T12:00:00Z", action: "2026-10-07T12:00:00Z", older: 0)
        unnamed.approval?.actionID = nil
        let list = try model(Fix.feed(folders: [Fix.root, Self.approvals], cards: [stale, fresh, unnamed]))
        let waiting = try XCTUnwrap(list.groups.first { $0.group == .waiting })
        let all = waiting.entries + (waiting.olderFold?.entries ?? [])
        let byID = Dictionary(all.map { ($0.id, $0) }) { first, _ in first }
        let staleRow = try XCTUnwrap(byID["o41"])
        let freshRow = try XCTUnwrap(byID["o42"])
        XCTAssertEqual(staleRow.stamp, try Fix.date("2026-10-07T12:00:00Z"))
        XCTAssertTrue(staleRow.meta.hasSuffix("40 d"), staleRow.meta)
        XCTAssertEqual(freshRow.stamp, try Fix.date("2026-11-16T11:00:00Z"))
        XCTAssertTrue(freshRow.meta.hasSuffix("1 h"), freshRow.meta)
        XCTAssertEqual(byID["o43"]?.stamp, try Fix.date("2026-11-15T12:00:00Z"), "no named ref: the card's stamp")
    }

    /// Go's root order (`TestFeed_RootOrderGroupThenKindThenStamp`: a1, o102,
    /// r1, o1) is kept; the Needs approval recipe's card drawing a due
    /// reminder (an artifact with a reminder ref, no proposal and no kind of
    /// its own) reads as a reminder, its time the output's age, never a due
    /// time; a native reminder keeps its due time.
    func testGoOrderKeptAndRecipeReminderReadsAsAReminder() throws {
        var recipe = try Fix.artifact(
            "o102", stamp: "2026-11-16T11:40:00Z", unread: true, waiting: 1, group: .waiting, refs: [Fix.ref(.reminder, 2)]
        )
        recipe.automation?.builtinID = "needs-approval"
        recipe.title = "Recipe due"
        let feed = Fix.feed(folders: [Fix.root], cards: [
            try Fix.approval("a1", folder: 1), recipe, try Fix.reminder("r1"), try waitingForMe(threads: 1)
        ])
        let entries = try XCTUnwrap(try model(feed).groups.first?.entries)
        XCTAssertEqual(entries.map(\.id), ["a1", "o102", "r1", "o1#inbox_item:1"])
        XCTAssertEqual(entries[1].symbol, "clock")
        XCTAssertEqual(entries[1].nextStep, "Done")
        XCTAssertEqual(entries[1].detail, "reminder")
        XCTAssertEqual(entries[1].meta, "20 min", "the output's write, as an age")
        XCTAssertEqual(entries[2].meta, "today 4:00 PM", "a native reminder's due time")
        XCTAssertNil(entries[1].refKey, "a reminder is one row, not an exploded ref")
    }

    /// Home switches §1 "The split": a reminder the Needs approval recipe
    /// draws is aged by its `remind_at` (the stamp of its reminder ref, Go's
    /// `approvalStamp`), never by its artifact's write. A redrawn reminder
    /// due 10 days ago sits under Older reading "10 d"; without a ref stamp
    /// the card's stamp stands.
    func testRecipeReminderIsStampedByItsRemindAt() throws {
        func recipe(_ id: String, remindAt: String, older: Int) throws -> Card {
            var card = try Fix.artifact(
                id, stamp: "2026-11-16T11:00:00Z", unread: true, waiting: 1, waitingOlder: older, group: .waiting,
                refs: [Fix.ref(.reminder, Int64(id.dropFirst()) ?? 0) { $0.stamp = remindAt }]
            )
            card.automation?.builtinID = "needs-approval"
            return card
        }
        let stale = try recipe("o51", remindAt: "2026-11-06T12:00:00Z", older: 1)
        let unstamped = try recipe("o52", remindAt: "", older: 0)
        let list = try model(Fix.feed(folders: [Fix.root], cards: [stale, unstamped]))
        let waiting = try XCTUnwrap(list.groups.first { $0.group == .waiting })
        let staleRow = try XCTUnwrap(waiting.olderFold?.entries.first { $0.id == "o51" }, "Go's flag puts it under Older")
        XCTAssertEqual(staleRow.stamp, try Fix.date("2026-11-06T12:00:00Z"))
        XCTAssertTrue(staleRow.meta.hasSuffix("10 d"), staleRow.meta)
        let unstampedRow = try XCTUnwrap(waiting.entries.first { $0.id == "o52" })
        XCTAssertEqual(unstampedRow.stamp, try Fix.date("2026-11-16T11:00:00Z"), "no ref stamp: the card's")
    }

    /// A recipe card with neither a reminder ref nor a proposal (Go's
    /// `TestNeedsApproval_MixedOrderMatchesSwift` o102) is a reminder by
    /// construction (Go's `approvalCard`): a reminder row and rank, its age,
    /// and no Done, since no ref names what Done would act on.
    func testRecipeCardWithoutAReminderFactIsAReminderRow() throws {
        var recipe = try Fix.artifact("o102", stamp: "2026-11-16T11:00:00Z", unread: true, waiting: 1, group: .waiting)
        recipe.automation?.builtinID = "needs-approval"
        let feed = Fix.feed(folders: [Fix.root], cards: [try waitingForMe(threads: 1), recipe])
        let entries = try XCTUnwrap(try model(feed).groups.first?.entries)
        XCTAssertEqual(entries.map(\.id), ["o102", "o1#inbox_item:1"])
        XCTAssertEqual(entries[0].style, .ask)
        XCTAssertEqual(entries[0].symbol, "clock")
        XCTAssertEqual(entries[0].meta, "1 h")
        XCTAssertNil(entries[0].nextStep)
    }

    /// Done or Snooze on a reminder hides its ref row (`reminder:<id>`) on
    /// `ok`: the reminder leaves the list and the count at once.
    func testHiddenReminderLeavesTheListAndTheCount() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("reminder:9")
        let feed = Fix.feed(folders: [Fix.root], cards: [try Fix.reminder("r1"), try Fix.approval("a5", folder: 1)])
        let waiting = try XCTUnwrap(try model(feed, hidden: hidden).groups.first)
        XCTAssertEqual(waiting.entries.map(\.id), ["a5"])
        XCTAssertEqual(waiting.count, 1)
    }

    // MARK: - Filters

    func testFilterWaitingForMe() throws {
        let messages = try Fix.legacy("messages", kind: .messages)
        let feed = Fix.feed(folders: [Fix.root, Self.approvals, Fix.folder(10, position: 1)], cards: [
            try Fix.approval("a5", folder: 2),
            try waitingForMe("o1", folder: 10, threads: 1),
            try Fix.artifact("t1", group: .today),
            messages
        ])
        var other = feed.cards[2]
        other.automation?.builtinID = "morning-brief"
        let list = try model(Fix.feed(folders: feed.folders, cards: [feed.cards[0], feed.cards[1], other, messages]), filter: .waitingForMe)
        XCTAssertEqual(list.title, "Waiting for me")
        XCTAssertEqual(list.groups.flatMap { $0.entries.map(\.cardID) }, ["o1", "messages"])
    }

    func testFilterFolderNarrows() throws {
        let team = Folder(
            id: 10, kind: .owner, slug: "team", title: "Team", icon: "", parentID: 1,
            position: 1, hidden: false, ownHidden: false, count: 2, waiting: 1, waitingOlder: 0
        )
        let feed = Fix.feed(folders: [Fix.root, team, Fix.folder(11, position: 2)], cards: [
            try waitingForMe("w10", folder: 10, threads: 1),
            try Fix.artifact("t10", folder: 10, group: .today),
            try Fix.artifact("e10", folder: 10, group: .earlier),
            try Fix.artifact("t11", folder: 11, group: .today),
            try Fix.artifact("t1", folder: 1, group: .today)
        ])
        let list = try model(feed, filter: .folder(10))
        XCTAssertEqual(list.title, "Team")
        XCTAssertEqual(list.groups.map { $0.entries.map(\.cardID) }, [["w10"], ["t10"], ["e10"]])
    }

    func testFilterNeedsApproval() throws {
        let feed = Fix.feed(folders: [Fix.root, Self.approvals], cards: [
            try Fix.approval("a5", folder: 2),
            try Fix.approval("a6", folder: 1),
            try Fix.artifact("t1", group: .today)
        ])
        let list = try model(feed, filter: .needsApproval)
        XCTAssertEqual(list.title, "Needs approval")
        XCTAssertEqual(list.groups.flatMap { $0.entries.map(\.id) }, ["a5"])
    }

    // MARK: - Row words

    /// A pending save_automation's row opens its draft (Open Draft): its step reads "Review", never a decision.
    func testSaveAutomationRowReadsReview() throws {
        let card = try Fix.approval("a6", folder: 1) { $0.tool = "save_automation" }
        let entry = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [card])).groups.first?.entries.first)
        XCTAssertEqual(entry.nextStep, "Review")
        XCTAssertFalse(entry.canDecideInline, "never decided from its row")
    }

    func testApprovalRowWords() throws {
        let card = try Fix.approval("a5", folder: 1) {
            $0.title = "Create target “Upgrade SDK to 4.2”"
            $0.proposer = "agent"
            $0.reason = "workbench acme-api"
        }
        var aged = card
        aged.stamp = "2026-11-16T11:48:00Z"
        let entry = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [aged])).groups.first?.entries.first)
        XCTAssertEqual(entry.id, "a5")
        XCTAssertNil(entry.refKey)
        XCTAssertEqual(entry.title, "Create target “Upgrade SDK to 4.2”")
        XCTAssertEqual(entry.meta, "agent · 12 min")
        XCTAssertEqual(entry.nextStep, "Approve or reject")
        XCTAssertEqual(entry.detail, "workbench acme-api")
        XCTAssertEqual(entry.symbol, "checkmark.circle")
        XCTAssertEqual(entry.tint, .amber)
        XCTAssertEqual(entry.statusTone, .amber)
        XCTAssertTrue(entry.canDecideInline)
        XCTAssertNil(entry.status)
    }

    func testConfluenceEditHasNoInlineDecision() throws {
        let card = try Fix.approval("a5", folder: 1) { $0.tool = "edit_confluence_page" }
        let entry = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [card])).groups.first?.entries.first)
        XCTAssertFalse(entry.canDecideInline)
        XCTAssertEqual(entry.nextStep, "Review the edit")
    }

    func testConnectorCallHasNoInlineDecision() throws {
        let card = try Fix.approval("a5", folder: 1) { $0.tool = "claude_ai_connector_call"; $0.toolClass = "connector_call" }
        let entry = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [card])).groups.first?.entries.first)
        XCTAssertFalse(entry.canDecideInline)
        XCTAssertEqual(entry.nextStep, "Review the edit")
    }

    /// A failed action waits (Go's `AwaitingOwnerClause`) but is no pending
    /// decision: it offers Retry, as `InboxApprovalModel` does, never an
    /// inline Approve; a superseded one has no Retry.
    func testFailedActionOffersRetryNotADecision() throws {
        let failed = try Fix.approval("a5", folder: 1) {
            $0.tool = "create_target"
            $0.status = "failed"
            $0.error = "workbench gone"
        }
        let superseded = try Fix.approval("a6", folder: 1) {
            $0.status = "failed"
            $0.superseded = true
        }
        let entries = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [failed, superseded])).groups.first?.entries)
        XCTAssertEqual(entries.map(\.nextStep), ["Retry", nil])
        XCTAssertEqual(entries.map(\.canDecideInline), [false, false])
        XCTAssertEqual(
            InboxApprovalModel(card: failed, platform: .mac, grants: .all).canRetry, true,
            "the card's own decision row offers the same Retry"
        )
    }

    /// A connector call is applied by its session: once failed it is never
    /// retried, and one whose session ended mid-call waits for the owner's
    /// Dismiss (`ConnectorCallProposal.awaitsDismissal`).
    func testFailedConnectorCallIsDismissedNotRetried() throws {
        let unknown = try Fix.approval("a5", folder: 1) {
            $0.tool = "claude_ai_connector_call"
            $0.toolClass = "connector_call"
            $0.status = "failed"
            $0.error = "session ended while the call ran; outcome unknown"
        }
        let other = try Fix.approval("a6", folder: 1) {
            $0.tool = "claude_ai_connector_call"
            $0.toolClass = "connector_call"
            $0.status = "failed"
            $0.error = "stopped"
        }
        let entries = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [unknown, other])).groups.first?.entries)
        XCTAssertEqual(entries.map(\.nextStep), ["Dismiss", nil])
        XCTAssertEqual(entries.map(\.canDecideInline), [false, false])
    }

    /// A failed propose_inbox_route is never retried (Go `Tool.NoRetry`): its step is Dismiss.
    func testFailedRouteIsDismissedNotRetried() throws {
        let route = try Fix.approval("a5", folder: 1) {
            $0.tool = "propose_inbox_route"
            $0.status = "failed"
            $0.error = "the Inbox menu changed — reload it and try again"
        }
        let entries = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [route])).groups.first?.entries)
        XCTAssertEqual(entries.map(\.nextStep), ["Dismiss"])
    }

    func testReminderRowWords() throws {
        let entry = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [try Fix.reminder("r1")])).groups.first?.entries.first)
        XCTAssertEqual(entry.id, "r1")
        XCTAssertNil(entry.refKey, "a reminder is one card entry, not an exploded row")
        XCTAssertEqual(entry.title, "Call the contractor")
        XCTAssertEqual(entry.meta, "today 4:00 PM")
        XCTAssertEqual(entry.nextStep, "Done")
        XCTAssertEqual(entry.detail, "reminder")
        XCTAssertEqual(entry.symbol, "clock")
        XCTAssertFalse(entry.canDecideInline)
        // A reminder due on another day names its day.
        let due = try Fix.reminder("r2", stamp: "2026-11-18T09:30:00Z")
        let later = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [due])).groups.first?.entries.first)
        XCTAssertEqual(later.meta, "Nov 18, 9:30 AM")
    }

    func testDotWaitingStaysAmberWhenRead() throws {
        var approval = try Fix.approval("a5", folder: 1)
        approval.unread = false
        let feed = Fix.feed(folders: [Fix.root], cards: [
            approval,
            try Fix.artifact("t1", unread: true, group: .today),
            try Fix.artifact("t2", unread: false, group: .today)
        ])
        let list = try model(feed)
        XCTAssertEqual(list.groups.map { $0.entries.map(\.dot) }, [[.waiting], [.unread, .read]])
    }

    func testBriefRow() throws {
        let history = (1...40).map { BriefDay(date: "2026-10-\($0)", stamp: "", unread: false, title: "Your day") }
        // The detail is Go's day title, never counted here: the items below
        // would count otherwise.
        let brief = try Fix.legacy("brief-2026-11-16", kind: .morningBrief) {
            $0.title = "Morning brief"
            $0.legacy?.history = history
            $0.legacy?.dayTitle = "3 meetings · 2 urgent"
            $0.legacy?.items = [Self.planItem(1, stamp: "2026-11-16T10:00:00Z")]
        }
        let entry = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [brief])).groups.first?.entries.first)
        XCTAssertEqual(entry.style, .session)
        XCTAssertEqual(entry.symbol, "sun.max")
        XCTAssertEqual(entry.status, "Daily brief")
        XCTAssertEqual(entry.statusTone, .blue)
        XCTAssertEqual(entry.detail, "3 meetings · 2 urgent")
        XCTAssertEqual(entry.historyLink, "30 days")
        XCTAssertEqual(entry.meta, "08:00")
        XCTAssertNil(entry.nextStep)
    }

    func testBriefHistoryLink() throws {
        func link(_ n: Int) throws -> String? {
            let days = (0..<n).map { BriefDay(date: "2026-11-\($0 + 1)", stamp: "", unread: false, title: "Your day") }
            let brief = try Fix.legacy("brief", kind: .morningBrief) { $0.legacy?.history = days }
            return try model(Fix.feed(folders: [Fix.root], cards: [brief])).groups.first?.entries.first?.historyLink
        }
        XCTAssertNil(try link(0), "never \"0 days\"")
        XCTAssertEqual(try link(1), "1 day")
        XCTAssertEqual(try link(6), "6 days")
        XCTAssertEqual(try link(30), "30 days")
        XCTAssertEqual(try link(31), "30 days")
    }

    func testWatchmanRow() throws {
        let watchman = try Fix.legacy("watchman", kind: .watchman, stamp: "2026-11-16T07:10:00Z") {
            $0.title = "Watchman"
            $0.sourceLine = "Tonight · 4 decided · 1 unsure"
        }
        let entry = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [watchman])).groups.first?.entries.first)
        XCTAssertEqual(entry.symbol, "eye")
        XCTAssertEqual(entry.tint, .purple)
        XCTAssertEqual(entry.status, "Journal")
        XCTAssertEqual(entry.statusTone, .purple)
        XCTAssertEqual(entry.detail, "Tonight · 4 decided · 1 unsure")
        XCTAssertNil(entry.historyLink, "no field carries Watchman's nights (P5)")
    }

    func testReadAndUnreadSessionRows() throws {
        let ideas = try Fix.legacy("ideas", kind: .ideas, unread: false) {
            $0.title = "Idea finder"
            $0.preview = "10 to judge"
        }
        let tracks = try Fix.legacy("tracks", kind: .tracks) {
            $0.preview = "2 unread"
            $0.legacy?.items = [Self.trackItem(1, "acme 2.0 release review"), Self.trackItem(2, "Q1 budget")]
        }
        var artifact = try Fix.artifact("t1", unread: true, group: .today)
        artifact.sourceLine = "Weekly digest"
        artifact.preview = "Three threads moved this week."
        let entries = try XCTUnwrap(try model(Fix.feed(folders: [Fix.root], cards: [ideas, tracks, artifact])).groups.first?.entries)
        XCTAssertEqual(entries.map(\.status), ["Read", "2 unread", "Weekly digest"])
        XCTAssertEqual(entries.map(\.statusTone), [.tertiary, .blue, .blue])
        XCTAssertEqual(entries.map(\.detail), ["10 to judge", "acme 2.0 release review · Q1 budget", "Three threads moved this week."])
        XCTAssertEqual(entries.map(\.symbol), ["sparkles", "bolt", "bolt"])
    }

    // MARK: - Groups: Go's field, and the stamp only for an older tower

    /// The model reads `Card.group` as Go sets it and never re-derives it:
    /// a card Go grouped `earlier` stays there even with today's stamp. The
    /// list moves from Today to Earlier at midnight because the feed is
    /// rebuilt: on the Mac by the Inbox's 30 s poll while it is on screen and
    /// a fresh read on entering the Inbox, on the phone by the hub's 60 s
    /// full diff, which rebuilds `group` past midnight.
    func testGroupFollowsTheCardsGroupField() throws {
        let card = try Fix.artifact("o1", stamp: "2026-11-16T11:00:00Z", group: .today)
        XCTAssertEqual(ids(try model(Fix.feed(folders: [Fix.root], cards: [card])), .today), ["o1"])
        var rebuilt = card
        rebuilt.group = .earlier
        let list = try model(Fix.feed(folders: [Fix.root], cards: [rebuilt]))
        XCTAssertEqual(ids(list, .today), [])
        XCTAssertEqual(ids(list, .earlier), ["o1"])
    }

    func testUnknownGroupFallsBackToTheStamp() throws {
        let cards = [
            try Fix.artifact("today", stamp: "2026-11-16T09:00:00Z", group: CardGroup(rawValue: "")),
            try Fix.artifact("earlier", stamp: "2026-11-14T09:00:00Z", group: CardGroup(rawValue: "")),
            try Fix.artifact("newer", stamp: "2026-11-16T09:00:00Z", group: .unknown("pinned")),
            try Fix.artifact("blank", stamp: "", group: CardGroup(rawValue: "")),
            try Fix.artifact("waits", stamp: "2026-11-14T09:00:00Z", waiting: 1, group: CardGroup(rawValue: ""), refs: [Fix.ref(.inboxItem, 3)])
        ]
        let list = try model(Fix.feed(folders: [Fix.root], cards: cards))
        XCTAssertEqual(ids(list, .waiting), ["waits#inbox_item:3"])
        XCTAssertEqual(ids(list, .today), ["today", "newer"])
        XCTAssertEqual(ids(list, .earlier), ["earlier", "blank"])
    }

    func testMissingGroupOnTheWireFallsBackToTheStamp() throws {
        // An older tower sends neither `group` nor `waiting`.
        var json = try XCTUnwrap(
            try JSONSerialization.jsonObject(with: JSONEncoder().encode(try Fix.artifact("o1", stamp: "2026-11-16T09:00:00Z"))) as? [String: Any]
        )
        json["group"] = nil
        json["waiting"] = nil
        let card = try JSONDecoder().decode(Card.self, from: JSONSerialization.data(withJSONObject: json))
        XCTAssertEqual(card.group, CardGroup(rawValue: ""))
        XCTAssertEqual(ids(try model(Fix.feed(folders: [Fix.root], cards: [card])), .today), ["o1"])
    }

    /// An older tower sends neither `group` nor `waiting`: an open approval
    /// and a due reminder still wait, each as 1.
    func testMissingFieldsOnTheWireRecoverWaiting() throws {
        func older(_ card: Card) throws -> Card {
            var json = try XCTUnwrap(try JSONSerialization.jsonObject(with: JSONEncoder().encode(card)) as? [String: Any])
            json["group"] = nil
            json["waiting"] = nil
            return try JSONDecoder().decode(Card.self, from: JSONSerialization.data(withJSONObject: json))
        }
        var approval = try older(try Fix.approval("a5", folder: 1))
        approval.stamp = "2026-11-14T09:00:00Z"
        let reminder = try older(try Fix.reminder("r1", stamp: "2026-11-14T16:00:00Z"))
        let settled = try older(try Fix.approval("a7", folder: 1) { $0.status = "approved" })
        // Go never makes Messages or Idea finder wait, whatever refs they carry.
        let messages = try older(try Fix.legacy("messages", kind: .messages, stamp: "2026-11-16T09:00:00Z") {
            $0.refFacts = [Fix.ref(.inboxItem, 5)]
        })
        let ideas = try older(try Fix.legacy("ideas", kind: .ideas, stamp: "2026-11-14T09:00:00Z") {
            $0.refFacts = [Fix.ref(.idea, 6)]
        })
        XCTAssertEqual(approval.waiting, 0)
        let list = try model(Fix.feed(folders: [Fix.root], cards: [approval, reminder, settled, messages, ideas]))
        let waiting = try XCTUnwrap(list.groups.first { $0.group == .waiting })
        XCTAssertEqual(waiting.entries.map(\.id), ["a5", "r1"])
        XCTAssertEqual(waiting.count, 2)
        XCTAssertEqual(ids(list, .today), ["a7", "messages"])
        XCTAssertEqual(ids(list, .earlier), ["ideas"])
    }

    /// The stamp fallback across a day change: a card from yesterday 23:59
    /// is Today while "now" is still yesterday and Earlier once "now" is
    /// today, by the injected clock and zone (never wall-clock time).
    func testStampFallbackAcrossADayChange() throws {
        let card = try Fix.artifact("o1", stamp: "2026-11-15T22:59:00Z", group: CardGroup(rawValue: ""))
        let feed = Fix.feed(folders: [Fix.root], cards: [card])
        // 22:59 UTC is 23:59 in Berlin on the 15th.
        let before = try model(feed, now: "2026-11-15T22:59:30Z", zone: "Europe/Berlin")
        XCTAssertEqual(ids(before, .today), ["o1"])
        let after = try model(feed, now: "2026-11-15T23:00:30Z", zone: "Europe/Berlin")
        XCTAssertEqual(ids(after, .today), [])
        XCTAssertEqual(ids(after, .earlier), ["o1"])
    }

    // MARK: - The phone's cut

    func testWaitingMoreLineFromFolderMore() throws {
        let more = [
            FolderMore(folderID: 1, count: 15, group: "", waiting: 10, waitingOlder: 0),
            FolderMore(folderID: 1, count: 9, group: "earlier", waiting: 0, waitingOlder: 0)
        ]
        let feed = Fix.feed(folders: [Fix.root], more: more)
        XCTAssertEqual(try model(feed, platform: .phone).waitingMoreLine, "10 more waiting — open on the Mac")
        XCTAssertNil(try model(feed, platform: .mac).waitingMoreLine, "the Mac reads with no limit")
        let noneWaiting = Fix.feed(folders: [Fix.root], more: [FolderMore(folderID: 1, count: 15, group: "", waiting: 0, waitingOlder: 0)])
        XCTAssertNil(try model(noneWaiting, platform: .phone).waitingMoreLine)
        // A hidden folder's cut never reaches the line.
        let hiddenCut = Fix.feed(
            folders: [Fix.root, Fix.folder(10, hidden: true)], more: [FolderMore(folderID: 10, count: 3, group: "", waiting: 3, waitingOlder: 0)]
        )
        XCTAssertNil(try model(hiddenCut, platform: .phone).waitingMoreLine)
    }

    /// Waiting for me cannot name the cut cards: a line with no count while
    /// any shown folder had waiting cards cut (anti-goal: nothing that waits
    /// vanishes silently).
    func testWaitingForMeCutLineHasNoCount() throws {
        let cut = Fix.feed(folders: [Fix.root, Fix.folder(10)], more: [FolderMore(folderID: 10, count: 4, group: "", waiting: 2, waitingOlder: 0)])
        XCTAssertEqual(try model(cut, filter: .waitingForMe, platform: .phone).waitingMoreLine, "More waiting items not shown — open on the Mac")
        XCTAssertNil(try model(cut, filter: .waitingForMe, platform: .mac).waitingMoreLine)
        let earlierOnly = Fix.feed(folders: [Fix.root], more: [FolderMore(folderID: 1, count: 9, group: "earlier", waiting: 0, waitingOlder: 0)])
        XCTAssertNil(try model(earlierOnly, filter: .waitingForMe, platform: .phone).waitingMoreLine)
    }

    func testCardsHiddenOnOKAreLeftOut() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("a5")
        let feed = Fix.feed(folders: [Fix.root], cards: [try Fix.approval("a5", folder: 1), try Fix.artifact("t1")])
        XCTAssertEqual(try model(feed, hidden: hidden).groups.flatMap { $0.entries.map(\.id) }, ["t1"])
    }

    // MARK: - Entry age and the Older fold (Home switches §8, D13)

    private static let olderStamp = "2026-11-02T09:00:00Z"

    private func waitingGroup(_ list: InboxListModel) -> InboxListGroup? {
        list.groups.first { $0.group == .waiting }
    }

    private func foldIDs(_ list: InboxListModel) -> [String]? {
        waitingGroup(list)?.olderFold?.entries.map(\.id)
    }

    /// A pending approval whose whole waiting is older than 7 days.
    private func olderApproval(_ id: String, folder: Int64 = 2) throws -> Card {
        var card = try Fix.approval(id, folder: folder)
        card.waitingOlder = card.waiting
        card.stamp = Self.olderStamp
        return card
    }

    /// A thread ref, older than 7 days when `older`.
    private func thread(_ id: Int64, older: Bool) -> RefFacts {
        Fix.ref(.inboxItem, id, reply: true) {
            $0.title = "Colleague \(id) · #release-acme"
            $0.triggerType = "mention"
            $0.older = older
            $0.stamp = older ? Self.olderStamp : "2026-11-16T11:00:00Z"
        }
    }

    /// A Waiting for me card with `new` new and `older` older thread rows (refs 1...new+older, new first).
    private func mixed(_ id: String = "o1", folder: Int64 = 1, new: Int, older: Int) throws -> Card {
        let refs = (0..<(new + older)).map { i in thread(Int64(i + 1), older: i >= new) }
        return try Fix.artifact(id, folder: folder, unread: true, waiting: new + older, waitingOlder: older, group: .waiting, refs: refs)
    }

    func testEntriesCarryOlderAndStamp() throws {
        var approval = try Fix.approval("a5")
        approval.waitingOlder = 1
        approval.stamp = "2026-11-20T09:00:00Z"
        let card = try Fix.artifact("o1", waiting: 1, group: .waiting, refs: [
            Fix.ref(.inboxItem, 4) {
                $0.older = false
                $0.stamp = "2026-11-15T09:00:00Z"
            }
        ])
        let feed = Fix.feed(folders: [Fix.root, Self.approvals], cards: [approval, card])
        let row = try XCTUnwrap(try model(feed, filter: .needsApproval).groups.first?.entries.first)
        XCTAssertTrue(row.older)
        XCTAssertEqual(row.stamp, try Fix.date("2026-11-20T09:00:00Z"))
        let threadRow = try XCTUnwrap(waitingGroup(try model(feed))?.entries.first { $0.id == "o1#inbox_item:4" })
        XCTAssertFalse(threadRow.older)
        XCTAssertEqual(threadRow.stamp, try Fix.date("2026-11-15T09:00:00Z"))
    }

    func testEntryWithoutStampHasNilStamp() throws {
        var approval = try Fix.approval("a5")
        approval.stamp = ""
        var garbled = try Fix.approval("a6")
        garbled.stamp = "yesterday"
        let refRow = try Fix.artifact("o1", waiting: 1, group: .waiting, refs: [Fix.ref(.inboxItem, 4)])
        let feed = Fix.feed(folders: [Fix.root, Self.approvals], cards: [approval, garbled, refRow])
        let rows = try XCTUnwrap(waitingGroup(try model(feed))?.entries)
        XCTAssertEqual(rows.map(\.id), ["a5", "a6", "o1#inbox_item:4"])
        XCTAssertEqual(rows.map(\.stamp), [nil, nil, nil], "an empty or unparseable stamp reads as no stamp")
        XCTAssertEqual(rows.map(\.older), [false, false, false])
    }

    func testOlderFoldsUnderAllOnly() throws {
        let folders = [Fix.root, Self.approvals, Fix.folder(10, position: 1)]
        let cards = [
            try Fix.approval("a1"), try olderApproval("a2"), try mixed(folder: 10, new: 1, older: 1)
        ]
        let feed = Fix.feed(folders: folders, cards: cards)
        let all = try model(feed)
        XCTAssertEqual(ids(all, .waiting), ["a1", "o1#inbox_item:1"])
        XCTAssertEqual(foldIDs(all), ["a2", "o1#inbox_item:2"])
        let inFolder = try model(feed, filter: .folder(10))
        XCTAssertNil(waitingGroup(inFolder)?.olderFold)
        XCTAssertEqual(ids(inFolder, .waiting), ["o1#inbox_item:1", "o1#inbox_item:2"])
        let mine = try model(feed, filter: .waitingForMe)
        XCTAssertNil(waitingGroup(mine)?.olderFold)
        XCTAssertEqual(ids(mine, .waiting), ["o1#inbox_item:1", "o1#inbox_item:2"])

        // An older tower sends no flags: every row is New and nothing folds.
        let zeroed = Fix.feed(folders: folders, cards: cards.map { card in
            var card = card
            card.waitingOlder = 0
            card.refFacts = card.refFacts.map { ref in
                var ref = ref
                ref.older = false
                return ref
            }
            return card
        })
        for filter in [InboxListFilter.all, .needsApproval, .waitingForMe, .folder(10)] {
            XCTAssertNil(waitingGroup(try model(zeroed, filter: filter))?.olderFold, "\(filter)")
        }
        XCTAssertEqual(ids(try model(zeroed), .waiting), ["a1", "a2", "o1#inbox_item:1", "o1#inbox_item:2"])

        // The next read marks a New row older: it moves into the fold.
        let aged = Fix.feed(folders: folders, cards: [try Fix.approval("a1"), try olderApproval("a2"), try mixed(folder: 10, new: 0, older: 2)])
        XCTAssertEqual(ids(try model(aged), .waiting), ["a1"])
        XCTAssertEqual(foldIDs(try model(aged)), ["a2", "o1#inbox_item:1", "o1#inbox_item:2"])
    }

    /// APPROVAL-01: Needs approval draws every open approval on screen.
    func testNeedsApprovalNeverFolds() throws {
        let feed = Fix.feed(folders: [Fix.root, Self.approvals], cards: [
            try olderApproval("a1"), try Fix.approval("a2"), try olderApproval("a3")
        ])
        let list = try model(feed, filter: .needsApproval)
        XCTAssertEqual(ids(list, .waiting), ["a1", "a2", "a3"])
        XCTAssertNil(waitingGroup(list)?.olderFold)
    }

    func testHeaderCountsEverythingAsToday() throws {
        let feed = Fix.feed(folders: [Fix.root], cards: [try mixed(new: 3, older: 4)])
        for filter in [InboxListFilter.all, .waitingForMe, .folder(1)] {
            XCTAssertEqual(waitingGroup(try model(feed, filter: filter))?.count, 7, "\(filter)")
        }
        XCTAssertEqual(waitingGroup(try model(feed))?.olderFold?.count, 4)
    }

    /// The Mac reads with no limit: with nothing hidden, M is Go's sum.
    func testFoldEqualsGoSumWhenNothingHidden() throws {
        let feed = try olderFeed()
        let root = InboxRootModel(feed: feed, platform: .mac)
        let goSum = root.badge - root.newBadge
        XCTAssertEqual(goSum, 3)
        XCTAssertEqual(waitingGroup(try model(feed))?.olderFold?.count, goSum)
    }

    /// A row hidden on this device leaves M; Go's sum never sees the hide.
    func testFoldCountLeavesOutHiddenRows() throws {
        let feed = try olderFeed()
        var hidden = InboxHiddenRows()
        hidden.hideOnOK(InboxRefRowModel.key(thread(3, older: true)))
        let fold = try XCTUnwrap(waitingGroup(try model(feed, hidden: hidden))?.olderFold)
        XCTAssertEqual(fold.count, 2)
        XCTAssertEqual(fold.entries.map(\.id), ["a2", "o1#inbox_item:2"])
        let root = InboxRootModel(feed: feed, platform: .mac)
        XCTAssertEqual(root.badge - root.newBadge, 3)
    }

    /// One older approval in Needs approval and a card in folder 10 with one
    /// new and two older thread rows; the folders carry Go's sums.
    private func olderFeed() throws -> Feed {
        Fix.feed(
            folders: [
                Fix.root, Fix.folder(2, kind: .approvals, count: 1, waiting: 1, waitingOlder: 1),
                Fix.folder(10, position: 1, count: 1, waiting: 3, waitingOlder: 2)
            ],
            cards: [try olderApproval("a2"), try mixed(folder: 10, new: 1, older: 2)]
        )
    }

    func testOlderFoldCountIncludesCut() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK(InboxRefRowModel.key(thread(2, older: true)))
        let feed = Fix.feed(
            folders: [Fix.root, Fix.folder(10, position: 1, hidden: true)],
            cards: [try mixed(new: 1, older: 3)],
            more: [
                FolderMore(folderID: 1, count: 2, group: "", waiting: 4, waitingOlder: 3),
                FolderMore(folderID: 10, count: 5, group: "", waiting: 5, waitingOlder: 5)
            ]
        )
        let phone = try XCTUnwrap(waitingGroup(try model(feed, platform: .phone, hidden: hidden))?.olderFold)
        XCTAssertEqual(phone.entries.count, 2, "the hidden older row is not listed; cut rows never are")
        XCTAssertEqual(phone.count, 2 + 3, "listed older rows plus the shown folders' cut older part")
        let mac = try XCTUnwrap(waitingGroup(try model(feed, platform: .mac, hidden: hidden))?.olderFold)
        XCTAssertEqual(mac.count, 2)
    }

    func testMixedCardSplitsByRow() throws {
        let feed = Fix.feed(folders: [Fix.root], cards: [try mixed(new: 2, older: 3)])
        let group = try XCTUnwrap(waitingGroup(try model(feed)))
        XCTAssertEqual(group.entries.map(\.id), ["o1#inbox_item:1", "o1#inbox_item:2"])
        XCTAssertEqual(group.olderFold?.entries.map(\.id), ["o1#inbox_item:3", "o1#inbox_item:4", "o1#inbox_item:5"])
        XCTAssertEqual(group.folds, [])

        // The thread fold counts only the rows left in place; the Older fold has no cap.
        let wide = Fix.feed(folders: [Fix.root], cards: [try mixed(new: 6, older: 7)])
        let split = try XCTUnwrap(waitingGroup(try model(wide)))
        XCTAssertEqual(split.entries.count, 5)
        XCTAssertEqual(split.folds, [InboxThreadFold(cardID: "o1", hidden: 1)])
        XCTAssertEqual(split.olderFold?.entries.count, 7)
        XCTAssertEqual(waitingGroup(try model(wide, filter: .waitingForMe))?.folds, [InboxThreadFold(cardID: "o1", hidden: 8)])
    }

    func testOnlyOlderKeepsTheGroup() throws {
        let feed = Fix.feed(folders: [Fix.root, Self.approvals], cards: [try olderApproval("a2"), try mixed(new: 0, older: 2)])
        let group = try XCTUnwrap(waitingGroup(try model(feed)))
        XCTAssertEqual(group.entries, [])
        let fold = try XCTUnwrap(group.olderFold)
        XCTAssertEqual(fold.count, 3)
        XCTAssertEqual(group.count, fold.count)
        XCTAssertGreaterThan(group.count, 0)

        // On the phone the cut's older part keeps the group even with nothing listed.
        let cutOnly = Fix.feed(folders: [Fix.root], more: [FolderMore(folderID: 1, count: 2, group: "", waiting: 2, waitingOlder: 2)])
        let phone = try XCTUnwrap(waitingGroup(try model(cutOnly, platform: .phone)))
        XCTAssertEqual(phone.entries, [])
        XCTAssertEqual(phone.olderFold?.count, 2)
        XCTAssertEqual(phone.count, 2)
        XCTAssertNil(waitingGroup(try model(cutOnly, platform: .mac)), "the Mac has no cut")
    }

    func testEmptyFoldDisappears() throws {
        let before = Fix.feed(folders: [Fix.root, Self.approvals], cards: [try Fix.approval("a1"), try olderApproval("a2")])
        XCTAssertEqual(foldIDs(try model(before)), ["a2"])
        let decided = Fix.feed(folders: [Fix.root, Self.approvals], cards: [try Fix.approval("a1")])
        let group = try XCTUnwrap(waitingGroup(try model(decided, olderOpen: true)))
        XCTAssertNil(group.olderFold)
        XCTAssertEqual(group.entries.map(\.id), ["a1"])
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("a2")
        XCTAssertNil(waitingGroup(try model(before, hidden: hidden))?.olderFold, "hidden on this device: nothing left to fold")
    }

    func testNoFoldWithoutAFeed() throws {
        let feed = Fix.feed(folders: [Fix.root], cards: [try Fix.artifact("t1", group: .today)])
        let list = try model(feed, olderOpen: true)
        XCTAssertNil(waitingGroup(list))
        XCTAssertEqual(list.groups.map(\.group), [.today])
    }

    func testOlderOpenSetsIsOpen() throws {
        let feed = try olderFeed()
        let closed = try XCTUnwrap(waitingGroup(try model(feed)))
        let open = try XCTUnwrap(waitingGroup(try model(feed, olderOpen: true)))
        XCTAssertEqual(closed.olderFold?.isOpen, false)
        XCTAssertEqual(open.olderFold?.isOpen, true)
        XCTAssertEqual(open.olderFold?.entries, closed.olderFold?.entries)
        XCTAssertEqual(open.olderFold?.count, closed.olderFold?.count)
        XCTAssertEqual(open.entries, closed.entries)
    }

    private static func planItem(_ id: Int64, stamp: String) -> LegacyItem {
        LegacyItem(
            refKind: .planItem, id: id, title: "Item \(id)", subtitle: "", preview: "", stamp: stamp, end: "",
            unread: false, high: false, stopped: false, done: false, date: "2026-11-16", older: false
        )
    }

    private static func trackItem(_ id: Int64, _ title: String) -> LegacyItem {
        LegacyItem(
            refKind: .track, id: id, title: title, subtitle: "Track", preview: "", stamp: "", end: "",
            unread: true, high: false, stopped: false, done: false, date: "", older: false
        )
    }

}
