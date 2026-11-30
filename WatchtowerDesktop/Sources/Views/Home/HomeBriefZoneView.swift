import SwiftUI
import WatchtowerCore

/// Home's Brief of the day (Inbox redesign spec §5, mockup `final.html`
/// §6): today's meetings and the targets due, the one in progress first,
/// then the next day with meetings once today has none left. A calendar or
/// targets read that failed says so and never reads as an empty day.
/// (Task 16 adds today's brief card and the readiness line.)
struct HomeBriefZoneView: View {
    let feed: HomeFeed
    let onLink: (HomeLink) -> Void
    /// The builder's calendar: its zone formats every time.
    var calendar: Calendar = .current

    var body: some View {
        HomeZone(title: "Daily brief") {
            if let ongoing = feed.ongoing {
                FeedEventRow(event: ongoing, muted: false, calendar: calendar, onLink: onLink)
            }
            ForEach([FeedSource.calendar, .reminders, .targets].filter(feed.failed.contains), id: \.self) { source in
                FeedStatusLine(text: Self.failureLine(source), icon: .failed)
            }
            if feed.laterToday.isEmpty {
                // A failed source of today's items is never "nothing else".
                if feed.failed.isDisjoint(with: [.calendar, .reminders, .targets]) {
                    FeedStatusLine(text: "Nothing else today.", icon: nil)
                }
            } else {
                ForEach(feed.laterToday) { event in
                    FeedEventRow(event: event, muted: false, calendar: calendar, onLink: onLink)
                }
            }
            if let day = feed.nextDay {
                // Space, not a divider, sets the next day apart.
                Text(day.title)
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .homeZoneInset()
                    .padding(.top, Spacing.medium)
                    .padding(.bottom, Spacing.tight)
                ForEach(day.events) { event in
                    FeedEventRow(event: event, muted: true, calendar: calendar, onLink: onLink)
                }
            }
        }
    }

    /// "Couldn't read <source> — see the log."
    static func failureLine(_ source: FeedSource) -> String {
        let name = switch source {
        case .inbox: "Slack and mail"
        case .reminders: "reminders"
        case .proposals: "proposals"
        case .automations: "automation notes"
        case .targets: "targets"
        case .calendar: "the calendar"
        }
        return "Couldn't read \(name) — see the log."
    }
}

/// The zone's column widths, shared by events and the lines under them.
private enum FeedRowMetrics {
    static let time: CGFloat = 44
    static let chip: CGFloat = 72
    static let spacing = Spacing.cozy
    /// Where a row's text starts: past the row plate's inset and the time column.
    static let textInset: CGFloat = Spacing.regular + time + spacing
}

/// One event of the day: time · chip · title on a kit row, "Prep ready" when the
/// meeting has a prep. The next one is bold; one in progress reads "now" on
/// a soft `Tone.now` tint.
struct FeedEventRow: View {
    let event: FeedEvent
    /// The next day's rows: secondary, never bold.
    let muted: Bool
    let calendar: Calendar
    let onLink: (HomeLink) -> Void

    var body: some View {
        Button { onLink(event.link) } label: {
            HStack(alignment: .center, spacing: FeedRowMetrics.spacing) {
                Text(event.isOngoing ? "now" : FeedTime.string(event.start, "HH:mm", calendar))
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(event.isOngoing ? AnyShapeStyle(Tone.now) : AnyShapeStyle(.secondary))
                    .frame(width: FeedRowMetrics.time, alignment: .leading)
                Chip(text: event.chip, color: event.isOngoing ? Tone.now : Tone.feedEvent(event.id))
                    .lineLimit(1)
                    .frame(width: FeedRowMetrics.chip, alignment: .leading)
                HStack(spacing: Spacing.small) {
                    Text(event.title)
                        .fontWeight(event.isNext && !muted ? .semibold : .regular)
                        .foregroundStyle(muted ? .secondary : .primary)
                    if let duration = Self.duration(event) {
                        Text("· \(duration)")
                            .foregroundStyle(.tertiary)
                    }
                }
                .lineLimit(1)
                .truncationMode(.tail)
                .frame(maxWidth: .infinity, alignment: .leading)
                if event.prepReady {
                    Chip(text: "Prep ready", color: Tone.success)
                }
            }
            .kitRow(isSelected: false)
            .background(
                event.isOngoing ? Tone.now.opacity(ChipTint.fillOpacity) : .clear,
                in: RoundedRectangle(cornerRadius: Radius.row, style: .continuous))
        }
        .buttonStyle(.plain)
    }

    /// "30 min", "1 h", "1 h 30 min" for a meeting; nil for a point in time.
    static func duration(_ event: FeedEvent) -> String? {
        guard case .event = event.id, !event.isOngoing else { return nil }
        let minutes = Int(event.end.timeIntervalSince(event.start) / 60)
        guard minutes > 0 else { return nil }
        let hours = minutes / 60
        let rest = minutes % 60
        if hours == 0 { return "\(rest) min" }
        return rest == 0 ? "\(hours) h" : "\(hours) h \(rest) min"
    }
}

/// Formats a feed time in the given calendar's zone — never a formatter
/// without one, which would follow the process zone instead of the builder's.
/// Every row formats on every layout pass, so the formatters are made once
/// per pattern and calendar (the calendar carries the zone) and reused;
/// views only, hence main-actor.
@MainActor
enum FeedTime {
    private struct Key: Hashable {
        let pattern: String
        let calendar: Calendar
    }

    /// A few patterns times the builder's calendar; the bound only guards a
    /// caller cycling calendars.
    private static let cacheLimit = 32
    private static var formatters: [Key: DateFormatter] = [:]

    static func string(_ date: Date, _ pattern: String, _ calendar: Calendar) -> String {
        formatter(pattern, calendar).string(from: date)
    }

    static func formatter(_ pattern: String, _ calendar: Calendar) -> DateFormatter {
        let key = Key(pattern: pattern, calendar: calendar)
        if let cached = formatters[key] { return cached }
        if formatters.count >= cacheLimit { formatters.removeAll() }
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        formatter.dateFormat = pattern
        formatters[key] = formatter
        return formatter
    }
}

/// The zone's one-line states: "Nothing else today." or a failed source.
private struct FeedStatusLine: View {
    enum Icon { case failed }

    let text: String
    let icon: Icon?

    var body: some View {
        HStack(spacing: Spacing.regular) {
            if icon == .failed {
                Image(systemName: "exclamationmark.triangle").foregroundStyle(Tone.warning).accessibilityHidden(true)
            }
            Text(text)
                .foregroundStyle(.secondary)
        }
        .padding(.leading, FeedRowMetrics.textInset)
        .padding(.vertical, Spacing.compact)
    }
}
