import Foundation

/// One meeting on a day's hour timeline, clipped to that day.
package struct HomeTimelineMeeting: Equatable, Identifiable, Sendable {
    /// The calendar event's id.
    package let id: String
    package let title: String
    /// The event's start, or the day's start when it began the day before.
    package let start: Date
    /// The event's end, or the next day's start when it runs past midnight.
    package let end: Date
    /// Its column among the meetings it overlaps (0 when it overlaps none).
    package let column: Int
    /// How many columns its overlap group takes (1 when it overlaps none).
    package let columns: Int
    /// It overlaps another meeting of the day: drawn amber.
    package let overlaps: Bool
    /// "09:30 Budget review", "23:00 → 01:30 Release window" (past midnight),
    /// "→ 01:30 Release window" (on the next day, from 00:00).
    package let label: String
    /// "30 min", "1 h", "1 h 30 min"; nil for a clipped or empty meeting.
    package let length: String?
    package let link: HomeLink
}

/// A day's hour timeline (Home switches spec, "Day"): the hours from the
/// whole hour before the first meeting to the whole hour after the last, the
/// meetings in columns where they overlap, the all-day line, the now line
/// (today only) and the title line.
package struct HomeDayTimeline: Equatable, Sendable {
    /// The day's start (local midnight).
    package let day: Date
    /// The hour rows' starts, stepped by `Calendar` (a DST day skips or repeats
    /// a wall-clock hour, never an instant); empty with no timed meeting.
    package let hours: [Date]
    /// The bottom edge of the last hour row; `day` when `hours` is empty.
    package let end: Date
    package let meetings: [HomeTimelineMeeting]
    /// "All day: Company offsite, Colleague B out"; nil with no all-day event.
    package let allDayLine: String?
    /// The current time, only when the day is today and it falls in the range.
    package let nowLine: Date?
    /// "16:00 Contractor call overlaps Budget review": the earlier-starting meeting first, at its start.
    package let overlapLines: [String]
    /// "Today", "Tomorrow", or the weekday ("Thursday").
    package let title: String
    /// "Tue, Dec 8 · 4 meetings · 3 h · now 11:20".
    package let detail: String

    /// "Today  Tue, Dec 8 · 4 meetings · 3 h · now 11:20".
    package var titleLine: String { "\(title)  \(detail)" }
    /// No timed meeting: the day reads "No meetings", never an empty grid.
    package var isEmpty: Bool { meetings.isEmpty }
}

/// One row of Week: a day of the current week and its own timeline, which
/// the row expands into.
package struct HomeWeekDay: Equatable, Identifiable, Sendable {
    /// The day's start (local midnight).
    package let date: Date
    /// "Mon 7".
    package let title: String
    /// The meetings that start on this day.
    package let meetings: Int
    /// The overlapping pairs among them.
    package let overlaps: Int
    /// "09:30 – 17:00"; nil with no meeting.
    package let span: String?
    package let isToday: Bool
    /// The day's timeline, drawn under the row when it is expanded.
    package let timeline: HomeDayTimeline

    package var id: Date { date }

    /// "3 meetings · 1 overlap", "No meetings".
    package var line: String {
        guard meetings > 0 else { return "No meetings" }
        let count = HomeDayBuilder.plural(meetings, "meeting")
        return overlaps > 0 ? "\(count) · \(HomeDayBuilder.plural(overlaps, "overlap"))" : count
    }
}

/// Week: Monday 00:00 to next Monday 00:00 local (C2), whatever the
/// locale's first weekday.
package struct HomeWeekSummary: Equatable, Sendable {
    /// Monday 00:00.
    package let start: Date
    /// Next Monday 00:00 (exclusive).
    package let end: Date
    package let days: [HomeWeekDay]
    package let meetings: Int
    /// Rounded to 0.5.
    package let hours: Double
    /// "Dec 7 – Dec 13 · 15 meetings · 12 h".
    package let detail: String

    /// "This week  Dec 7 – Dec 13 · 15 meetings · 12 h".
    package var titleLine: String { "This week  \(detail)" }
}

/// The first shown meeting after now within the look-ahead.
package struct HomeNextMeeting: Equatable, Sendable {
    package let id: String
    /// "Mon 14, 09:30 Release sync".
    package let text: String
    package let link: HomeLink

    /// "Next meeting: Mon 14, 09:30 Release sync".
    package var line: String { "Next meeting: \(text)" }
}

