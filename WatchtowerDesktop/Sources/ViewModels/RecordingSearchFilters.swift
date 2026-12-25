import Foundation
import WatchtowerCore

/// What the Filter window of the search in recordings has chosen. Every part
/// that is set must hold.
struct RecordingSearchFilters: Equatable {
    enum When: Equatable { case any, days7, days30, day(Date) }

    enum Only: CaseIterable {
        case withNotes, withRecap, noMeeting, isPrivate

        /// The name in the Filter window and on the chip.
        var label: String {
            switch self {
            case .withNotes: "With notes"
            case .withRecap: "With recap"
            case .noMeeting: "No meeting"
            case .isPrivate: "Private"
            }
        }

        fileprivate func holds(for item: RecordingListItem) -> Bool {
            switch self {
            case .withNotes: item.hasNotes
            case .withRecap: item.hasRecap
            case .noMeeting: item.eventID == nil
            case .isPrivate: item.isPrivate
            }
        }
    }

    var when: When = .any
    var person: String?
    var only: Set<Only> = []

    var isEmpty: Bool { self == Self() }

    /// `people` is everyone known to be in the recording, nil when that was not read.
    func allows(_ item: RecordingListItem, people: [String]?, now: Date, calendar: Calendar) -> Bool {
        if let person, people?.contains(person) != true { return false }
        return only.allSatisfy { $0.holds(for: item) } && allowsDate(of: item, now: now, calendar: calendar)
    }

    /// "7 days" is today and the six days before it, in the calendar's time zone.
    private func allowsDate(of item: RecordingListItem, now: Date, calendar: Calendar) -> Bool {
        let last: Date
        let length: Int
        switch when {
        case .any: return true
        case .days7: (last, length) = (now, 7)
        case .days30: (last, length) = (now, 30)
        case .day(let day): (last, length) = (day, 1)
        }
        // Where the clock change skips midnight a day starts at 01:00, so both ends
        // are asked for and not counted from the start of the last day.
        guard let created = item.createdDate,
              let lastDay = calendar.dateInterval(of: .day, for: last),
              let firstDay = calendar.date(byAdding: .day, value: 1 - length, to: lastDay.start)
        else { return false }
        return calendar.startOfDay(for: firstDay) <= created && created < lastDay.end
    }

    // MARK: - Chips

    /// One filter that is on, shown next to the Filter button.
    struct Chip: Identifiable, Equatable {
        fileprivate enum Part: Hashable { case when, person, only(Only) }

        fileprivate let part: Part
        let label: String
        var id: AnyHashable { part }

        /// `filters` without this one.
        func removing(from filters: RecordingSearchFilters) -> RecordingSearchFilters {
            var filters = filters
            switch part {
            case .when: filters.when = .any
            case .person: filters.person = nil
            case .only(let only): filters.only.remove(only)
            }
            return filters
        }
    }

    /// Chips in the order When, Person, Only.
    func chips(calendar: Calendar, locale: Locale) -> [Chip] {
        var chips: [Chip] = []
        switch when {
        case .any: break
        case .days7: chips.append(Chip(part: .when, label: "Last 7 days"))
        case .days30: chips.append(Chip(part: .when, label: "Last 30 days"))
        case .day(let day):
            chips.append(Chip(part: .when, label: Self.dayLabel(day, calendar: calendar, locale: locale)))
        }
        if let person { chips.append(Chip(part: .person, label: person)) }
        return chips + chosenOnly.map { Chip(part: .only($0), label: $0.label) }
    }

    /// The chosen boxes in the order of the Filter window.
    private var chosenOnly: [Only] { Only.allCases.filter(only.contains) }

    private static func dayLabel(_ day: Date, calendar: Calendar, locale: Locale) -> String {
        let formatter = DateFormatter()
        formatter.locale = locale
        formatter.timeZone = calendar.timeZone
        formatter.dateFormat = "d MMM yyyy"
        return formatter.string(from: day)
    }

    // MARK: - Ask AI

    /// The line for the chat composer: the typed text and the filters under their
    /// names in the Filter window, never anything from a recording (MEETPRIV-02).
    /// nil when Private is on, because the chat cannot see those recordings;
    /// "" when there is nothing to put in the composer.
    func askAILine(text: String, calendar: Calendar, locale: Locale) -> String? {
        guard !only.contains(.isPrivate) else { return nil }
        // Text without a letter or a digit is nothing typed, as for the search.
        let hasText = !RecordingSearch.words(text).isEmpty
        guard hasText || !isEmpty else { return "" }

        let typed = text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
        var parts = ["Find in my meeting recordings" + (hasText ? ": \(typed)" : "")]
        if let person { parts.append("Person: \(person)") }
        switch when {
        case .any: break
        case .days7: parts.append("When: 7 days")
        case .days30: parts.append("When: 30 days")
        case .day(let day): parts.append("When: \(Self.dayLabel(day, calendar: calendar, locale: locale))")
        }
        if !only.isEmpty {
            parts.append("Only: " + chosenOnly.map { $0.label.lowercased() }.joined(separator: ", "))
        }
        return parts.map { "\($0)." }.joined(separator: " ")
    }
}
