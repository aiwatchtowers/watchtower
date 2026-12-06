import Foundation

/// A proposal's date-time as the card and the feed's action row show it (spec 2026-12-06-chat-compact-action-cards
/// goal 4): local and short ("Mon 7 Dec 10:00", the year added when it is not this year's), never the raw ISO value.
public enum ActionDates {
    /// `iso` as a short local date-time: an ISO 8601 value with an offset (or `Z`) is read as that instant, one without
    /// as a time in `calendar`'s zone. A value that reads as neither is returned as it came.
    public static func short(
        _ iso: String,
        now: Date = Date(),
        calendar: Calendar = .current,
        locale: Locale = .current
    ) -> String {
        guard let date = parse(iso, timeZone: calendar.timeZone) else { return iso }
        let formatter = DateFormatter()
        formatter.locale = locale
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        let sameYear = calendar.component(.year, from: date) == calendar.component(.year, from: now)
        formatter.dateFormat = sameYear ? "EEE d MMM HH:mm" : "EEE d MMM yyyy HH:mm"
        return formatter.string(from: date)
    }

    static func parse(_ text: String, timeZone: TimeZone) -> Date? {
        let value = text.trimmingCharacters(in: .whitespaces)
        let withOffset = ISO8601DateFormatter()
        for options: ISO8601DateFormatter.Options in [[.withInternetDateTime], [.withInternetDateTime, .withFractionalSeconds]] {
            withOffset.formatOptions = options
            if let date = withOffset.date(from: value) { return date }
        }
        let local = DateFormatter()
        local.locale = Locale(identifier: "en_US_POSIX")
        local.calendar = Calendar(identifier: .gregorian)
        local.timeZone = timeZone
        for format in ["yyyy-MM-dd'T'HH:mm:ss", "yyyy-MM-dd'T'HH:mm", "yyyy-MM-dd HH:mm:ss", "yyyy-MM-dd HH:mm"] {
            local.dateFormat = format
            if let date = local.date(from: value) { return date }
        }
        return nil
    }
}
