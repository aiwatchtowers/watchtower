import Foundation

/// Turns the feed read into Brief of the day's local half: the meeting in
/// progress, today's later meetings, the targets due today or overdue, and
/// the first later day with meetings. Pure: no read, no clock of its own.
package enum HomeFeedBuilder {
    /// How many days ahead the next day with meetings is looked for.
    package static let nextDayHorizonDays = 3

    private static let nextDayLimit = 3
    private static let soonMinutes = 60

    package static func feed(_ data: HomeFeedData, now: Date, calendar: Calendar) -> HomeFeed {
        let today = events(data, now: now, calendar: calendar)
        let due = due(data, now: now, calendar: calendar)
        return HomeFeed(
            ongoing: today.ongoing,
            laterToday: today.later,
            due: due.today,
            dueTomorrow: due.tomorrow,
            nextDay: nextDay(data, now: now, calendar: calendar),
            failed: data.failed
        )
    }

    // MARK: - Due today

    /// Every target the read returned (overdue, due today or tomorrow,
    /// PROJ-01 already applied), in its due order: tomorrow's apart; the
    /// rest overdue when its day, or its time, passed.
    private static func due(
        _ data: HomeFeedData, now: Date, calendar: Calendar
    ) -> (today: [FeedDue], tomorrow: [FeedDue]) {
        let today = dayString(now, calendar: calendar)
        let next = calendar.date(byAdding: .day, value: 1, to: calendar.startOfDay(for: now)) ?? now
        let tomorrow = dayString(next, calendar: calendar)
        var result: (today: [FeedDue], tomorrow: [FeedDue]) = ([], [])
        for target in data.targets {
            let day = String(target.dueDate.prefix(10))
            if day == tomorrow {
                result.tomorrow.append(FeedDue(id: target.id, title: target.text, overdue: false))
                continue
            }
            guard day < tomorrow else { continue }
            let overdue = target.dueDate.contains("T")
                ? dueInstant(target.dueDate, calendar: calendar) <= now
                : day < today
            result.today.append(FeedDue(id: target.id, title: target.text, overdue: overdue))
        }
        return result
    }

    // MARK: - Meetings

    private static func events(
        _ data: HomeFeedData, now: Date, calendar: Calendar
    ) -> (ongoing: FeedEvent?, later: [FeedEvent]) {
        var ongoing: FeedEvent?
        var later: [FeedEvent] = []
        for event in data.events.sorted(by: { $0.startDate < $1.startDate }) {
            if event.startDate <= now, now < event.endDate {
                if ongoing == nil {
                    ongoing = feedEvent(event, data, chip: "until \(format("HH:mm", event.endDate, calendar))",
                                        isNext: false, isOngoing: true)
                }
            } else if event.startDate > now, calendar.isDate(event.startDate, inSameDayAs: now) {
                later.append(feedEvent(event, data, chip: "Meeting", isNext: false, isOngoing: false))
            }
        }
        // The first upcoming meeting says how soon it starts.
        if let first = later.indices.first {
            let minutes = Int(later[first].start.timeIntervalSince(now) / 60)
            let old = later[first]
            later[first] = FeedEvent(
                id: old.id, start: old.start, end: old.end, title: old.title,
                chip: minutes < 1 ? "now" : minutes < soonMinutes ? "in \(minutes) min" : old.chip,
                prepReady: old.prepReady, isNext: true, isOngoing: false, link: old.link)
        }
        return (ongoing, later)
    }

    /// The first day after today with meetings, within the horizon; meetings only.
    private static func nextDay(_ data: HomeFeedData, now: Date, calendar: Calendar) -> FeedDay? {
        let startOfDay = calendar.startOfDay(for: now)
        for offset in 1...nextDayHorizonDays {
            guard let day = calendar.date(byAdding: .day, value: offset, to: startOfDay) else { continue }
            let events = data.events
                .filter { calendar.isDate($0.startDate, inSameDayAs: day) }
                .sorted { $0.startDate < $1.startDate }
            guard !events.isEmpty else { continue }
            return FeedDay(
                title: offset == 1 ? "Tomorrow" : format("EEEE", day, calendar),
                events: events.prefix(nextDayLimit).map {
                    feedEvent($0, data, chip: "Meeting", isNext: false, isOngoing: false)
                })
        }
        return nil
    }

    private static func feedEvent(
        _ event: CalendarEvent, _ data: HomeFeedData, chip: String, isNext: Bool, isOngoing: Bool
    ) -> FeedEvent {
        FeedEvent(
            id: .event(event.id), start: event.startDate, end: event.endDate, title: event.title, chip: chip,
            prepReady: data.prepEventIDs.contains(event.id), isNext: isNext, isOngoing: isOngoing,
            link: .calendarEvent(id: event.id))
    }

    // MARK: - Helpers

    /// `date` as "yyyy-MM-dd" in `calendar`'s zone — `TargetQueries.todayDateString()`'s
    /// form. Gregorian (the POSIX locale's), so it matches the stored columns
    /// whatever calendar the owner uses.
    package static func dayString(_ date: Date, calendar: Calendar) -> String {
        let fmt = DateFormatter()
        fmt.locale = Locale(identifier: "en_US_POSIX")
        fmt.timeZone = calendar.timeZone
        fmt.dateFormat = "yyyy-MM-dd"
        return fmt.string(from: date)
    }

    /// A target's "yyyy-MM-dd[THH:mm]" due date as local wall-clock time; a
    /// bare day is its midnight.
    private static func dueInstant(_ due: String, calendar: Calendar) -> Date {
        let fmt = DateFormatter()
        fmt.locale = Locale(identifier: "en_US_POSIX")
        fmt.timeZone = calendar.timeZone
        fmt.dateFormat = due.contains("T") ? "yyyy-MM-dd'T'HH:mm" : "yyyy-MM-dd"
        return fmt.date(from: String(due.prefix(due.contains("T") ? 16 : 10))) ?? .distantPast
    }

    /// Gregorian (the POSIX locale's) in `calendar`'s zone.
    private static func format(_ pattern: String, _ date: Date, _ calendar: Calendar) -> String {
        let fmt = DateFormatter()
        fmt.locale = Locale(identifier: "en_US_POSIX")
        fmt.timeZone = calendar.timeZone
        fmt.dateFormat = pattern
        return fmt.string(from: date)
    }
}