/// Home's Day block: today's and tomorrow's timelines, the week and the
/// next meeting, built from one feed read.
package struct HomeDay: Equatable, Sendable {
    package let today: HomeDayTimeline
    package let tomorrow: HomeDayTimeline
    package let week: HomeWeekSummary
    package let nextMeeting: HomeNextMeeting?
}

/// Where Day's body scrolls to.
package enum HomeDayScrollTarget: Hashable, Sendable {
    case top
    case now
    case meeting(String)
    case weekRow(Date)
}

/// What happened to Day: only opening it, a switch change, a date rollover
/// and expanding a week day scroll; the minute tick, a data reload and a
/// collapse keep the owner's position.
package enum HomeDayScrollEvent: Equatable, Sendable {
    case opened, switched, dateRolled, minuteTick, dataReload, expanded(Date), collapsed
}

package enum HomeDayScroll {
    /// The spot `event` scrolls Day to; nil keeps the position.
    package static func target(
        _ event: HomeDayScrollEvent, view: HomeDayView, today: HomeDayTimeline, tomorrow: HomeDayTimeline
    ) -> HomeDayScrollTarget? {
        switch event {
        case .opened, .switched, .dateRolled:
            switch view {
            case .today:
                if today.nowLine != nil { return .now }
                return today.meetings.first.map { .meeting($0.id) } ?? .top
            case .tomorrow:
                return tomorrow.meetings.first.map { .meeting($0.id) } ?? .top
            case .week:
                return .top
            }
        case .expanded(let day):
            return .weekRow(day)
        case .minuteTick, .dataReload, .collapsed:
            return nil
        }
    }
}

/// Whether Day's scroll view, when it is born (the body stopped fitting),
/// scrolls for the state it is born into. Armed on open and by a switch
/// change, a date rollover or an expand; disarmed once the body is shown
/// fitting, and by the scroll it arms. So a routine reload that makes the
/// body overflow never scrolls (spec: auto-scroll only on open, a switch
/// change or a date rollover).
package struct HomeDayAppearScroll: Equatable, Sendable {
    package private(set) var armed = true

    package init() {}

    /// A switch change, a date rollover or an expand: the next birth scrolls.
    package mutating func arm() { armed = true }

    /// The body is shown fitting: nothing waits to be scrolled for.
    package mutating func fitted() { armed = false }

    /// The scroll view is born: true when it scrolls; once per arming.
    package mutating func born() -> Bool {
        defer { armed = false }
        return armed
    }
}

/// Week's expanded day: one at a time, view state only (never persisted).
package enum HomeWeekExpansion {
    /// A tap on `tapped`: expands it, or collapses it when it is the one open.
    package static func toggle(_ current: Date?, tapped: Date) -> Date? {
        current == tapped ? nil : tapped
    }

    /// The expanded day after `week` rebuilt: kept while it is one of its days.
    package static func kept(_ current: Date?, in week: HomeWeekSummary) -> Date? {
        guard let current, week.days.contains(where: { $0.date == current }) else { return nil }
        return current
    }
}

