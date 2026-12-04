import Foundation
import WatchtowerInterface

extension ActionStripViewModel {
    /// A replay's params (`replayFailure`). A request that may have landed is
    /// sent as it was — the same key, so while its answer is the one lost the
    /// client re-sends its request_id and Go answers from its ledger (after
    /// Go's `unknown` the client has dropped the id: a new one, the same
    /// snooze) — unless its snooze already ended (`until` at or before
    /// `now`). Otherwise — refused, never sent, or ended — a snooze's end is
    /// told again from `now`; any other request is sent as it was.
    nonisolated package static func replayed(
        _ params: ActParams,
        press: InboxRowPress,
        mayHaveLanded: Bool,
        now: Date,
        calendar: Calendar = .current
    ) -> ActParams {
        if mayHaveLanded, !snoozeEnded(params.until, now: now, calendar: calendar) { return params }
        var params = params
        switch press {
        case .snoozeHour:
            params.until = ISO8601DateFormatter().string(from: now.addingTimeInterval(3600))
        case let .snooze(duration):
            if let until = snoozeDate(duration, now: now, calendar: calendar) { params.until = until }
        default:
            break
        }
        return params
    }

    /// Whether a snooze's `until` (an ISO8601 moment, or a day starting at its
    /// local midnight) is at or before `now`; false without one.
    nonisolated static func snoozeEnded(_ until: String?, now: Date, calendar: Calendar) -> Bool {
        guard let until else { return false }
        if let moment = ISO8601DateFormatter().date(from: until) { return moment <= now }
        let day = DateFormatter()
        day.locale = Locale(identifier: "en_US_POSIX")
        day.calendar = calendar
        day.timeZone = calendar.timeZone
        day.dateFormat = "yyyy-MM-dd"
        guard let start = day.date(from: until) else { return false }
        return calendar.startOfDay(for: start) <= now
    }
}
