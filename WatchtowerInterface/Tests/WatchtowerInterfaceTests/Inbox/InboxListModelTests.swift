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
        expanding: Set<String> = []
    ) throws -> InboxListModel {
        InboxListModel(
            feed: feed, filter: filter, platform: platform, hidden: hidden,
            now: try Fix.date(now ?? self.now), timeZone: try Fix.zone(zone), expanding: expanding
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
        XCTAssertEqual(entries.map(\.meta), ["Slack · 25 min", "Mail · 25 min"])
        XCTAssertEqual(entries.map(\.nextStep), ["Reply", "Done"])
        XCTAssertEqual(entries.map(\.detail), [
            "Can you look at the release review before tonight?", "Please confirm the Q1 budget by Monday"
        ])
        XCTAssertEqual(entries.map(\.symbol), ["quote.bubble", "bolt"])
        XCTAssertEqual(entries.map(\.style), [.ask, .ask])
        XCTAssertEqual(entries.map(\.canDecideInline), [false, false])
    }

    func testExplodedRowHiddenOnOKLeavesTheGroupAndItsCount() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("inbox_item:1")
        let feed = Fix.feed(folders: [Fix.root], cards: [try waitingForMe(threads: 2)])
        let waiting = try XCTUnwrap(try model(feed, hidden: hidden).groups.first)
        XCTAssertEqual(waiting.entries.map(\.id), ["o1#inbox_item:2"])
        XCTAssertEqual(waiting.count, 1)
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

    func testWaitingOrderApprovalsRemindersRest() throws {
        let feed = Fix.feed(folders: [Fix.root, Self.approvals, Fix.folder(10, position: 1)], cards: [
            try waitingForMe("o1", folder: 10, threads: 1),
            try Fix.reminder("r1"),
            try Fix.approval("a6", folder: 10),
            try waitingForMe("o2", folder: 1, threads: 1),
            try Fix.approval("a5", folder: 2),
            try Fix.reminder("r2", folder: 10)
        ])
        XCTAssertEqual(ids(try model(feed), .waiting), [
            "a6", "a5", "r1", "r2", "o1#inbox_item:1", "o2#inbox_item:1"
        ])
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
            position: 1, hidden: false, ownHidden: false, count: 2, waiting: 1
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
        let brief = try Fix.legacy("brief-2026-11-16", kind: .morningBrief) {
            $0.title = "Morning brief"
            $0.legacy?.history = history
            $0.legacy?.items = [
                Self.planItem(1, stamp: "2026-11-16T10:00:00Z"), Self.planItem(2, stamp: "2026-11-16T13:30:00Z"),
                Self.planItem(3, stamp: "2026-11-16T16:00:00Z"), Self.planItem(4, stamp: "")
            ]
            $0.legacy?.attention = [Self.attention("high"), Self.attention("high"), Self.attention("medium")]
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
        let more = [FolderMore(folderID: 1, count: 15, group: "", waiting: 10), FolderMore(folderID: 1, count: 9, group: "earlier", waiting: 0)]
        let feed = Fix.feed(folders: [Fix.root], more: more)
        XCTAssertEqual(try model(feed, platform: .phone).waitingMoreLine, "10 more waiting — open on the Mac")
        XCTAssertNil(try model(feed, platform: .mac).waitingMoreLine, "the Mac reads with no limit")
        let noneWaiting = Fix.feed(folders: [Fix.root], more: [FolderMore(folderID: 1, count: 15, group: "", waiting: 0)])
        XCTAssertNil(try model(noneWaiting, platform: .phone).waitingMoreLine)
        // A hidden folder's cut never reaches the line.
        let hiddenCut = Fix.feed(
            folders: [Fix.root, Fix.folder(10, hidden: true)], more: [FolderMore(folderID: 10, count: 3, group: "", waiting: 3)]
        )
        XCTAssertNil(try model(hiddenCut, platform: .phone).waitingMoreLine)
    }

    func testCardsHiddenOnOKAreLeftOut() throws {
        var hidden = InboxHiddenRows()
        hidden.hideOnOK("a5")
        let feed = Fix.feed(folders: [Fix.root], cards: [try Fix.approval("a5", folder: 1), try Fix.artifact("t1")])
        XCTAssertEqual(try model(feed, hidden: hidden).groups.flatMap { $0.entries.map(\.id) }, ["t1"])
    }

    private static func planItem(_ id: Int64, stamp: String) -> LegacyItem {
        LegacyItem(
            refKind: .planItem, id: id, title: "Item \(id)", subtitle: "", preview: "", stamp: stamp, end: "",
            unread: false, high: false, stopped: false, done: false, date: "2026-11-16"
        )
    }

    private static func trackItem(_ id: Int64, _ title: String) -> LegacyItem {
        LegacyItem(
            refKind: .track, id: id, title: title, subtitle: "Track", preview: "", stamp: "", end: "",
            unread: true, high: false, stopped: false, done: false, date: ""
        )
    }

    private static func attention(_ priority: String) -> LegacyAttention {
        LegacyAttention(text: "Item", reason: "", priority: priority, sourceType: "", sourceID: "")
    }
}
