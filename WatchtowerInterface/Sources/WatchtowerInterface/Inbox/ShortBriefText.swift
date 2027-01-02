import Foundation

/// The words of a brief's few lines (`LegacySection.short`), the same on the
/// Mac and on the phone. Go decides which lines there are
/// (docs/superpowers/specs/2026-12-30-short-brief-design.md); this only
/// says them.
public enum ShortBriefText {
    /// The row that opens and closes the full brief, under the lines.
    public static let whatElse = "What else happened"

    public static let reply = "Reply"
    public static let prepare = "Prepare"
    public static let open = "Open"
    /// Open's name while the line is open in place (the phone's target).
    public static let close = "Close"

    /// The title of the line's one button. Nil: the line has none, also when
    /// the tower names an action or a kind this version does not know.
    public static func button(_ line: BriefLine, isOpen: Bool = false) -> String? {
        if case .unknown = line.refKind { return nil }
        switch line.action {
        case .reply: return reply
        case .prepare: return prepare
        case .open: return isOpen ? close : open
        case .unknown: return nil
        }
    }

    /// Why the line is here. A meeting's hour is told in `timeZone`: "You run
    /// it, starts at 11:00".
    public static func reason(_ line: BriefLine, timeZone: TimeZone) -> String {
        guard let start = start(line) else { return line.reason }
        return "\(line.reason), starts at \(InboxTime.clock(start, timeZone: timeZone))"
    }

    /// When a meeting's line leaves the brief: the client reads the feed
    /// again then. Nil for every other line.
    public static func start(_ line: BriefLine) -> Date? {
        line.refKind == .event ? InboxTime.parse(line.start) : nil
    }

    /// What a brief without lines says; nil when it says nothing and only the
    /// full brief is drawn.
    public static func sentence(_ short: ShortBrief) -> String? {
        switch short.sentence {
        case .nothingUrgent: return "Nothing of yours is urgent today"
        case .nothingDue where short.waiting > 0:
            return "Nothing is due today. \(short.waiting) in your Inbox \(short.waiting == 1 ? "waits" : "wait") for you."
        case .nothingDue: return "Nothing is due today."
        case .unknown: return nil
        }
    }
}
