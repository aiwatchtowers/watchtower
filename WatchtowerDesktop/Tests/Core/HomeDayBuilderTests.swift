import XCTest
import GRDB
@testable import WatchtowerCore

/// Day's timelines (Home switches spec, "2 · Day"): the hour range, the
/// overlap columns, the now line, past midnight, DST, the all-day line, the
/// next meeting and the title lines. Every date is seeded from today, in UTC
/// unless a test names its zone.
final class HomeDayBuilderTests: XCTestCase {
    private var calendar = Calendar(identifier: .gregorian)
    private var today: Date!

    override func setUpWithError() throws {
        calendar.timeZone = try XCTUnwrap(TimeZone(identifier: "UTC"))
        today = calendar.startOfDay(for: Date())
    }

    // MARK: - Fixtures

    /// `hour:minute` on the day `offset` days from today.
    private func at(_ hour: Int, _ minute: Int = 0, day offset: Int = 0, in calendar: Calendar? = nil) throws -> Date {
        let calendar = calendar ?? self.calendar
        let day = try XCTUnwrap(calendar.date(byAdding: .day, value: offset, to: calendar.startOfDay(for: Date())))
        return try XCTUnwrap(calendar.date(bySettingHour: hour, minute: minute, second: 0, of: day))
    }

    private func iso(_ date: Date) -> String { ISO8601DateFormatter().string(from: date) }

    private func event(_ id: String, _ title: String? = nil, start: Date, end: Date, allDay: Bool = false) -> CalendarEvent {
        CalendarEvent(row: Row([
            "id": id, "title": title ?? id, "start_time": iso(start), "end_time": iso(end), "attendees": "[]",
            "is_all_day": allDay ? 1 : 0
        ]))
    }

    private func timeline(_ events: [CalendarEvent], allDay: [CalendarEvent] = [], day: Date? = nil, now: Date) -> HomeDayTimeline {
        HomeDayBuilder.timeline(day: day ?? today, events: events, allDay: allDay, now: now, calendar: calendar)
    }

    private func format(_ date: Date, _ pattern: String, _ calendar: Calendar? = nil) -> String {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = (calendar ?? self.calendar).timeZone
        formatter.dateFormat = pattern
        return formatter.string(from: date)
    }

    private func hourLabels(_ timeline: HomeDayTimeline, _ calendar: Calendar? = nil) -> [String] {
        timeline.hours.map { format($0, "HH:mm", calendar) }
    }

    // MARK: - Height

    func testHourHeightStretchesToBody() {
        XCTAssertEqual(HomeDayBuilder.hourHeight(bodyHeight: 440, hours: 5), 88)
    }

    func testHourHeightNeverBelow44() {
        XCTAssertEqual(HomeDayBuilder.hourHeight(bodyHeight: 300, hours: 10), 44)
        XCTAssertEqual(HomeDayBuilder.hourHeight(bodyHeight: 300, hours: 0), 44)
    }

    // MARK: - Range

    /// From the whole hour before the first meeting to the whole hour after
    /// the last ends: 10:00–11:00 and 15:30–16:00 → 09:00 … 17:00.
    func testRange() throws {
        let line = timeline([
            event("a", start: try at(10), end: try at(11)),
            event("b", start: try at(15, 30), end: try at(16))
        ], now: try at(9))
        XCTAssertEqual(hourLabels(line), ["09:00", "10:00", "11:00", "12:00", "13:00", "14:00", "15:00", "16:00"])
        XCTAssertEqual(line.end, try at(17))
        XCTAssertFalse(line.isEmpty)
    }

    /// On today the range also reaches the current time: now 19:20 → through 20:00.
    func testRangeReachesNowOnToday() throws {
        let line = timeline([event("a", start: try at(10), end: try at(11))], now: try at(19, 20))
        XCTAssertEqual(line.hours.first, try at(9))
        XCTAssertEqual(line.end, try at(20))
        XCTAssertEqual(line.nowLine, try at(19, 20))
    }

