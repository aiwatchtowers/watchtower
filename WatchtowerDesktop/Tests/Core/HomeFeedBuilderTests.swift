import XCTest
import GRDB
@testable import WatchtowerCore

/// Brief of the day's local half: today's meetings, the targets due, the
/// next day with meetings.
final class HomeFeedBuilderTests: XCTestCase {
    private var calendar = Calendar(identifier: .gregorian)
    /// Tuesday 2026-10-20, 10:40.
    private var now: Date!

    override func setUpWithError() throws {
        calendar.timeZone = try XCTUnwrap(TimeZone(identifier: "UTC"))
        now = try at(day: 20, hour: 10, minute: 40)
    }

    // MARK: - Fixtures

    private func at(day: Int, hour: Int, minute: Int = 0, month: Int = 10) throws -> Date {
        try XCTUnwrap(calendar.date(from: DateComponents(
            year: 2026, month: month, day: day, hour: hour, minute: minute)))
    }

    private func iso(_ date: Date) -> String { ISO8601DateFormatter().string(from: date) }

    private func build(_ data: HomeFeedData, now override: Date? = nil) -> HomeFeed {
        HomeFeedBuilder.feed(data, now: override ?? now, calendar: calendar)
    }

    private func target(_ id: Int, due: String, text: String = "Ship it") -> Target {
        Target(row: Row(["id": id, "text": text, "status": "todo", "due_date": due]))
    }

    private func event(_ id: String, start: Date, minutes: Double = 30) -> CalendarEvent {
        CalendarEvent(row: Row([
            "id": id, "title": "Meeting \(id)", "start_time": iso(start),
            "end_time": iso(start.addingTimeInterval(minutes * 60)), "attendees": "[]"
        ]))
    }

    // MARK: - Due today

    /// Every target the read returned reaches the brief as due: a bare day
    /// today or a later time today is due, a past day or a time already
    /// gone is overdue. None is dropped (Task 15 review: a date-only target
    /// used to sit only in the old waiting rows).
    func testTargetsDueTodayAndOverdue() throws {
        var data = HomeFeedData()
        data.targets = [
            target(1, due: "2026-10-19", text: "Yesterday's"),
            target(2, due: "2026-10-20", text: "Today's"),
            target(3, due: "2026-10-20T09:00", text: "This morning's"),
            target(4, due: "2026-10-20T16:00", text: "This afternoon's")
        ]
        let feed = build(data)
        XCTAssertEqual(feed.due, [
            FeedDue(id: 1, title: "Yesterday's", overdue: true),
            FeedDue(id: 2, title: "Today's", overdue: false),
            FeedDue(id: 3, title: "This morning's", overdue: true),
            FeedDue(id: 4, title: "This afternoon's", overdue: false)
        ])
        XCTAssertTrue(feed.laterToday.isEmpty, "a target is never a meeting row")
        XCTAssertEqual(feed.due.first?.link, .target(id: 1))
    }

    /// A target due tomorrow is Tomorrow's, never today's due line.
    func testDueTomorrowIsApart() throws {
        var data = HomeFeedData()
        data.targets = [
            target(1, due: "2026-10-20", text: "Today's"),
            target(2, due: "2026-10-21", text: "Tomorrow's"),
            target(3, due: "2026-10-21T18:00", text: "Tomorrow evening's")
        ]
        let feed = build(data)
        XCTAssertEqual(feed.due.map(\.title), ["Today's"])
        XCTAssertEqual(feed.dueTomorrow, [
            FeedDue(id: 2, title: "Tomorrow's", overdue: false),
            FeedDue(id: 3, title: "Tomorrow evening's", overdue: false)
        ])
    }

    // MARK: - Meetings

    func testOngoingMeetingSitsOnNow() throws {
        var data = HomeFeedData()
        data.events = [event("a", start: try at(day: 20, hour: 10), minutes: 60)]
        let feed = build(data)
        XCTAssertEqual(feed.ongoing?.chip, "until 11:00")
        XCTAssertTrue(feed.laterToday.isEmpty)
    }

    func testNextMeetingInMinutes() throws {
        var data = HomeFeedData()
        data.events = [event("a", start: try at(day: 20, hour: 11)), event("b", start: try at(day: 20, hour: 15))]
        let feed = build(data)
        XCTAssertTrue(try XCTUnwrap(feed.laterToday.first).isNext)
        XCTAssertEqual(feed.laterToday.first?.chip, "in 20 min")
        XCTAssertFalse(feed.laterToday[1].isNext)
        XCTAssertEqual(feed.laterToday[1].chip, "Meeting")
    }

    func testMeetingUnderAMinuteSaysNow() throws {
        var data = HomeFeedData()
        data.events = [event("a", start: now.addingTimeInterval(30))]
        XCTAssertEqual(build(data).laterToday.first?.chip, "now")
    }

    func testTomorrowNeverUnderToday() throws {
        var data = HomeFeedData()
        data.events = [event("a", start: try at(day: 26, hour: 9, minute: 30))]
        let feed = build(data, now: try at(day: 25, hour: 21, minute: 10))
        XCTAssertTrue(feed.laterToday.isEmpty)
        XCTAssertEqual(feed.nextDay?.title, "Tomorrow")
    }

    func testFridayEveningShowsMonday() throws {
        let friday = try at(day: 23, hour: 20)
        var data = HomeFeedData()
        data.events = [event("a", start: try at(day: 26, hour: 9, minute: 30))]
        XCTAssertEqual(build(data, now: friday).nextDay?.title, "Monday")
        data.events = [event("b", start: try at(day: 29, hour: 9))]
        XCTAssertNil(build(data, now: friday).nextDay)
    }

    func testNextDayMeetingsOnlyMaxThree() throws {
        var data = HomeFeedData()
        data.events = (0..<5).map { event("e\($0)", start: (try? at(day: 21, hour: 9 + $0)) ?? now) }
        data.targets = [target(1, due: "2026-10-21")]
        let day = try XCTUnwrap(build(data).nextDay)
        XCTAssertEqual(day.events.map(\.title), ["Meeting e0", "Meeting e1", "Meeting e2"])
    }

    func testMidnightRollsTheNextDayIntoToday() throws {
        var data = HomeFeedData()
        data.events = [event("a", start: try at(day: 21, hour: 9, minute: 30))]
        let before = build(data, now: try at(day: 20, hour: 23, minute: 59))
        XCTAssertEqual(before.nextDay?.events.count, 1)
        XCTAssertTrue(before.laterToday.isEmpty)
        let after = build(data, now: try at(day: 21, hour: 0, minute: 1))
        XCTAssertNil(after.nextDay)
        XCTAssertEqual(after.laterToday.count, 1)
    }

    func testFailedSourceIsKept() {
        var data = HomeFeedData()
        data.failed = [.calendar]
        let feed = build(data)
        XCTAssertEqual(feed.failed, [.calendar])
        XCTAssertTrue(feed.due.isEmpty)
    }
}
