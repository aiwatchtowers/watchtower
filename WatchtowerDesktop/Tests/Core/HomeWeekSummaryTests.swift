import XCTest
import GRDB
@testable import WatchtowerCore

/// Week (Home switches spec, "Week"): Monday to Sunday of the current week
/// whatever the locale's first weekday (C2), a meeting counted on the day it
/// starts, today's row flagged. Dates are seeded from today.
final class HomeWeekSummaryTests: XCTestCase {
    private var calendar = Calendar(identifier: .gregorian)

    override func setUpWithError() throws {
        calendar.timeZone = try XCTUnwrap(TimeZone(identifier: "UTC"))
    }

    private func iso(_ date: Date) -> String { ISO8601DateFormatter().string(from: date) }

    private func event(_ id: String, start: Date, minutes: Double) -> CalendarEvent {
        CalendarEvent(row: Row([
            "id": id, "title": id, "start_time": iso(start), "end_time": iso(start.addingTimeInterval(minutes * 60)),
            "attendees": "[]"
        ]))
    }

    private var monday: Date { HomeDayBuilder.weekStart(containing: Date(), calendar: calendar) }

    private func at(_ hour: Int, _ minute: Int = 0, weekday offset: Int) throws -> Date {
        let day = try XCTUnwrap(calendar.date(byAdding: .day, value: offset, to: monday))
        return try XCTUnwrap(calendar.date(bySettingHour: hour, minute: minute, second: 0, of: day))
    }

    /// A Sunday under a US calendar (weeks start on Sunday there): the rows
    /// are still Monday … that Sunday.
    func testMondayToSunday() throws {
        var us = Calendar(identifier: .gregorian)
        us.locale = Locale(identifier: "en_US")
        us.timeZone = try XCTUnwrap(TimeZone(identifier: "America/New_York"))
        XCTAssertEqual(us.firstWeekday, 1)
        let sunday = try XCTUnwrap(us.nextDate(
            after: Date(), matching: DateComponents(hour: 12, weekday: 1), matchingPolicy: .nextTime))
        let week = HomeDayBuilder.week(events: [], now: sunday, calendar: us)
        XCTAssertEqual(week.days.count, 7)
        XCTAssertEqual(week.days.map { us.component(.weekday, from: $0.date) }, [2, 3, 4, 5, 6, 7, 1])
        XCTAssertTrue(us.isDate(try XCTUnwrap(week.days.last?.date), inSameDayAs: sunday))
        XCTAssertTrue(week.days.first?.title.hasPrefix("Mon ") ?? false)
        XCTAssertEqual(week.start, week.days.first?.date)
        XCTAssertEqual(week.end, us.date(byAdding: .day, value: 1, to: try XCTUnwrap(week.days.last?.date)))
    }

    func testCountsAndOverlaps() throws {
        let events = [
            event("a", start: try at(9, 30, weekday: 0), minutes: 60),
            event("b", start: try at(10, weekday: 0), minutes: 60),
            event("c", start: try at(16, weekday: 0), minutes: 60),
            event("d", start: try at(11, weekday: 2), minutes: 30)
        ]
        let week = HomeDayBuilder.week(events: events, now: try at(8, weekday: 1), calendar: calendar)
        XCTAssertEqual(week.days[0].meetings, 3)
        XCTAssertEqual(week.days[0].overlaps, 1)
        XCTAssertEqual(week.days[0].line, "3 meetings · 1 overlap")
        XCTAssertEqual(week.days[0].span, "09:30 – 17:00")
        XCTAssertEqual(week.days[2].line, "1 meeting")
        XCTAssertEqual(week.meetings, 4)
        XCTAssertEqual(week.hours, 3.5)
        XCTAssertTrue(week.days[0].title.hasPrefix("Mon "))
    }

    func testTodayFlagged() throws {
        let now = try at(12, weekday: 3)
        let week = HomeDayBuilder.week(events: [], now: now, calendar: calendar)
        XCTAssertEqual(week.days.map(\.isToday), [false, false, false, true, false, false, false])
        XCTAssertEqual(week.days[3].timeline.title, "Today")
    }

    func testNoMeetingsDay() throws {
        let week = HomeDayBuilder.week(events: [], now: try at(12, weekday: 0), calendar: calendar)
        XCTAssertNil(week.days[4].span)
        XCTAssertEqual(week.days[4].line, "No meetings")
        XCTAssertTrue(week.days[4].timeline.isEmpty)
        XCTAssertEqual(week.meetings, 0)
    }

    /// A meeting from Monday 23:00 to Tuesday 01:30 counts on Monday only;
    /// Tuesday's timeline still draws its tail from 00:00.
    func testPastMidnightCountsOnItsStartDay() throws {
        let week = HomeDayBuilder.week(
            events: [event("w", start: try at(23, weekday: 0), minutes: 150)], now: try at(9, weekday: 0),
            calendar: calendar)
        XCTAssertEqual(week.days[0].meetings, 1)
        XCTAssertEqual(week.days[1].meetings, 0)
        XCTAssertEqual(week.days[1].line, "No meetings")
        XCTAssertEqual(week.days[1].timeline.meetings.map(\.label), ["→ 01:30 w"])
        XCTAssertEqual(week.meetings, 1)
    }
}