    // MARK: - Overlaps

    func testOverlapsInColumns() throws {
        let line = timeline([
            event("a", "Budget review", start: try at(14), end: try at(15)),
            event("b", "Contractor call", start: try at(14, 30), end: try at(15, 30)),
            event("c", "Standup", start: try at(16), end: try at(16, 15))
        ], now: try at(9))
        let byID = Dictionary(uniqueKeysWithValues: line.meetings.map { ($0.id, $0) })
        XCTAssertEqual(byID["a"].map { [$0.column, $0.columns] }, [0, 2])
        XCTAssertEqual(byID["b"].map { [$0.column, $0.columns] }, [1, 2])
        XCTAssertEqual(byID["a"]?.overlaps, true)
        XCTAssertEqual(byID["b"]?.overlaps, true)
        XCTAssertEqual(byID["c"].map { [$0.column, $0.columns] }, [0, 1])
        XCTAssertEqual(byID["c"]?.overlaps, false)
        XCTAssertEqual(line.overlapLines, ["14:00 Budget review overlaps Contractor call"], "the earlier-starting one first, at its start")
    }

    // MARK: - Now line

    func testNowLineOnlyToday() throws {
        let now = try at(10, 15)
        let meetings = [
            event("a", start: try at(10), end: try at(11)),
            event("b", start: try at(10, day: 1), end: try at(11, day: 1))
        ]
        XCTAssertEqual(timeline(meetings, now: now).nowLine, now)
        let tomorrow = try XCTUnwrap(calendar.date(byAdding: .day, value: 1, to: today))
        XCTAssertNil(timeline(meetings, day: tomorrow, now: now).nowLine)
    }

    // MARK: - Empty days

    /// No meeting: no hours (no empty grid); the next meeting line names the
    /// first meeting within 14 days, none past them.
    func testNoEvents() throws {
        let now = try at(9)
        var data = HomeFeedData()
        data.nextMeetingEvent = event("r", "Release sync", start: try at(9, 30, day: 6), end: try at(10, day: 6))
        let day = HomeDayBuilder.day(data, now: now, calendar: calendar)
        XCTAssertTrue(day.today.isEmpty)
        XCTAssertTrue(day.today.hours.isEmpty)
        XCTAssertNil(day.today.nowLine)
        let start = try at(9, 30, day: 6)
        XCTAssertEqual(day.nextMeeting?.line, "Next meeting: \(format(start, "EEE d")), 09:30 Release sync")
        XCTAssertEqual(day.nextMeeting?.link, .calendarEvent(id: "r"))

        data.nextMeetingEvent = event("far", start: try at(9, day: 15), end: try at(10, day: 15))
        XCTAssertNil(HomeDayBuilder.day(data, now: now, calendar: calendar).nextMeeting)
    }

    func testAllDayOnly() throws {
        let line = timeline([], allDay: [
            event("o", "Company offsite", start: today, end: today.addingTimeInterval(86400), allDay: true),
            event("b", "Colleague B out", start: today.addingTimeInterval(-86400),
                  end: today.addingTimeInterval(2 * 86400), allDay: true),
            event("y", "Yesterday only", start: today.addingTimeInterval(-86400), end: today, allDay: true)
        ], now: try at(9))
        XCTAssertEqual(line.allDayLine, "All day: Company offsite, Colleague B out")
        XCTAssertTrue(line.isEmpty)
    }

    // MARK: - Past midnight

