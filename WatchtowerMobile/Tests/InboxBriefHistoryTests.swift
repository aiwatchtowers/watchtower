import Foundation
import WatchtowerInterface
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The brief's History on the phone (Inbox redesign spec §1 "Brief history", C7, mockup final.html §5): the 30
/// days of `legacy.history`, the 7 newest opening from their `inbox_brief_day-<date>` records, the rest — and any
/// day without a record — with their title and "Open on the Mac", never a dead tap, and no Older….
@MainActor
final class InboxBriefHistoryTests: XCTestCase {
    typealias Seed = DemoSeed.Inbox

    private let now: Date = {
        var parts = DateComponents(year: 2026, month: 11, day: 28, hour: 15)
        parts.timeZone = .current
        return Calendar.current.date(from: parts) ?? Date(timeIntervalSince1970: 1_795_000_000)
    }()

    /// `count` past days, newest first, from 2026-11-27.
    private func history(_ count: Int) -> [BriefDay] {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .current
        let start = calendar.date(from: DateComponents(year: 2026, month: 11, day: 27)) ?? Date(timeIntervalSince1970: 0)
        let formatter = DateFormatter()
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.dateFormat = "yyyy-MM-dd"
        return (0..<count).map { offset in
            let date = formatter.string(from: calendar.date(byAdding: .day, value: -offset, to: start) ?? start)
            return BriefDay(date: date, stamp: "\(date)T08:00:00Z", unread: offset == 1, title: "\(offset + 1) meetings")
        }
    }