/// Turns the feed read into Day (Home switches spec, "Day"). Pure: no read,
/// no clock of its own; every time is formatted in `calendar`'s zone.
package enum HomeDayBuilder {
    /// An hour row is never shorter than this.
    package static let minimumHourHeight: CGFloat = 44
    /// How far ahead the next meeting is looked for.
    package static let lookAheadDays = 14

    /// The hour height that fills a body of `bodyHeight`, never below 44 pt.
    package static func hourHeight(bodyHeight: CGFloat, hours: Int) -> CGFloat {
        guard hours > 0 else { return minimumHourHeight }
        return max(minimumHourHeight, bodyHeight / CGFloat(hours))
    }

    /// Monday 00:00 of the week containing `date`, whatever the calendar's
    /// first weekday (C2).
    package static func weekStart(containing date: Date, calendar: Calendar) -> Date {
        let start = calendar.startOfDay(for: date)
        // Gregorian weekdays: 1 is Sunday, 2 Monday … 7 Saturday.
        let back = (calendar.component(.weekday, from: start) + 5) % 7
        return calendar.date(byAdding: .day, value: -back, to: start) ?? start
    }

    package static func day(_ data: HomeFeedData, now: Date, calendar: Calendar) -> HomeDay {
        let today = calendar.startOfDay(for: now)
        let tomorrow = calendar.date(byAdding: .day, value: 1, to: today) ?? today
        let horizon = calendar.date(byAdding: .day, value: lookAheadDays, to: now) ?? now
        let next = data.nextMeetingEvent.flatMap { event in
            event.startDate > now && event.startDate < horizon ? nextMeeting(event, calendar: calendar) : nil
        }
        let format = Formats(calendar)
        return HomeDay(
            today: timeline(
                day: today, events: data.events, allDay: data.allDayEvents, now: now, calendar: calendar, format: format),
            tomorrow: timeline(
                day: tomorrow, events: data.events, allDay: data.allDayEvents, now: now, calendar: calendar, format: format),
            week: week(events: data.events, allDay: data.allDayEvents, now: now, calendar: calendar),
            nextMeeting: next)
    }

    /// "Mon 14, 09:30 Release sync"; nil for no event.
    package static func nextMeeting(_ event: CalendarEvent?, calendar: Calendar) -> HomeNextMeeting? {
        guard let event else { return nil }
        let format = Formats(calendar)
        return HomeNextMeeting(
            id: event.id,
            text: "\(format.weekdayDay.string(from: event.startDate)), \(format.time.string(from: event.startDate)) \(event.title)",
            link: .calendarEvent(id: event.id))
    }

    // MARK: - Timeline

    /// `day`'s timeline from the timed `events` that overlap it and the
    /// all-day ones that cover it. Any day works: Week's expanded day uses it too.
    package static func timeline(
        day: Date, events: [CalendarEvent], allDay: [CalendarEvent], now: Date, calendar: Calendar
    ) -> HomeDayTimeline {
        timeline(day: day, events: events, allDay: allDay, now: now, calendar: calendar, format: Formats(calendar))
    }

    private static func timeline(
        day: Date, events: [CalendarEvent], allDay: [CalendarEvent], now: Date, calendar: Calendar, format: Formats
    ) -> HomeDayTimeline {
        let dayStart = calendar.startOfDay(for: day)
        let nextDay = calendar.date(byAdding: .day, value: 1, to: dayStart) ?? dayStart
        let isToday = calendar.isDate(dayStart, inSameDayAs: now)
        let shown = events
            .filter { $0.startDate < nextDay && $0.endDate > dayStart }
            .sorted { ($0.startDate, $0.id) < ($1.startDate, $1.id) }
        let meetings = layOut(shown, dayStart: dayStart, nextDay: nextDay, format: format)

        var hours: [Date] = []
        var end = dayStart
        var nowLine: Date?
        if let first = meetings.first, let last = meetings.map(\.end).max() {
            var low = hour(byAdding: -1, to: floorHour(first.start, calendar), calendar)
            var high = hour(byAdding: 1, to: ceilHour(last, calendar), calendar)
            if isToday { high = max(high, ceilHour(now, calendar)) }
            low = max(low, dayStart)
            high = min(high, nextDay)
            var cursor = low
            while cursor < high {
                hours.append(cursor)
                cursor = hour(byAdding: 1, to: cursor, calendar)
            }
            end = high
            if isToday, now >= low, now <= high { nowLine = now }
        }

        let covering = allDay.filter { covers($0, day: dayStart, calendar: calendar) }.map(\.title)
        let starting = shown.filter { $0.startDate >= dayStart }
        var detail = [format.weekdayMonthDay.string(from: dayStart)]
        detail += counts(starting)
        if isToday { detail.append("now \(format.time.string(from: now))") }
        return HomeDayTimeline(
            day: dayStart,
            hours: hours,
            end: end,
            meetings: meetings,
            allDayLine: covering.isEmpty ? nil : "All day: " + covering.joined(separator: ", "),
            nowLine: nowLine,
            overlapLines: overlapLines(meetings, format: format),
            title: title(dayStart, now: now, calendar: calendar, format: format),
            detail: detail.joined(separator: " · "))
    }

    /// The meetings clipped to the day, with their columns: a group of
    /// meetings that overlap one another (directly or through a chain)
    /// shares its column count; each takes the first column free at its start.
    private static func layOut(
        _ events: [CalendarEvent], dayStart: Date, nextDay: Date, format: Formats
    ) -> [HomeTimelineMeeting] {
        let ranges = events.map { (max($0.startDate, dayStart), min($0.endDate, nextDay)) }
        var columns = [Int](repeating: 0, count: events.count)
        var groupColumns = [Int](repeating: 1, count: events.count)
        var group: [Int] = []
        var columnEnds: [Date] = []
        var groupEnd = Date.distantPast
        func close() {
            for index in group { groupColumns[index] = columnEnds.count }
            group = []
            columnEnds = []
        }
        for (index, range) in ranges.enumerated() {
            if !group.isEmpty, range.0 >= groupEnd { close() }
            let column = columnEnds.firstIndex { $0 <= range.0 } ?? columnEnds.count
            if column == columnEnds.count { columnEnds.append(range.1) } else { columnEnds[column] = range.1 }
            columns[index] = column
            groupEnd = group.isEmpty ? range.1 : max(groupEnd, range.1)
            group.append(index)
        }
        close()
        return events.indices.map { index in
            let overlaps = ranges.indices.contains { $0 != index && overlap(ranges[$0], ranges[index]) }
            return meeting(
                events[index], start: ranges[index].0, end: ranges[index].1, column: columns[index],
                columns: groupColumns[index], overlaps: overlaps, format: format)
        }
    }

    /// One meeting from its event and its range clipped to the day.
    private static func meeting(
        _ event: CalendarEvent,
        start: Date,
        end: Date,
        column: Int,
        columns: Int,
        overlaps: Bool,
        format: Formats
    ) -> HomeTimelineMeeting {
        let startsBefore = event.startDate < start
        let endsAfter = event.endDate > end
        let realEnd = format.time.string(from: event.endDate)
        let label: String
        if startsBefore {
            label = "→ \(realEnd) \(event.title)"
        } else if endsAfter {
            label = "\(format.time.string(from: event.startDate)) → \(realEnd) \(event.title)"
        } else {
            label = "\(format.time.string(from: event.startDate)) \(event.title)"
        }
        return HomeTimelineMeeting(
            id: event.id, title: event.title, start: start, end: end, column: column, columns: columns,
            overlaps: overlaps, label: label,
            length: startsBefore || endsAfter ? nil : length(event.endDate.timeIntervalSince(event.startDate)),
            link: .calendarEvent(id: event.id))
    }

    /// Two meetings overlap when each starts before the other ends.
    private static func overlap(_ lhs: (Date, Date), _ rhs: (Date, Date)) -> Bool {
        lhs.0 < rhs.1 && rhs.0 < lhs.1
    }

    /// One line per overlapping pair, in start order: the earlier-starting
    /// one first, at its start time (the spec's copy and mockup).
    private static func overlapLines(_ meetings: [HomeTimelineMeeting], format: Formats) -> [String] {
        let ordered = meetings.sorted { ($0.start, $0.id) < ($1.start, $1.id) }
        var lines: [String] = []
        for (index, earlier) in ordered.enumerated() {
            for later in ordered[(index + 1)...] where overlap((earlier.start, earlier.end), (later.start, later.end)) {
                lines.append("\(format.time.string(from: earlier.start)) \(earlier.title) overlaps \(later.title)")
            }
        }
        return lines
    }

    /// "Today", "Tomorrow", or the weekday.
    private static func title(_ day: Date, now: Date, calendar: Calendar, format: Formats) -> String {
        if calendar.isDate(day, inSameDayAs: now) { return "Today" }
        let tomorrow = calendar.date(byAdding: .day, value: 1, to: calendar.startOfDay(for: now)) ?? now
        if calendar.isDate(day, inSameDayAs: tomorrow) { return "Tomorrow" }
        return format.weekday.string(from: day)
    }

    /// An all-day event covers the local day whose date lies in its stored
    /// UTC date range (`[start, end)`, Google's exclusive end; a one-day
    /// event with no end covers its start date).
    private static func covers(_ event: CalendarEvent, day: Date, calendar: Calendar) -> Bool {
        let key = HomeFeedBuilder.dayString(day, calendar: calendar)
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = TimeZone(identifier: "UTC") ?? calendar.timeZone
        let start = HomeFeedBuilder.dayString(event.startDate, calendar: utc)
        let end = HomeFeedBuilder.dayString(event.endDate, calendar: utc)
        return end > start ? start <= key && key < end : key == start
    }

    // MARK: - Week

    /// Seven rows, Monday to Sunday of the week containing `now`; a meeting
    /// counts on the day it starts.
    package static func week(
        events: [CalendarEvent], allDay: [CalendarEvent] = [], now: Date, calendar: Calendar
    ) -> HomeWeekSummary {
        let format = Formats(calendar)
        let start = weekStart(containing: now, calendar: calendar)
        let dates = (0..<7).compactMap { calendar.date(byAdding: .day, value: $0, to: start) }
        let end = calendar.date(byAdding: .day, value: 7, to: start) ?? start
        let days = dates.map { date -> HomeWeekDay in
            let next = calendar.date(byAdding: .day, value: 1, to: date) ?? date
            let starting = events.filter { $0.startDate >= date && $0.startDate < next }
            let ranges = starting.map { ($0.startDate, $0.endDate) }
            var overlaps = 0
            for (index, range) in ranges.enumerated() {
                overlaps += ranges[(index + 1)...].filter { overlap(range, $0) }.count
            }
            let span = starting.map(\.startDate).min().flatMap { first in
                starting.map(\.endDate).max().map { "\(format.time.string(from: first)) – \(format.time.string(from: $0))" }
            }
            return HomeWeekDay(
                date: date, title: format.weekdayDay.string(from: date), meetings: starting.count,
                overlaps: overlaps, span: span, isToday: calendar.isDate(date, inSameDayAs: now),
                timeline: timeline(day: date, events: events, allDay: allDay, now: now, calendar: calendar, format: format))
        }
        let inWeek = events.filter { $0.startDate >= start && $0.startDate < end }
        let lastDay = dates.last ?? start
        var detail = ["\(format.monthDay.string(from: start)) – \(format.monthDay.string(from: lastDay))"]
        detail += counts(inWeek)
        return HomeWeekSummary(
            start: start, end: end, days: days, meetings: inWeek.count, hours: roundedHours(inWeek),
            detail: detail.joined(separator: " · "))
    }

    // MARK: - Helpers

    /// "4 meetings", "3 h"; nothing for no meeting.
    private static func counts(_ events: [CalendarEvent]) -> [String] {
        guard !events.isEmpty else { return [] }
        return [plural(events.count, "meeting"), hoursText(roundedHours(events))]
    }

    /// The meetings' total length rounded to 0.5 h, at least 0.5 h for any meeting.
    private static func roundedHours(_ events: [CalendarEvent]) -> Double {
        guard !events.isEmpty else { return 0 }
        let seconds = events.reduce(0) { $0 + max(0, $1.endDate.timeIntervalSince($1.startDate)) }
        return max(0.5, (seconds / 1800).rounded() / 2)
    }

    /// "3 h", "1.5 h".
    private static func hoursText(_ hours: Double) -> String {
        hours == hours.rounded() ? "\(Int(hours)) h" : String(format: "%.1f h", hours)
    }

    /// "30 min", "1 h", "1 h 30 min"; nil for no length.
    private static func length(_ seconds: TimeInterval) -> String? {
        let minutes = Int(seconds / 60)
        guard minutes > 0 else { return nil }
        let (hours, rest) = (minutes / 60, minutes % 60)
        if hours == 0 { return "\(rest) min" }
        return rest == 0 ? "\(hours) h" : "\(hours) h \(rest) min"
    }

    /// "1 meeting", "3 meetings".
    fileprivate static func plural(_ count: Int, _ noun: String) -> String {
        "\(count) \(noun)\(count == 1 ? "" : "s")"
    }

    private static func floorHour(_ date: Date, _ calendar: Calendar) -> Date {
        calendar.dateInterval(of: .hour, for: date)?.start ?? date
    }

    private static func ceilHour(_ date: Date, _ calendar: Calendar) -> Date {
        let floor = floorHour(date, calendar)
        return floor == date ? date : hour(byAdding: 1, to: floor, calendar)
    }

    private static func hour(byAdding value: Int, to date: Date, _ calendar: Calendar) -> Date {
        calendar.date(byAdding: .hour, value: value, to: date) ?? date.addingTimeInterval(Double(value) * 3600)
    }

    /// One build's formatters: Gregorian English (UI text is English only)
    /// in `calendar`'s zone.
    private struct Formats {
        let time: DateFormatter
        let weekday: DateFormatter
        let weekdayDay: DateFormatter
        let weekdayMonthDay: DateFormatter
        let monthDay: DateFormatter

        init(_ calendar: Calendar) {
            func make(_ pattern: String) -> DateFormatter {
                let formatter = DateFormatter()
                formatter.locale = Locale(identifier: "en_US_POSIX")
                formatter.timeZone = calendar.timeZone
                formatter.dateFormat = pattern
                return formatter
            }
            time = make("HH:mm")
            weekday = make("EEEE")
            weekdayDay = make("EEE d")
            weekdayMonthDay = make("EEE, MMM d")
            monthDay = make("MMM d")
        }
    }
}
