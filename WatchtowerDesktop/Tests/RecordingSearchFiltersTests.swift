import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop

final class RecordingSearchFiltersTests: XCTestCase {
    private let locale = Locale(identifier: "en_GB")
    /// Nine hours ahead of UTC, so a day here is not a UTC day.
    private let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "Asia/Tokyo") ?? calendar.timeZone
        return calendar
    }()

    private func date(_ day: Int, _ hour: Int = 12, _ minute: Int = 0) throws -> Date {
        try XCTUnwrap(calendar.date(from: DateComponents(year: 2026, month: 5, day: day, hour: hour, minute: minute)))
    }

    private func item(
        createdAt: String = "2026-05-14T03:00:00Z",
        eventID: String? = nil,
        recap: Bool = false,
        notes: Bool = false,
        isPrivate: Bool = false
    ) -> RecordingListItem {
        RecordingListItem(
            id: 1, eventID: eventID, eventTitle: nil, title: "Acme launch review", durationSec: 60, langStats: "{}",
            createdAt: createdAt, hasRecap: recap, hasNotes: notes, snippet: "", isPrivate: isPrivate)
    }

    private func item(at date: Date) -> RecordingListItem {
        item(createdAt: ISO8601DateFormatter().string(from: date))
    }

    // MARK: When

    func testSevenDaysIsTodayAndSixBefore() throws {
        let now = try date(14)
        func allows(_ when: RecordingSearchFilters.When, _ date: Date) -> Bool {
            RecordingSearchFilters(when: when).allows(item(at: date), people: nil, now: now, calendar: calendar)
        }

        XCTAssertFalse(allows(.days7, try date(7, 23, 59)))
        XCTAssertTrue(allows(.days7, try date(8, 0, 1)))
        XCTAssertTrue(allows(.days7, try date(14, 23, 59)))
        XCTAssertFalse(allows(.days7, try date(15, 0, 1)))

        // 30 days back from 14 May ends with 15 April.
        XCTAssertFalse(allows(.days30, try date(-16, 23, 59)))
        XCTAssertTrue(allows(.days30, try date(-15, 0, 1)))

        XCTAssertFalse(allows(.day(try date(8)), try date(7, 23, 59)))
        XCTAssertTrue(allows(.day(try date(8)), try date(8, 0, 1)))
        XCTAssertTrue(allows(.day(try date(8)), try date(8, 23, 59)))
        XCTAssertFalse(allows(.day(try date(8)), try date(9, 0, 1)))
    }

    /// In Santiago 6 September 2026 has no midnight: the clock goes from 23:59 to 01:00.
    func testDayBoundsWhereTheClockSkipsMidnight() throws {
        var santiago = Calendar(identifier: .gregorian)
        santiago.timeZone = try XCTUnwrap(TimeZone(identifier: "America/Santiago"))
        func date(_ month: Int, _ day: Int, _ hour: Int, _ minute: Int) throws -> Date {
            try XCTUnwrap(santiago.date(
                from: DateComponents(year: 2026, month: month, day: day, hour: hour, minute: minute)))
        }
        let sunday = santiago.startOfDay(for: try date(9, 6, 12, 0))
        XCTAssertEqual(santiago.component(.hour, from: sunday), 1)
        func allows(_ when: RecordingSearchFilters.When, _ date: Date) -> Bool {
            RecordingSearchFilters(when: when).allows(item(at: date), people: nil, now: sunday, calendar: santiago)
        }

        XCTAssertFalse(allows(.day(sunday), try date(9, 5, 23, 59)))
        XCTAssertTrue(allows(.day(sunday), sunday))
        XCTAssertTrue(allows(.day(sunday), try date(9, 6, 23, 59)))
        XCTAssertFalse(allows(.day(sunday), try date(9, 7, 0, 30)))

        XCTAssertFalse(allows(.days7, try date(8, 30, 23, 59)))
        XCTAssertTrue(allows(.days7, try date(8, 31, 0, 30)))
        XCTAssertFalse(allows(.days30, try date(8, 7, 23, 59)))
        XCTAssertTrue(allows(.days30, try date(8, 8, 0, 30)))
    }

    func testAnUnparsableDateMatchesNoWhenFilter() throws {
        let damaged = item(createdAt: "not a date")
        let now = try date(14)
        for when in [RecordingSearchFilters.When.days7, .days30, .day(now)] {
            XCTAssertFalse(RecordingSearchFilters(when: when).allows(damaged, people: nil, now: now, calendar: calendar))
        }
        XCTAssertTrue(RecordingSearchFilters().allows(damaged, people: nil, now: now, calendar: calendar))
    }

    // MARK: Person and Only

    func testPersonIsTheWholeName() throws {
        let filters = RecordingSearchFilters(person: "Anna Smith")
        let now = try date(14)
        XCTAssertTrue(filters.allows(item(), people: ["Bob Lee", "Anna Smith"], now: now, calendar: calendar))
        XCTAssertFalse(filters.allows(item(), people: ["Anna Smithson"], now: now, calendar: calendar))
        XCTAssertFalse(filters.allows(item(), people: nil, now: now, calendar: calendar))
    }

    func testSeveralOnlyBoxesAllHold() throws {
        let now = try date(14)
        func allows(_ only: Set<RecordingSearchFilters.Only>, _ item: RecordingListItem) -> Bool {
            RecordingSearchFilters(only: only).allows(item, people: nil, now: now, calendar: calendar)
        }

        XCTAssertTrue(allows([.withNotes], item(notes: true)))
        XCTAssertFalse(allows([.withNotes], item(recap: true)))
        XCTAssertTrue(allows([.withRecap], item(recap: true)))
        XCTAssertFalse(allows([.withRecap], item(notes: true)))
        XCTAssertTrue(allows([.noMeeting], item()))
        XCTAssertFalse(allows([.noMeeting], item(eventID: "event")))
        XCTAssertTrue(allows([.isPrivate], item(isPrivate: true)))
        XCTAssertFalse(allows([.isPrivate], item()))

        XCTAssertTrue(allows([.withNotes, .withRecap], item(recap: true, notes: true)))
        XCTAssertFalse(allows([.withNotes, .withRecap], item(notes: true)))
        XCTAssertTrue(allows(Set(RecordingSearchFilters.Only.allCases), item(recap: true, notes: true, isPrivate: true)))
    }

    // MARK: Chips

    func testChipsNameEachFilterAndRemoveOnlyIt() throws {
        let filters = RecordingSearchFilters(
            when: .days30, person: "Anna Smith", only: [.isPrivate, .withNotes, .noMeeting, .withRecap])
        let chips = filters.chips(calendar: calendar, locale: locale)
        XCTAssertEqual(
            chips.map(\.label), ["Last 30 days", "Anna Smith", "With notes", "With recap", "No meeting", "Private"])
        XCTAssertEqual(Set(chips.map(\.id)).count, 6)

        var expected = filters
        expected.when = .any
        XCTAssertEqual(chips[0].removing(from: filters), expected)
        expected = filters
        expected.person = nil
        XCTAssertEqual(chips[1].removing(from: filters), expected)
        expected = filters
        expected.only = [.isPrivate, .noMeeting, .withRecap]
        XCTAssertEqual(chips[2].removing(from: filters), expected)

        let none = chips.reduce(filters) { $1.removing(from: $0) }
        XCTAssertTrue(none.isEmpty)
        XCTAssertFalse(filters.isEmpty)
        XCTAssertEqual(none.chips(calendar: calendar, locale: locale), [])
    }

    func testWhenChipLabels() throws {
        func label(_ when: RecordingSearchFilters.When) -> [String] {
            RecordingSearchFilters(when: when).chips(calendar: calendar, locale: locale).map(\.label)
        }
        XCTAssertEqual(label(.days7), ["Last 7 days"])
        XCTAssertEqual(label(.day(try date(14, 0, 1))), ["14 May 2026"])
    }

    // MARK: Ask AI

    func testAskAILine() throws {
        func line(_ text: String, _ filters: RecordingSearchFilters) -> String? {
            filters.askAILine(text: text, calendar: calendar, locale: locale)
        }

        XCTAssertEqual(
            line("launch", RecordingSearchFilters(when: .days30, person: "Anna Smith")),
            "Find in my meeting recordings: launch. Person: Anna Smith. When: 30 days.")
        XCTAssertEqual(line("  launch \n date ", RecordingSearchFilters()), "Find in my meeting recordings: launch date.")
        XCTAssertEqual(
            line("", RecordingSearchFilters(when: .day(try date(14)), only: [.noMeeting, .withNotes])),
            "Find in my meeting recordings. When: 14 May 2026. Only: with notes, no meeting.")
        XCTAssertEqual(line("", RecordingSearchFilters()), "")
        XCTAssertEqual(line(" —!? ", RecordingSearchFilters()), "")
        XCTAssertNil(line("launch", RecordingSearchFilters(only: [.isPrivate])))
        XCTAssertNil(line("", RecordingSearchFilters(person: "Anna Smith", only: [.withNotes, .isPrivate])))
    }
}