    /// The demo feed whose brief lists `days`.
    private func feed(history days: [BriefDay]) throws -> Feed {
        var feed = Seed.feed(now: now)
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == Seed.brief })
        feed.cards[index].legacy?.history = days
        return feed
    }

    /// A past day's card, as the hub publishes it in `inbox_brief_day-<date>`.
    private func dayCard(_ date: String) -> InboxCard {
        var card = Seed.legacyBrief(now: now)
        card.id = InboxBriefHistory.cardID(date)
        card.legacy?.dayTitle = "Day \(date)"
        card.group = .earlier
        return card
    }

    private func brief(_ center: InboxCenter) throws -> InboxCard {
        try XCTUnwrap(center.feed?.cards.first { $0.id == Seed.brief })
    }

    func testSevenOpenOlderSayOpenOnTheMac() async throws {
        let days = history(30)
        let hub = FakeInboxHub()
        hub.publish(try feed(history: days), briefDays: days.prefix(7).map { dayCard($0.date) })
        let center = try await startedInboxCenter(hub)
        try await pollBounded({ center.briefDays.count == 7 }, "the brief days read off the main actor")
        XCTAssertEqual(Set(center.briefDays.keys), Set(days.prefix(7).map(\.date)), "the center reads the 7 records")

        let model = InboxBriefHistory(card: try brief(center), recorded: Set(center.briefDays.keys))
        XCTAssertEqual(model.days.count, 30)
        XCTAssertEqual(model.days.filter(\.opens).map(\.date), days.prefix(7).map(\.date), "the 7 newest open")
        let older = model.days.filter { !$0.opens }
        XCTAssertEqual(older.count, 23)
        XCTAssertTrue(older.allSatisfy { $0.note == "Open on the Mac" })
        XCTAssertTrue(model.days.filter(\.opens).allSatisfy { $0.note == nil })
        XCTAssertFalse(model.days.contains { $0.label.contains("Older") || $0.title.contains("Older") || ($0.note ?? "").contains("Older") },
                       "no Older… on the phone")
        XCTAssertEqual(model.days.first?.label, "Fri, Nov 27")
        XCTAssertEqual(model.days.first?.title, "1 meetings")
        XCTAssertEqual(model.days.map(\.unread).prefix(3), [false, true, false], "History's unread dots")
        // A day that opens is its record's card.
        XCTAssertEqual(center.card(InboxBriefHistory.cardID("2026-11-27"))?.legacy?.dayTitle, "Day 2026-11-27")
        XCTAssertNil(center.card(InboxBriefHistory.cardID(days[7].date)), "past 7 the phone holds nothing to open")

        // More than a page from an older hub still lists 30.
        XCTAssertEqual(InboxBriefHistory(card: dayCardWithHistory(history(35)), recorded: []).days.count, 30)
        // A server hub is named as the tower, never "the Mac".
        let server = InboxBriefHistory(card: try brief(center), recorded: Set(center.briefDays.keys), host: .server(device: nil))
        XCTAssertEqual(server.days.compactMap(\.note).first, "Open on your tower")
    }

    private func dayCardWithHistory(_ days: [BriefDay]) -> InboxCard {
        var card = Seed.legacyBrief(now: now)
        card.legacy?.history = days
        return card
    }

    func testRecordMissingShowsNothingForThisDay() async throws {
        let days = history(3)
        let hub = FakeInboxHub()
        hub.publish(try feed(history: days), briefDays: [dayCard(days[0].date), dayCard(days[2].date)])
        let center = try await startedInboxCenter(hub)
        try await pollBounded({ center.briefDays.count == 2 }, "the brief days read")

        // A day among the 7 newest whose record is missing is not openable: no dead tap.
        let model = InboxBriefHistory(card: try brief(center), recorded: Set(center.briefDays.keys))
        XCTAssertEqual(model.days.map(\.opens), [true, false, true])
        XCTAssertEqual(model.days[1].note, "Open on the Mac")

        // The hub deletes a day's record while it is open: a publish of the kind alone re-reads the days (not the
        // feed), and the day's screen has nothing for this day.
        hub.publish(try feed(history: days), briefDays: [dayCard(days[2].date)])
        let reads = center.reads
        center.receive(InboxReplicaSnapshot(briefDayVersion: 2))
        try await pollBounded({ center.briefDays.count == 1 }, "an inbox_brief_day publish re-reads the days")
        XCTAssertEqual(center.reads, reads, "the feed is not read for it")
        XCTAssertNil(center.card(InboxBriefHistory.cardID(days[0].date)))
        XCTAssertEqual(InboxBriefHistory(card: try brief(center), recorded: Set(center.briefDays.keys)).days.map(\.opens), [false, false, true])
        XCTAssertEqual(InboxCardDetailView.goneLine(.briefDay(days[0].date)), "Nothing for this day.")
        XCTAssertNil(InboxCardDetailView.goneLine(.card(Seed.roundup)), "a gone card leaves its screen")
    }

    /// Opening an unread brief — today's or a past day's — sends `read` once, as an artifact does and as the list's
    /// Mark as Read swipe does; a card the tower does not mark read sends nothing.
    func testOpeningAnUnreadBriefDayMarksItRead() {
        var past = dayCard("2026-11-27")
        past.unread = true
        XCTAssertTrue(InboxCardDetailView.marksReadOnOpen(past), "a past day")
        let today = Seed.legacyBrief(now: now)
        XCTAssertTrue(today.unread)
        XCTAssertTrue(InboxCardDetailView.marksReadOnOpen(today), "today's brief")
        past.unread = false
        XCTAssertFalse(InboxCardDetailView.marksReadOnOpen(past), "read already")
        let watchman = Seed.card(
            "watchman", Seed.rootID, .legacy, "Watchman", source: "", at: now, unread: true,
            legacy: LegacySection(kind: .watchman, items: [], attention: [], history: [], historyMore: false, dayTitle: "")
        )
        XCTAssertFalse(InboxCardDetailView.marksReadOnOpen(watchman), "the tower writes nothing on opening a night")
        XCTAssertEqual(InboxBriefHistory.date(of: past.id), "2026-11-27")
    }

    /// A past day's `inbox_brief_day` record exactly as the Go hub writes it (its golden,
    /// `internal/hub/slices/sources/testdata/inbox_brief_day_record.json`). It is read from the repository through
    /// `#filePath`, which works only where the tests run beside the checkout (the simulator), not on a device.
    private func goRecord() throws -> Data {
        let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        return try Data(contentsOf: repo.appendingPathComponent("internal/hub/slices/sources/testdata/inbox_brief_day_record.json"))
    }

    /// On production data a plan item of a past day is a row: Go sends its facts, so the row opens through the day's
    /// record, as the day's screen resolves it, and offers the plan item's Done / Not done — no leaving at once.
    func testARowOfAPastDayOpens() async throws {
        let hub = FakeInboxHub()
        hub.publish(Seed.feed(now: now), rawBriefDays: [try goRecord()])
        let center = try await startedInboxCenter(hub)
        try await pollBounded({ center.briefDays.count == 1 }, "the brief days read")
        let cardID = InboxBriefHistory.cardID("2026-11-15")
        let day = try XCTUnwrap(center.card(cardID))
        let model = InboxCardModel(card: day, platform: .phone, grants: .all, blocksReadable: true, now: now)
        XCTAssertEqual(model.refRows.map(\.key), ["plan_item:401", "plan_item:402"], "Go sends the items' facts")
        XCTAssertEqual(model.refRows.map(\.menu), [[.check, .uncheck], [.check, .uncheck]])
        XCTAssertTrue(day.refFacts.allSatisfy { !$0.waits }, "a brief day waits on nothing")
        let found = InboxRowDetailView.found(center: center, cardID: cardID, rowKey: "plan_item:402", grants: .all, now: now)
        XCTAssertEqual(found?.row.facts.title, "Sign off the checklist")
        XCTAssertNil(InboxRowDetailView.found(center: center, cardID: cardID, rowKey: "plan_item:999", grants: .all, now: now))
    }

    /// The demo's brief carries what Go's day card carries: each plan item's facts shown, never waiting, titled.
    func testTheDemoBriefCarriesWhatGoSends() throws {
        let go = try JSONDecoder().decode(InboxCard.self, from: try goRecord())
        let demo = Seed.legacyBrief(now: now)
        for (facts, item) in [(go.refFacts, go.legacy?.items ?? []), (demo.refFacts, demo.legacy?.items ?? [])] {
            XCTAssertEqual(facts.map(\.id), item.map(\.id))
            XCTAssertEqual(facts.map(\.title), item.map(\.title))
            XCTAssertTrue(facts.allSatisfy { $0.kind == .planItem && $0.open && !$0.waits && $0.subtitle.isEmpty })
            XCTAssertTrue(item.allSatisfy { $0.subtitle.isEmpty })
        }
    }

    // MARK: - Reading the brief days

    /// A center whose brief days come from `read`, called off the main actor.
    private func center(briefDays read: @escaping @Sendable () async throws -> [Data]) -> InboxCenter {
        let none: @Sendable () throws -> InboxRecords = { InboxRecords() }
        let refuse: HubTransport.Enqueue = { _ in throw CancellationError() }
        return InboxCenter(transport: HubTransport(records: none, briefDays: read, enqueue: refuse))
    }

    private func encoded(_ dates: String...) throws -> [Data] {
        try dates.map { try JSONEncoder().encode(dayCard($0)) }
    }

    /// Two reads overlap and the older ends last: only the newer applies. The first read is held by an async gate,
    /// so nothing blocks a thread and nothing waits on the clock.
    func testOnlyTheNewestBriefDayReadApplies() async throws {
        let older = try encoded("2026-11-27", "2026-11-26")
        let newer = try encoded("2026-11-27")
        let entered = AsyncGate()
        let release = AsyncGate()
        let calls = Counter()
        let center = center {
            if calls.next() == 1 {
                await entered.open()
                await release.wait()
                return older
            }
            return newer
        }
        let first = Task { await center.reloadBriefDays() }
        await entered.wait()
        await center.reloadBriefDays()
        XCTAssertEqual(Set(center.briefDays.keys), ["2026-11-27"])
        await release.open()
        await first.value
        XCTAssertEqual(Set(center.briefDays.keys), ["2026-11-27"], "the older read ended last: dropped")
        XCTAssertEqual(center.briefDayReads, 1)
    }

    /// A retry asked while a superseded read is still on its way is kept, not swallowed: the newer read fails first,
    /// a feed read asks for a retry while the older read hangs, and the retry runs once the older read ends.
    func testARetryAskedDuringASupersededReadRunsWhenItEnds() async throws {
        let older = try encoded("2026-11-27", "2026-11-26")
        let newest = try encoded("2026-11-27")
        let entered = AsyncGate()
        let release = AsyncGate()
        let calls = Counter()
        let center = center {
            switch calls.next() {
            case 1:
                await entered.open()
                await release.wait()
                return older
            case 2:
                throw CocoaError(.fileReadCorruptFile)
            default:
                return newest
            }
        }
        let first = Task { await center.reloadBriefDays() }
        await entered.wait()
        await center.reloadBriefDays()
        XCTAssertTrue(center.briefDays.isEmpty, "the newer read failed")
        center.apply(try feed(history: history(1)))
        XCTAssertEqual(calls.value, 2, "the retry waits for the older read")
        await release.open()
        await first.value
        try await pollBounded({ center.briefDays.count == 1 }, "the kept retry ran once the older read ended")
        XCTAssertEqual(calls.value, 3)
        XCTAssertEqual(Set(center.briefDays.keys), ["2026-11-27"])
    }

    /// A retry superseded by a version change answers no later ask: a feed read after the newer read failed keeps
    /// its retry, which runs once the superseded one ends.
    func testARetryAskedAfterTheRunningRetryWasSupersededRunsWhenItEnds() async throws {
        let newest = try encoded("2026-11-27")
        let entered = AsyncGate()
        let release = AsyncGate()
        let calls = Counter()
        let center = center {
            switch calls.next() {
            case 2:
                await entered.open()
                await release.wait()
                throw CocoaError(.fileReadCorruptFile)
            case 4:
                return newest
            default:
                throw CocoaError(.fileReadCorruptFile)
            }
        }
        await center.reloadBriefDays()
        let feed = try feed(history: history(1))
        center.apply(feed) // the retry (read 2), held
        await entered.wait()
        await center.reloadBriefDays() // a version change: read 3 fails, the retry is superseded
        center.apply(feed)
        XCTAssertEqual(calls.value, 3, "the new retry waits for the superseded one")
        await release.open()
        try await pollBounded({ center.briefDays.count == 1 }, "the kept retry ran once the superseded one ended")
        XCTAssertEqual(calls.value, 4)
    }

    /// While the brief days fail to read, the feed reads share one retry at a time: several in a row start one
    /// read, never one each (each would supersede the last).
    func testFeedReadsShareOneBriefDayRetry() async throws {
        let calls = Counter()
        let center = center {
            _ = calls.next()
            throw CocoaError(.fileReadCorruptFile)
        }
        await center.reloadBriefDays()
        XCTAssertEqual(calls.value, 1)
        let feed = try feed(history: history(1))
        center.apply(feed)
        center.apply(feed)
        center.apply(feed)
        try await pollBounded({ center.briefDayReads == 2 }, "the one retry")
        XCTAssertEqual(calls.value, 2, "three feed reads, one retry")
        XCTAssertEqual(center.briefDayReading, 0, "the reads of the retry's own turn asked for no second one")
        XCTAssertTrue(center.briefDays.isEmpty)
    }

    /// A read that fails keeps the days and is tried again on the next feed read; a read that finds none deletes them.
    func testAFailedBriefDayReadIsNotAnEmptyOne() async throws {
        let hub = FakeInboxHub()
        let days = history(2)
        hub.publish(try feed(history: days), briefDays: [dayCard(days[0].date), dayCard(days[1].date)])
        let center = try await startedInboxCenter(hub)
        try await pollBounded({ center.briefDays.count == 2 }, "the brief days read")

        hub.fail(true)
        var reads = center.briefDayReads
        center.receive(InboxReplicaSnapshot(briefDayVersion: 2))
        try await pollBounded({ center.briefDayReads > reads }, "the failed read")
        XCTAssertEqual(center.briefDays.count, 2, "a failed read deletes nothing")

        hub.fail(false)
        hub.publish(try feed(history: days), briefDays: [dayCard(days[0].date)])
        center.cardsPublished()
        try await pollBounded({ center.briefDays.count == 1 }, "retried with the next feed read")

        hub.publish(try feed(history: days))
        reads = center.briefDayReads
        center.receive(InboxReplicaSnapshot(briefDayVersion: 3))
        try await pollBounded({ center.briefDayReads > reads }, "the empty read")
        XCTAssertTrue(center.briefDays.isEmpty, "a read that finds none deletes them")
    }
}

/// A thread-safe call counter.
private final class Counter: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0

    var value: Int { lock.withLock { count } }

    func next() -> Int {
        lock.withLock {
            count += 1
            return count
        }
    }
}

/// A one-shot gate a test opens: `wait()` suspends (no thread blocked) until `open()`.
private actor AsyncGate {
    private var opened = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        if opened { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func open() {
        opened = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}
