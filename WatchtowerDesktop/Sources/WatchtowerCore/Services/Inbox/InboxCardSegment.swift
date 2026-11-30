import Foundation
import WatchtowerInterface

/// A segment of the Inbox card pane's header (Inbox redesign Task 10, mockup
/// §1, §2, §7): Card, or Today and History for the brief, then Automation.
package enum InboxCardSegment: String, CaseIterable, Sendable {
    case card, today, history, automation

    package var title: String {
        switch self {
        case .card: "Card"
        case .today: "Today"
        case .history: "History"
        case .automation: "Automation"
        }
    }

    /// The brief's Today and History, any other card's Card; then Automation
    /// only when an automation is behind the card (P9). A native approval
    /// has none, so it gets Card alone, and the pane hides the tab row.
    package static func segments(for card: Card) -> [Self] {
        let own: [Self] = isBrief(card) ? [.today, .history] : [.card]
        return card.automation == nil ? own : own + [.automation]
    }

    package static func isBrief(_ card: Card) -> Bool {
        card.legacy?.kind == .morningBrief
    }
}

/// The card pane status bar's words (mockup §1, §2, §7): what the card is,
/// then its facts, "·"-joined by the view. Every word is from the feed.
package enum InboxCardCrumbs {
    package static let needsApproval = "Needs approval"
    package static let dailyBrief = "Daily brief"
    package static let gone = "Gone"
    package static let history = "History"

    /// `card`'s crumbs under `segment`. `entry` is its list row (an exploded
    /// thread row speaks for its thread), `shownDay` the brief's day on
    /// screen (`ActionStripViewModel.shownBriefDay`).
    package static func crumbs(
        card: Card,
        entry: InboxListEntry?,
        segment: InboxCardSegment,
        shownDay: Card?,
        now: Date,
        timeZone: TimeZone = .current,
        historyPaged: Bool = false
    ) -> [String] {
        let own = cardCrumbs(card, entry: entry, shownDay: shownDay, now: now, timeZone: timeZone)
        switch segment {
        case .automation:
            return [own.first ?? card.title, InboxCardSegment.automation.title]
        case .history:
            return [dailyBrief, history, historyCount(card.legacy, paged: historyPaged)]
        case .card, .today:
            return own
        }
    }

    private static func cardCrumbs(
        _ card: Card, entry: InboxListEntry?, shownDay: Card?, now: Date, timeZone: TimeZone
    ) -> [String] {
        if InboxCardSegment.isBrief(card) {
            let day = shownDay ?? card
            let stamp = parse(day.stamp)
            return nonEmpty([dailyBrief, dayLabel(briefDate(day.id) ?? ""),
                             stamp.map { clockLabel($0, timeZone) } ?? ""])
        }
        if let approval = card.approval {
            let detail = entry?.detail ?? (approval.reason.isEmpty ? approval.summary : approval.reason)
            return nonEmpty([statusWord(approval.status), approval.proposer.isEmpty ? card.sourceLine : approval.proposer,
                             firstLine(detail), age(card, now: now)])
        }
        if let entry, entry.refKey != nil {
            return nonEmpty([entry.nextStep ?? "", entry.meta])
        }
        if card.cardKind == .reminder || ActionStripViewModel.isReminder(card) {
            return nonEmpty(["Reminder", entry?.meta ?? ""])
        }
        if card.legacy != nil {
            return nonEmpty([card.sourceLine, card.preview])
        }
        return nonEmpty([card.sourceLine, age(card, now: now)])
    }

    /// History's size, only as far as it is known: "12 days" when the page
    /// holds every day, "Last 30 days" when older ones exist, "Older days"
    /// on an older page.
    package static func historyCount(_ legacy: LegacySection?, paged: Bool) -> String {
        let days = legacy?.history.count ?? 0
        let count = days == 1 ? "1 day" : "\(days) days"
        if paged { return "Older days" }
        return legacy?.historyMore == true ? "Last \(count)" : count
    }

    /// An approval's state in a word: waiting, failed, running or settled.
    package static func statusWord(_ status: String) -> String {
        switch status {
        case "failed": "Failed"
        case "approved", "executing": "Running"
        case "applied": "Done"
        case "rejected": "Rejected"
        default: needsApproval
        }
    }

    /// The day of a brief card id ("brief-2026-11-27" → "2026-11-27").
    package static func briefDate(_ cardID: String) -> String? {
        cardID.hasPrefix("brief-") ? String(cardID.dropFirst("brief-".count)) : nil
    }

    /// The latest History day before `date`; nil at History's end.
    package static func previousDay(before date: String, history: [BriefDay]) -> BriefDay? {
        history.filter { $0.date < date }.max { $0.date < $1.date }
    }

    /// "‹ Fri 27": the status bar's way to the day before.
    package static func previousDayLabel(_ date: String) -> String {
        "‹ " + reformat(date, weekdayDay)
    }

    /// "Fri, Nov 27" (History's rows, the brief's crumbs); the raw string when it does not parse.
    package static func dayLabel(_ date: String) -> String {
        reformat(date, weekdayMonthDay)
    }

    // MARK: - Helpers

    private static func reformat(_ date: String, _ formatter: DateFormatter) -> String {
        guard let day = dayParser.date(from: date) else { return date }
        return formatter.string(from: day)
    }

    /// "8:00 AM" in `timeZone` (the owner's: a new formatter only for another zone).
    private static func clockLabel(_ date: Date, _ timeZone: TimeZone) -> String {
        let formatter = timeZone == clockFormatter.timeZone ? clockFormatter : makeFormatter("h:mm a", timeZone)
        return formatter.string(from: date)
    }

    private static let utc = TimeZone(identifier: "UTC") ?? .current
    private static let dayParser = makeFormatter("yyyy-MM-dd", utc)
    private static let weekdayDay = makeFormatter("EEE d", utc)
    private static let weekdayMonthDay = makeFormatter("EEE, MMM d", utc)
    private static let clockFormatter = makeFormatter("h:mm a", .current)

    private static func makeFormatter(_ pattern: String, _ timeZone: TimeZone) -> DateFormatter {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = timeZone
        formatter.dateFormat = pattern
        return formatter
    }

    private static func parse(_ stamp: String) -> Date? {
        guard !stamp.isEmpty else { return nil }
        if let date = try? Date.ISO8601FormatStyle().parse(stamp) { return date }
        return try? Date.ISO8601FormatStyle(includingFractionalSeconds: true).parse(stamp)
    }

    /// "12 min", "2 h" since the card's stamp; "" without one.
    private static func age(_ card: Card, now: Date) -> String {
        parse(card.stamp).map { AutomationCardPresentation.relative(now.timeIntervalSince($0)) } ?? ""
    }

    private static func firstLine(_ text: String) -> String {
        text.split(separator: "\n", maxSplits: 1).first.map(String.init) ?? ""
    }

    private static func nonEmpty(_ parts: [String]) -> [String] {
        parts.filter { !$0.isEmpty }
    }
}