    func testPastMidnight() throws {
        let window = event("w", "Release window", start: try at(23), end: try at(1, 30, day: 1))
        let now = try at(9)
        let tonight = timeline([window], now: now)
        let meeting = try XCTUnwrap(tonight.meetings.first)
        XCTAssertEqual(meeting.label, "23:00 → 01:30 Release window")
        XCTAssertEqual(meeting.end, try at(0, day: 1), "clipped at 24:00")
        XCTAssertNil(meeting.length)
        XCTAssertEqual(tonight.end, try at(0, day: 1))

        let tomorrow = try XCTUnwrap(calendar.date(byAdding: .day, value: 1, to: today))
        let next = timeline([window], day: tomorrow, now: now)
        let morning = try XCTUnwrap(next.meetings.first)
        XCTAssertEqual(morning.label, "→ 01:30 Release window")
        XCTAssertEqual(morning.start, tomorrow, "from 00:00")
        XCTAssertEqual(next.hours.first, tomorrow)
    }

    // MARK: - DST

    /// A Europe/Berlin spring-forward day (the next one from today): the
    /// hours come from `Calendar`, so 02:00 is skipped once, nothing repeats.
    func testDstDay() throws {
        var berlin = Calendar(identifier: .gregorian)
        let zone = try XCTUnwrap(TimeZone(identifier: "Europe/Berlin"))
        berlin.timeZone = zone
        var transition = Date()
        repeat {
            transition = try XCTUnwrap(zone.nextDaylightSavingTimeTransition(after: transition))
        } while !zone.isDaylightSavingTime(for: transition)
        let day = berlin.startOfDay(for: transition)
        let start = try XCTUnwrap(berlin.date(bySettingHour: 0, minute: 30, second: 0, of: day))
        let end = try XCTUnwrap(berlin.date(bySettingHour: 4, minute: 30, second: 0, of: day))
        let line = HomeDayBuilder.timeline(
            day: day, events: [event("n", start: start, end: end)], allDay: [], now: Date(), calendar: berlin)
        XCTAssertEqual(hourLabels(line, berlin), ["00:00", "01:00", "03:00", "04:00", "05:00"])
        XCTAssertEqual(Set(line.hours).count, line.hours.count, "no duplicated hour start")
        for (earlier, later) in zip(line.hours, line.hours.dropFirst()) {
            XCTAssertEqual(later.timeIntervalSince(earlier), 3600, "no missing hour")
        }
        let next = try XCTUnwrap(berlin.date(byAdding: .day, value: 1, to: day))
        XCTAssertEqual(next.timeIntervalSince(day), 23 * 3600, "a 23-hour day")
    }

    // MARK: - Next meeting

    func testNextMeetingWithinFourteenDays() throws {
        let now = try at(9)
        var data = HomeFeedData()
        data.nextMeetingEvent = event("x", "Sync", start: try at(8, day: 14), end: try at(9, day: 14))
        XCTAssertNotNil(HomeDayBuilder.day(data, now: now, calendar: calendar).nextMeeting, "13 days 23 hours ahead")
        data.nextMeetingEvent = event("y", "Sync", start: try at(9, 30, day: 14), end: try at(10, day: 14))
        XCTAssertNil(HomeDayBuilder.day(data, now: now, calendar: calendar).nextMeeting, "past 14 days")
        data.nextMeetingEvent = event("z", "Sync", start: try at(8), end: try at(10))
        XCTAssertNil(HomeDayBuilder.day(data, now: now, calendar: calendar).nextMeeting, "already started")
        XCTAssertNil(HomeDayBuilder.nextMeeting(nil, calendar: calendar))
    }

    // MARK: - Any weekday

    /// Thursday of the current week builds with the same rules; its now line
    /// shows only when Thursday is today.
    func testAnyWeekdayTimeline() throws {
        let now = try at(9)
        let thursday = try XCTUnwrap(calendar.date(
            byAdding: .day, value: 3, to: HomeDayBuilder.weekStart(containing: now, calendar: calendar)))
        let start = try XCTUnwrap(calendar.date(bySettingHour: 10, minute: 0, second: 0, of: thursday))
        let line = HomeDayBuilder.timeline(
            day: thursday, events: [event("t", "Design review", start: start, end: start.addingTimeInterval(3600))],
            allDay: [], now: now, calendar: calendar)
        XCTAssertEqual(line.meetings.map(\.label), ["10:00 Design review"])
        XCTAssertEqual(line.meetings.first?.length, "1 h")
        XCTAssertEqual(line.hours.first, start.addingTimeInterval(-3600))
        if calendar.isDate(thursday, inSameDayAs: now) {
            XCTAssertEqual(line.nowLine, now)
        } else {
            XCTAssertNil(line.nowLine)
        }
    }

