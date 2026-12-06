import Foundation

/// A proposal's date-time as the card and the feed's action row show it (spec 2026-12-06-chat-compact-action-cards
/// goal 4): local and short ("Mon 7 Dec 10:00", the year added when it is not this year's), never the raw ISO value.
enum ActionDates {
    /// `iso` as a short local date-time, read in the two shapes Go's `remind_me` accepts (`normalizeRemindAt` in
    /// `internal/tools/remind.go`): RFC 3339 (an offset or `Z`, fractional seconds allowed) as that instant, and an
    /// owner-local `YYYY-MM-DDTHH:MM` as a time in `calendar`'s zone. Any other value is returned as it came.
    static func short(
        _ iso: String,
        now: Date = Date(),
        calendar: Calendar = .current,
        locale: Locale = .current
    ) -> String {
        guard let date = parse(iso, timeZone: calendar.timeZone) else { return iso }
        let sameYear = calendar.component(.year, from: date) == calendar.component(.year, from: now)
        return formatter(sameYear ? "EEE d MMM HH:mm" : "EEE d MMM yyyy HH:mm", calendar: calendar, locale: locale)
            .string(from: date)
    }

    static func parse(_ text: String, timeZone: TimeZone) -> Date? {
        let value = text.trimmingCharacters(in: .whitespaces)
        if let date = rfc3339.date(from: value) ?? rfc3339Fractional.date(from: value) { return date }
        return formatter("yyyy-MM-dd'T'HH:mm", calendar: posixCalendar(timeZone), locale: posix).date(from: value)
    }

    private static let rfc3339: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return formatter
    }()

    private static let rfc3339Fractional: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter
    }()

    private static let posix = Locale(identifier: "en_US_POSIX")

    private static func posixCalendar(_ timeZone: TimeZone) -> Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        return calendar
    }

    /// One formatter per format, calendar (its zone included) and locale, made once: `short` runs from views' bodies.
    private static func formatter(_ format: String, calendar: Calendar, locale: Locale) -> DateFormatter {
        let key = "\(format)|\(calendar.identifier)|\(calendar.timeZone.identifier)|\(locale.identifier)"
        lock.lock()
        defer { lock.unlock() }
        if let cached = formatters[key] { return cached }
        let formatter = DateFormatter()
        formatter.locale = locale
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        formatter.dateFormat = format
        formatters[key] = formatter
        return formatter
    }

    private static let lock = NSLock()
    // Guarded by `lock`.
    nonisolated(unsafe) private static var formatters: [String: DateFormatter] = [:]
}
