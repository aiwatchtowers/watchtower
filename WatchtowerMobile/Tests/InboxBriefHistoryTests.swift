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

    /// A plan item opened from a past day resolves its card through the day's record, as the day's screen does:
    /// it does not leave at once.
    func testARowOfAPastDayOpens() async throws {
        let days = history(2)
        let hub = FakeInboxHub()
        hub.publish(try feed(history: days), briefDays: [dayCard(days[0].date)])
        let center = try await startedInboxCenter(hub)
        try await pollBounded({ center.briefDays.count == 1 }, "the brief days read")
        let cardID = InboxBriefHistory.cardID(days[0].date)
        let found = InboxRowDetailView.found(center: center, cardID: cardID, rowKey: "plan_item:401", grants: .all, now: now)
        XCTAssertEqual(found?.row.facts.id, 401)
        XCTAssertEqual(found?.card.id, cardID)
        XCTAssertNil(InboxRowDetailView.found(center: center, cardID: cardID, rowKey: "plan_item:999", grants: .all, now: now))
    }
}