    // MARK: - Due lines

    /// An overdue target reaches `HomeFeed.due` as overdue (the Overdue
    /// line's source); with none overdue, no entry is.
    func testOverdueLineWhenTargetsAreOverdue() throws {
        let now = try at(9)
        func target(_ id: Int, _ due: Date, _ text: String) -> Target {
            Target(row: Row(["id": id, "text": text, "status": "todo",
                             "due_date": HomeFeedBuilder.dayString(due, calendar: calendar)]))
        }
        var data = HomeFeedData()
        data.targets = [target(1, try at(9, day: -2), "Old plan"), target(2, now, "Q1 budget"),
                        target(3, try at(9, day: 1), "Release notes")]
        let feed = HomeFeedBuilder.feed(data, now: now, calendar: calendar)
        XCTAssertEqual(feed.due.filter(\.overdue).map(\.title), ["Old plan"])
        XCTAssertEqual(feed.due.filter { !$0.overdue }.map(\.title), ["Q1 budget"])
        XCTAssertEqual(feed.dueTomorrow.map(\.title), ["Release notes"])

        data.targets = [target(2, now, "Q1 budget")]
        XCTAssertTrue(HomeFeedBuilder.feed(data, now: now, calendar: calendar).due.allSatisfy { !$0.overdue })
    }

    // MARK: - Title lines

    func testTitleLines() throws {
        let now = try at(11, 20)
        let todayLine = timeline([
            event("a", start: try at(9), end: try at(10)),
            event("b", start: try at(13), end: try at(13, 30)),
            event("c", start: try at(15), end: try at(16)),
            event("d", start: try at(16), end: try at(16, 30))
        ], now: now)
        XCTAssertEqual(todayLine.titleLine, "Today  \(format(now, "EEE, MMM d")) · 4 meetings · 3 h · now 11:20")

        let tomorrow = try XCTUnwrap(calendar.date(byAdding: .day, value: 1, to: today))
        let tomorrowLine = timeline([
            event("e", start: try at(9, day: 1), end: try at(10, day: 1)),
            event("f", start: try at(11, 30, day: 1), end: try at(12, day: 1))
        ], day: tomorrow, now: now)
        XCTAssertEqual(tomorrowLine.titleLine, "Tomorrow  \(format(tomorrow, "EEE, MMM d")) · 2 meetings · 1.5 h")

        // 15 meetings over the week, 12 h in all: 9 of an hour and 6 of 30 min.
        let monday = HomeDayBuilder.weekStart(containing: now, calendar: calendar)
        var events: [CalendarEvent] = []
        for index in 0..<15 {
            let day = try XCTUnwrap(calendar.date(byAdding: .day, value: index % 7, to: monday))
            let start = try XCTUnwrap(calendar.date(bySettingHour: 8 + index / 7 * 2, minute: 0, second: 0, of: day))
            events.append(event("w\(index)", start: start, end: start.addingTimeInterval(index < 9 ? 3600 : 1800)))
        }
        let week = HomeDayBuilder.week(events: events, now: now, calendar: calendar)
        let sunday = try XCTUnwrap(calendar.date(byAdding: .day, value: 6, to: monday))
        XCTAssertEqual(
            week.titleLine,
            "This week  \(format(monday, "MMM d")) – \(format(sunday, "MMM d")) · 15 meetings · 12 h")
    }
}
