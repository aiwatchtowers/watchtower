import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// Today's brief as Brief of the day shows it (Inbox redesign spec §5): the
/// feed's own brief card for today (`brief-<today>`), never one recounted
/// here. Its one-line title is Go's (`LegacySection.dayTitle`); its meetings
/// are the plan's timed items with their times in the owner's zone; its
/// urgent items are the brief's high-priority attention items. Home derives
/// no conflict: the feed carries none for the plan, so none is shown. nil while
/// today has no brief: no card, or only today's placeholder (no item and no
/// attention item yet).
struct HomeBriefOfTheDay: Equatable {
    struct Meeting: Equatable, Identifiable {
        let id: Int64
        /// "10:00", in the calendar's zone.
        let time: String
        let title: String
    }

    static let meetingsShown = 5

    let cardID: String
    /// "3 meetings · 1 urgent", "Your day".
    let dayTitle: String
    /// The first `meetingsShown`, by start.
    let meetings: [Meeting]
    /// The meetings past `meetingsShown`.
    let moreMeetings: Int
    let urgent: [String]

    @MainActor
    init?(feed: Feed, now: Date, calendar: Calendar) {
        let id = "brief-" + HomeFeedBuilder.dayString(now, calendar: calendar)
        guard let card = feed.cards.first(where: { $0.id == id }), let legacy = card.legacy,
              legacy.kind == .morningBrief, !legacy.items.isEmpty || !legacy.attention.isEmpty else { return nil }
        cardID = id
        dayTitle = legacy.dayTitle
        let timed = legacy.items
            .compactMap { item in HomeFeedQueries.parse(item.stamp).map { (item, $0) } }
            .sorted { $0.1 < $1.1 }
        let all = timed.map { item, start in
            Meeting(id: item.id, time: FeedTime.string(start, "HH:mm", calendar), title: item.title)
        }
        meetings = Array(all.prefix(Self.meetingsShown))
        moreMeetings = all.count - meetings.count
        urgent = legacy.attention.filter { $0.priority == "high" }.map(\.text)
    }
}

/// A Brief of the day read that can fail on its own, each with its Retry.
enum HomeBriefPart: Hashable {
    /// The Inbox feed, where today's brief comes from.
    case brief
    case calendar
    case targets
}

/// What Brief of the day draws besides the local feed: today's brief (nil
/// before it exists or before the first read), whether the Inbox read
/// failed, and the readiness line shown before the brief.
struct HomeBriefState: Equatable {
    var brief: HomeBriefOfTheDay?
    var briefFailed = false
    /// "Brief at 8:00 AM", the Getting ready or the turned-off line; nil
    /// before the readiness is known.
    var readiness: String?
}

/// Home's Brief of the day (Inbox redesign spec §5, mockup `final.html`
/// §6). With today's brief: its meetings with their times, what is
/// urgent, the targets due, and **Whole brief ›**, which opens the brief in the
/// Inbox (an owner open: it marks it read). Before the brief: the
/// readiness line, then the meeting in progress, today's later meetings,
/// the targets due and the next day with meetings, read from the calendar
/// and the targets directly. A read that failed — the Inbox, the calendar,
/// the targets — shows "Couldn't read today's plan." with Retry for the
/// parts that failed, and the day is never drawn as empty.
struct HomeBriefZoneView: View {
    let feed: HomeFeed
    var state = HomeBriefState()
    let onLink: (HomeLink) -> Void
    /// Whole brief ›: the Inbox on this card.
    var onOpenBrief: (String) -> Void = { _ in }
    var onRetry: (Set<HomeBriefPart>) -> Void = { _ in }
    /// The builder's calendar: its zone formats every time.
    var calendar: Calendar = .current

    static let failedLine = "Couldn't read today's plan."

    var body: some View {
        HomeZone(title: "Daily brief", detail: state.brief?.dayTitle) {
            if let brief = state.brief {
                Button("Whole brief ›") { onOpenBrief(brief.cardID) }
            }
        } content: {
            // Each row at its own height even when the grid measures the
            // Day slot's floor (height 0): the brief has no scrolling body,
            // so its floor is its content.
            Group { rows }
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    @ViewBuilder private var rows: some View {
        let failed = Self.failedParts(feed, state)
        if !failed.isEmpty {
            HStack(spacing: Spacing.regular) {
                Image(systemName: "exclamationmark.triangle")
                    .foregroundStyle(Tone.warning)
                    .accessibilityHidden(true)
                Text(Self.failedLine)
                    .foregroundStyle(.secondary)
                Spacer(minLength: Spacing.regular)
                Button("Retry") { onRetry(failed) }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
            .padding(.vertical, Spacing.small)
            .homeZoneInset()
        }
        if let brief = state.brief {
            briefRows(brief)
        } else {
            beforeTheBrief(failed: failed)
        }
    }

    /// The parts whose read failed: the Inbox always (today's brief may be
    /// there unseen) and the targets always (their due lines show with or
    /// without the brief); the calendar only while it stands in for the brief.
    static func failedParts(_ feed: HomeFeed, _ state: HomeBriefState) -> Set<HomeBriefPart> {
        var parts: Set<HomeBriefPart> = state.briefFailed ? [.brief] : []
        if feed.failed.contains(.targets) { parts.insert(.targets) }
        if state.brief == nil, feed.failed.contains(.calendar) { parts.insert(.calendar) }
        return parts
    }

    /// The readiness line before today's brief: when it comes ("Brief at
    /// 8:00 AM", the next cycle), or why it does not (off, a source to
    /// connect, Getting ready's line); nil before the readiness is known.
    static func readinessLine(_ readiness: Readiness?, briefingHour: Int) -> String? {
        switch readiness {
        case nil: return nil
        case .ready?, .scheduled(.at)?: return "Brief at \(hourLabel(briefingHour))"
        case .scheduled(let eta)?: return "Brief \(FeatureReadiness.phrase(eta))"
        case .off?: return "The brief is off — turn it on in Settings → Features."
        case let readiness?: return "Brief: \(FeatureReadiness.line(readiness))"
        }
    }

    /// "8:00 AM", "1:00 PM".
    static func hourLabel(_ hour: Int) -> String {
        let suffix = hour < 12 ? "AM" : "PM"
        let twelve = hour.isMultiple(of: 12) ? 12 : hour % 12
        return "\(twelve):00 \(suffix)"
    }

    @ViewBuilder
    private func briefRows(_ brief: HomeBriefOfTheDay) -> some View {
        ForEach(brief.meetings) { meeting in
            HStack(spacing: FeedRowMetrics.spacing) {
                Text(meeting.time)
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .frame(width: FeedRowMetrics.time, alignment: .leading)
                Text(meeting.title)
                    .lineLimit(1)
                    .truncationMode(.tail)
                Spacer(minLength: 0)
            }
            .padding(.vertical, Spacing.tight)
            .homeZoneInset()
        }
        if brief.moreMeetings > 0 {
            FeedStatusLine(text: "\(brief.moreMeetings) more in the brief")
        }
        if !brief.urgent.isEmpty {
            Text("Urgent: " + brief.urgent.joined(separator: ", "))
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.top, Spacing.small)
                .homeZoneInset()
        }
        dueLines
    }

    /// "— Due today: …" and "— Overdue: …" from the targets read, with or
    /// without today's brief.
    @ViewBuilder
    private var dueLines: some View {
        if let line = Self.dueLine(feed.due, overdue: false) {
            FeedDueLine(text: line) { onLink(Self.dueLink(feed.due.filter { !$0.overdue })) }
        }
        if let line = Self.dueLine(feed.due, overdue: true) {
            FeedDueLine(text: line) { onLink(Self.dueLink(feed.due.filter(\.overdue))) }
        }
    }

    @ViewBuilder
    private func beforeTheBrief(failed: Set<HomeBriefPart>) -> some View {
        if let readiness = state.readiness {
            Text(readiness)
                .font(.callout)
                .foregroundStyle(.secondary)
                .padding(.bottom, Spacing.tight)
                .homeZoneInset()
        }
        if let ongoing = feed.ongoing {
            FeedEventRow(event: ongoing, muted: false, calendar: calendar, onLink: onLink)
        }
        ForEach(feed.laterToday) { event in
            FeedEventRow(event: event, muted: false, calendar: calendar, onLink: onLink)
        }
        dueLines
        // A failed read is never "nothing else".
        if failed.isEmpty, feed.ongoing == nil, feed.laterToday.isEmpty, feed.due.isEmpty {
            FeedStatusLine(text: "Nothing else today.")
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

    /// "Due today: Q1 budget, Release notes" or "Overdue: …"; nil for none.
    static func dueLine(_ due: [FeedDue], overdue: Bool) -> String? {
        let titles = due.filter { $0.overdue == overdue }.map(\.title)
        guard !titles.isEmpty else { return nil }
        return (overdue ? "Overdue: " : "Due today: ") + titles.joined(separator: ", ")
    }

    /// One target opens itself; several open Targets.
    private static func dueLink(_ due: [FeedDue]) -> HomeLink {
        due.count == 1 ? due[0].link : .targets
    }
}

/// "— Due today: …": the targets due, under the meetings, in their column.
private struct FeedDueLine: View {
    let text: String
    let onOpen: () -> Void

    var body: some View {
        Button(action: onOpen) {
            HStack(spacing: FeedRowMetrics.spacing) {
                Text("—")
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .frame(width: FeedRowMetrics.time, alignment: .leading)
                Text(text)
                    .lineLimit(2)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
            .kitRow(isSelected: false)
        }
        .buttonStyle(.plain)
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
                Chip(text: event.chip, color: event.isOngoing ? Tone.now : Tone.meeting)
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

/// The zone's one-line states: "Nothing else today.", "N more in the brief".
private struct FeedStatusLine: View {
    let text: String

    var body: some View {
        Text(text)
            .foregroundStyle(.secondary)
            .padding(.leading, FeedRowMetrics.textInset)
        .padding(.vertical, Spacing.compact)
    }
}
