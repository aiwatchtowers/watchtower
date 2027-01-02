import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// Today's brief as Day shows it (Inbox redesign spec §5): the feed's own
/// brief card for today (`brief-<today>`), never one recounted here. Day
/// draws its urgent items (the brief's high-priority attention items) and
/// opens it with **Whole brief ›**; the meetings come from the calendar. Its
/// one-line title is Go's (`LegacySection.dayTitle`); its meetings are the
/// plan's timed items with their times in the owner's zone. nil while today
/// has no brief: no card, or only today's placeholder (no item and no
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

/// A Day read that can fail on its own, each with its Retry.
enum HomeBriefPart: Hashable {
    /// The Inbox feed, where today's brief comes from.
    case brief
    case calendar
    case targets
}

/// What Day draws besides the local feed: today's brief (nil before it
/// exists or before the first read), whether the Inbox read failed, and the
/// readiness line shown before the brief.
struct HomeBriefState: Equatable {
    var brief: HomeBriefOfTheDay?
    var briefFailed = false
    /// "Brief at 8:00 AM", "Next brief tomorrow at 8:00 AM", the Getting ready or the turned-off line; nil
    /// before the readiness is known.
    var readiness: String?
}

/// Home's Day block (Home switches spec, "2 · Day"): the header with the
/// Today / Tomorrow / Week switch and **Meetings ›**, the title line, then
/// the body — an hour timeline for today or tomorrow, or the week's seven
/// rows, a clicked row expanding into its day's timeline in place — and the
/// lines under it (Urgent, the due lines, the overlaps, **Whole brief ›**
/// on Today; Due tomorrow and the overlaps on Tomorrow; the next meeting and
/// the hint on Week). The body fills the block and scrolls inside it when
/// its content is taller; the header, the title line and the lines under it
/// stay put. A read that failed says "Couldn't read today's plan." with
/// Retry for the parts that failed, and the day is never drawn as empty.
struct HomeDayZoneView: View {
    let day: HomeDay
    let feed: HomeFeed
    var state = HomeBriefState()
    /// The switch (`HomeSwitches.day`); only the owner's press changes it.
    let view: HomeDayView
    let onView: (HomeDayView) -> Void
    let onLink: (HomeLink) -> Void
    /// Whole brief ›: the Inbox on this card.
    var onOpenBrief: (String) -> Void = { _ in }
    var onRetry: (Set<HomeBriefPart>) -> Void = { _ in }
    /// The builder's calendar: its zone formats every time.
    var calendar: Calendar = .current

    /// Week's expanded day: view state, never written anywhere; each launch
    /// and each switch back to Week starts with every day collapsed.
    @State private var expandedDay: Date?

    static let failedLine = "Couldn't read today's plan."
    static let weekHint = "Click a day to see its timeline."

    var body: some View {
        HomeDayContent(
            day: day, feed: feed, state: state, view: view, onView: onView, onLink: onLink, onOpenBrief: onOpenBrief,
            onRetry: onRetry, calendar: calendar, expandedDay: expandedDay
        ) { expandedDay = HomeWeekExpansion.toggle(expandedDay, tapped: $0) }
            .onChange(of: view) { expandedDay = nil }
            // The week rolled over: a day outside the new week collapses.
            .onChange(of: day.week.start) { expandedDay = HomeWeekExpansion.kept(expandedDay, in: day.week) }
    }

    /// The parts whose read failed: the calendar in every view, the targets
    /// always (their due lines show in Today and Tomorrow), the Inbox only on
    /// Today (where today's brief may be there unseen).
    static func failedParts(_ feed: HomeFeed, _ state: HomeBriefState, view: HomeDayView) -> Set<HomeBriefPart> {
        var parts: Set<HomeBriefPart> = state.briefFailed && view == .today ? [.brief] : []
        if feed.failed.contains(.targets) { parts.insert(.targets) }
        if feed.failed.contains(.calendar) { parts.insert(.calendar) }
        return parts
    }

    /// The readiness line before today's brief: when it comes ("Brief at
    /// 8:00 AM", the next cycle; "Next brief tomorrow at 8:00 AM" on a day
    /// whose brief was made and is not there, C145), or why it does not
    /// (off, a source to connect, Getting ready's line); nil before the
    /// readiness is known.
    static func readinessLine(_ readiness: Readiness?, briefingHour: Int, madeToday: Bool = false) -> String? {
        switch readiness {
        case nil: return nil
        case .scheduled(.at(_, tomorrow: true))?: return nextBriefLine(briefingHour)
        case .ready? where madeToday: return nextBriefLine(briefingHour)
        case .ready?, .scheduled(.at)?: return "Brief at \(hourLabel(briefingHour))"
        case .scheduled(let eta)?: return "Brief \(FeatureReadiness.phrase(eta))"
        case .off?: return "The brief is off — turn it on in Automations → Built in."
        case let readiness?: return "Brief: \(FeatureReadiness.line(readiness))"
        }
    }

    private static func nextBriefLine(_ hour: Int) -> String { "Next brief tomorrow at \(hourLabel(hour))" }

    /// "8:00 AM", "1:00 PM".
    static func hourLabel(_ hour: Int) -> String {
        let suffix = hour < 12 ? "AM" : "PM"
        let twelve = hour.isMultiple(of: 12) ? 12 : hour % 12
        return "\(twelve):00 \(suffix)"
    }
}

/// Day's drawing, from values and closures only (the expanded day too), so
/// ViewInspector can drive it; `HomeDayZoneView` holds the state.
struct HomeDayContent: View {
    let day: HomeDay
    let feed: HomeFeed
    let state: HomeBriefState
    let view: HomeDayView
    let onView: (HomeDayView) -> Void
    let onLink: (HomeLink) -> Void
    let onOpenBrief: (String) -> Void
    let onRetry: (Set<HomeBriefPart>) -> Void
    let calendar: Calendar
    let expandedDay: Date?
    let onToggleDay: (Date) -> Void
    /// Every scroll event Day raises, before its target is resolved (a test seam).
    var onScrollEvent: (HomeDayScrollEvent) -> Void = { _ in }
    /// Whether the scroll view scrolls when it is born (`HomeDayAppearScroll`).
    @State private var appearScroll = HomeDayAppearScroll()

    /// Day's floor holds six hour rows.
    static let floorHours = 6
    static var bodyFloor: CGFloat { CGFloat(floorHours) * HomeDayBuilder.minimumHourHeight }
    /// Week's day column ("Wed 9").
    private static let dayColumn: CGFloat = 64

    /// Today's or Tomorrow's timeline; nil on Week.
    private var timeline: HomeDayTimeline? {
        switch view {
        case .today: day.today
        case .tomorrow: day.tomorrow
        case .week: nil
        }
    }

    var body: some View {
        let failed = HomeDayZoneView.failedParts(feed, state, view: view)
        let calendarFailed = failed.contains(.calendar)
        VStack(alignment: .leading, spacing: Spacing.compact) {
            header
            titleLine
                .homeZoneInset()
            if !failed.isEmpty {
                failureRow(failed)
            }
            if !calendarFailed, let line = timeline?.allDayLine {
                Text(line)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .lineLimit(2)
                    .homeZoneInset()
            }
            ScrollViewReader { proxy in
                // The body as it is when it fits (a timeline stretched to the
                // block), else the same body in a scroll view at 44 pt per hour.
                ViewThatFits(in: .vertical) {
                    dayBody(calendarFailed: calendarFailed, stretch: true)
                        .onAppear { appearScroll.fitted() }
                    ScrollView(.vertical) {
                        dayBody(calendarFailed: calendarFailed, stretch: false)
                    }
                    // The scroll view is born when the body stops fitting. Born
                    // on open, after a switch, or after an expand made Week
                    // taller, it scrolls for the state it is born into; born by
                    // a reload, it keeps the top.
                    .onAppear { if appearScroll.born() { scroll(appearEvent, proxy) } }
                }
                // Outside `ViewThatFits`, so a change that swaps its branch still scrolls.
                .onChange(of: view) {
                    appearScroll.arm()
                    scroll(.switched, proxy)
                }
                .onChange(of: day.today.day) {
                    appearScroll.arm()
                    scroll(.dateRolled, proxy)
                }
                .onChange(of: expandedDay) { _, new in
                    if new != nil { appearScroll.arm() }
                    scroll(new.map { .expanded($0) } ?? .collapsed, proxy)
                }
            }
            // The floor (six hour rows), and as tall as the block allows.
            .frame(minHeight: Self.bodyFloor, maxHeight: .infinity, alignment: .top)
            linesUnder(failed: failed)
        }
        .padding(.vertical, Spacing.medium)
        .padding(.horizontal, Spacing.small)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        .card()
    }

    /// What the scroll view's appearance means: an expanded Week day
    /// scrolls to its row, anything else is an open.
    var appearEvent: HomeDayScrollEvent {
        if view == .week, let expandedDay { return .expanded(expandedDay) }
        return .opened
    }

    private func scroll(_ event: HomeDayScrollEvent, _ proxy: ScrollViewProxy) {
        onScrollEvent(event)
        guard let target = HomeDayScroll.target(event, view: view, today: day.today, tomorrow: day.tomorrow) else { return }
        let anchor: UnitPoint = target == .now ? .center : .top
        // One run-loop turn later: a branch just swapped in has no layout yet.
        DispatchQueue.main.async { proxy.scrollTo(target, anchor: anchor) }
    }

    // MARK: - Header

    private var header: some View {
        HStack(alignment: .center, spacing: Spacing.regular) {
            HomeZoneTitle(title: "Day")
            KitSegmentedPicker(
                title: "Day view",
                selection: Binding(get: { view }, set: { if $0 != view { onView($0) } }),
                segments: [
                    KitSegment(value: HomeDayView.today, title: "Today"),
                    KitSegment(value: HomeDayView.tomorrow, title: "Tomorrow"),
                    KitSegment(value: HomeDayView.week, title: "Week")
                ])
                .controlSize(.small)
                .fixedSize()
            Spacer(minLength: Spacing.regular)
            Button("Meetings ›") { onLink(.calendar) }
                .buttonStyle(.kitQuiet)
                .controlSize(.small)
        }
        .homeZoneInset()
    }

    /// "Today  Tue, Dec 8 · 4 meetings · 3 h · now 11:20": the view's name
    /// bold, the rest secondary.
    private var titleLine: some View {
        let (title, detail) = switch view {
        case .today: (day.today.title, day.today.detail)
        case .tomorrow: (day.tomorrow.title, day.tomorrow.detail)
        case .week: ("This week", day.week.detail)
        }
        return (Text(title).font(.title3.weight(.bold))
            + Text("  " + detail).font(.callout).foregroundStyle(.secondary))
            .lineLimit(1)
            .truncationMode(.tail)
    }

    private func failureRow(_ failed: Set<HomeBriefPart>) -> some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "exclamationmark.triangle")
                .foregroundStyle(Tone.warning)
                .accessibilityHidden(true)
            Text(HomeDayZoneView.failedLine)
                .foregroundStyle(.secondary)
            Spacer(minLength: Spacing.regular)
            Button("Retry") { onRetry(failed) }
                .buttonStyle(.kitSecondary)
                .controlSize(.small)
        }
        .padding(.vertical, Spacing.small)
        .homeZoneInset()
    }

    // MARK: - Body

    /// The timeline, "No meetings", or Week's rows; nothing when the
    /// calendar read failed (the failure line says so, never "No meetings").
    @ViewBuilder
    private func dayBody(calendarFailed: Bool, stretch: Bool) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Color.clear
                .frame(height: 0)
                .id(HomeDayScrollTarget.top)
            if !calendarFailed {
                if let timeline {
                    if timeline.isEmpty {
                        noMeetings(nextMeeting: day.nextMeeting)
                    } else {
                        HomeTimelineView(timeline: timeline, stretch: stretch, calendar: calendar, onLink: onLink)
                            .homeZoneInset()
                    }
                } else {
                    weekRows
                }
            }
        }
    }

    /// "No meetings", then the next meeting within 14 days (left out when none).
    private func noMeetings(nextMeeting: HomeNextMeeting?) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text("No meetings")
                .foregroundStyle(.secondary)
            if let nextMeeting {
                nextMeetingLine(nextMeeting)
            }
        }
        .padding(.vertical, Spacing.small)
        .homeZoneInset()
    }

    private func nextMeetingLine(_ next: HomeNextMeeting) -> some View {
        Button { onLink(next.link) } label: {
            HomeDayLabeledLine(label: "Next meeting:", text: next.text)
        }
        .buttonStyle(.plain)
    }

    private var weekRows: some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(day.week.days) { weekDay in
                weekRow(weekDay, expanded: expandedDay == weekDay.date)
                    .id(HomeDayScrollTarget.weekRow(weekDay.date))
                if expandedDay == weekDay.date {
                    expanded(weekDay.timeline)
                }
            }
        }
    }

    /// A disclosure row: chevron, "Mon 7", "3 meetings · 1 overlap", the span.
    /// Today's row keeps the selected plate. A tap expands or collapses it
    /// in place and never changes the switch.
    private func weekRow(_ weekDay: HomeWeekDay, expanded: Bool) -> some View {
        Button { onToggleDay(weekDay.date) } label: {
            HStack(spacing: Spacing.cozy) {
                Image(systemName: expanded ? "chevron.down" : "chevron.right")
                    .font(.system(size: IconSize.chevron, weight: .bold))
                    .foregroundStyle(.tertiary)
                    .frame(width: IconSize.header)
                    .accessibilityHidden(true)
                Text(weekDay.title)
                    .fontWeight(.semibold)
                    .frame(width: Self.dayColumn, alignment: .leading)
                Text(weekDay.line)
                    .foregroundStyle(weekDay.meetings > 0 ? .primary : .secondary)
                    .lineLimit(1)
                Spacer(minLength: Spacing.regular)
                if let span = weekDay.span {
                    Text(span)
                        .monospacedDigit()
                        .foregroundStyle(.secondary)
                }
            }
            .kitRow(isSelected: weekDay.isToday)
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(expanded ? [.isSelected] : [])
    }

    /// The expanded day: its all-day line and its timeline at 44 pt per
    /// hour (or "No meetings"); the lines under Today's timeline are not repeated.
    private func expanded(_ timeline: HomeDayTimeline) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let line = timeline.allDayLine {
                Text(line)
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            if timeline.isEmpty {
                Text("No meetings")
                    .foregroundStyle(.secondary)
            } else {
                HomeTimelineView(timeline: timeline, stretch: false, calendar: calendar, onLink: onLink)
            }
        }
        .padding(.vertical, Spacing.small)
        .padding(.leading, IconSize.header + Spacing.cozy)
        .homeZoneInset()
    }

    // MARK: - Lines under the body

    @ViewBuilder
    private func linesUnder(failed: Set<HomeBriefPart>) -> some View {
        let calendarFailed = failed.contains(.calendar)
        VStack(alignment: .leading, spacing: Spacing.tight) {
            switch view {
            case .today:
                todayLines(calendarFailed: calendarFailed)
            case .tomorrow:
                dueLine("Due tomorrow:", feed.dueTomorrow)
                if !calendarFailed { overlapLine(day.tomorrow) }
            case .week:
                if !calendarFailed, let next = day.nextMeeting {
                    nextMeetingLine(next)
                }
                Text(HomeDayZoneView.weekHint)
                    .foregroundStyle(.secondary)
            }
        }
        .font(.callout)
        .homeZoneInset()
    }

    /// Urgent (or the readiness line before the brief), Due today, Overdue,
    /// the overlaps, Whole brief ›.
    @ViewBuilder
    private func todayLines(calendarFailed: Bool) -> some View {
        if let brief = state.brief {
            if !brief.urgent.isEmpty {
                HomeDayLabeledLine(label: "Urgent:", text: brief.urgent.joined(separator: ", "), tone: Tone.error)
            }
        } else if let readiness = state.readiness {
            Text(readiness)
                .foregroundStyle(.secondary)
        }
        dueLine("Due today:", feed.due.filter { !$0.overdue })
        dueLine("Overdue:", feed.due.filter(\.overdue), tone: Tone.warning)
        if !calendarFailed { overlapLine(day.today) }
        if let brief = state.brief {
            Button("Whole brief ›") { onOpenBrief(brief.cardID) }
                .buttonStyle(.kitQuiet)
                .controlSize(.small)
        }
    }

    /// "Due today: Q1 budget, Release notes": one target opens itself,
    /// several open Targets; nothing for none.
    @ViewBuilder
    private func dueLine(_ label: String, _ due: [FeedDue], tone: Color = .primary) -> some View {
        if !due.isEmpty {
            Button { onLink(due.count == 1 ? due[0].link : .targets) } label: {
                HomeDayLabeledLine(label: label, text: due.map(\.title).joined(separator: ", "), tone: tone)
            }
            .buttonStyle(.plain)
        }
    }

    /// The overlaps on one line, amber.
    @ViewBuilder
    private func overlapLine(_ timeline: HomeDayTimeline) -> some View {
        if !timeline.overlapLines.isEmpty {
            Text(timeline.overlapLines.joined(separator: " · "))
                .foregroundStyle(Tone.warning)
                .lineLimit(2)
        }
    }
}

/// "Due today: Q1 budget": the label bold (in its tone), the rest plain, as one text.
private struct HomeDayLabeledLine: View {
    let label: String
    let text: String
    var tone: Color = .primary

    var body: some View {
        (Text(label).fontWeight(.semibold).foregroundStyle(tone) + Text(" " + text))
            .lineLimit(2)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
    }
}

// MARK: - Timeline

/// A day's hour timeline: an hour label and a hairline per hour, the
/// meetings at their times (side by side where they overlap, amber), and the
/// red now line on today. Stretched, the hours share the height the block
/// offers (never under 44 pt each); otherwise each hour is 44 pt.
struct HomeTimelineView: View {
    let timeline: HomeDayTimeline
    let stretch: Bool
    let calendar: Calendar
    let onLink: (HomeLink) -> Void

    var body: some View {
        let origin = timeline.hours.first ?? timeline.day
        HomeTimelineLayout(hours: timeline.hours.count, stretch: stretch) {
            ForEach(Array(timeline.hours.enumerated()), id: \.offset) { index, hour in
                HomeTimelineHourRow(label: FeedTime.string(hour, "HH:mm", calendar))
                    .layoutValue(key: HomeTimelineSlot.self, value: .hour(index))
            }
            ForEach(timeline.meetings) { meeting in
                HomeTimelineMeetingBlock(meeting: meeting, onLink: onLink)
                    .id(HomeDayScrollTarget.meeting(meeting.id))
                    .layoutValue(key: HomeTimelineSlot.self, value: .meeting(
                        top: Self.hours(from: origin, to: meeting.start),
                        length: Self.hours(from: meeting.start, to: meeting.end),
                        column: meeting.column, columns: meeting.columns))
            }
            if let now = timeline.nowLine {
                HomeTimelineNowLine()
                    .id(HomeDayScrollTarget.now)
                    .layoutValue(key: HomeTimelineSlot.self, value: .now(Self.hours(from: origin, to: now)))
            }
        }
    }

    /// Hours between two instants: the rows step by real hours (`Calendar`),
    /// so a DST day's offsets stay exact.
    static func hours(from start: Date, to end: Date) -> CGFloat {
        CGFloat(end.timeIntervalSince(start) / 3600)
    }
}

/// Where a timeline subview sits, in hours from the first row.
enum HomeTimelineSlot: LayoutValueKey, Equatable {
    case hour(Int)
    case meeting(top: CGFloat, length: CGFloat, column: Int, columns: Int)
    case now(CGFloat)

    static let defaultValue: Self? = nil
}

/// Lays a timeline out: `hours` rows of one height, the meetings in their
/// columns right of the hour labels, the now line across.
struct HomeTimelineLayout: Layout {
    let hours: Int
    let stretch: Bool

    static let labelWidth: CGFloat = 44
    /// The least drawn height of a meeting block (a short meeting stays readable).
    static let minimumBlock: CGFloat = 16
    private static let nowLineHeight: CGFloat = IconSize.stateDot

    /// 44 pt per hour, or (stretched) the proposed height shared by the hours.
    func hourHeight(proposedHeight: CGFloat?) -> CGFloat {
        guard stretch, let proposedHeight, proposedHeight.isFinite else { return HomeDayBuilder.minimumHourHeight }
        return HomeDayBuilder.hourHeight(bodyHeight: proposedHeight, hours: hours)
    }

    /// The hour rows' frames in a `width`-wide timeline.
    static func rowFrames(hours: Int, hourHeight: CGFloat, width: CGFloat) -> [CGRect] {
        (0..<hours).map { CGRect(x: 0, y: CGFloat($0) * hourHeight, width: width, height: hourHeight) }
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews _: Subviews, cache _: inout ()) -> CGSize {
        let width = proposal.replacingUnspecifiedDimensions().width
        return CGSize(width: width, height: CGFloat(hours) * hourHeight(proposedHeight: proposal.height))
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        let hourHeight = hours > 0 ? bounds.height / CGFloat(hours) : HomeDayBuilder.minimumHourHeight
        let rows = Self.rowFrames(hours: hours, hourHeight: hourHeight, width: bounds.width)
        let area = max(0, bounds.width - Self.labelWidth)
        for subview in subviews {
            switch subview[HomeTimelineSlot.self] {
            case .hour(let index)? where rows.indices.contains(index):
                let row = rows[index].offsetBy(dx: bounds.minX, dy: bounds.minY)
                subview.place(at: row.origin, proposal: ProposedViewSize(row.size))
            case let .meeting(top, length, column, columns)?:
                let width = area / CGFloat(max(columns, 1))
                let origin = CGPoint(
                    x: bounds.minX + Self.labelWidth + CGFloat(column) * width, y: bounds.minY + top * hourHeight)
                let height = max(length * hourHeight - Spacing.tight, Self.minimumBlock)
                subview.place(at: origin, proposal: ProposedViewSize(width: max(0, width - Spacing.tight), height: height))
            case .now(let offset)?:
                let origin = CGPoint(
                    x: bounds.minX + Self.labelWidth - Self.nowLineHeight / 2,
                    y: bounds.minY + offset * hourHeight - Self.nowLineHeight / 2)
                subview.place(
                    at: origin, proposal: ProposedViewSize(width: area + Self.nowLineHeight / 2, height: Self.nowLineHeight))
            default:
                subview.place(at: bounds.origin, proposal: .zero)
            }
        }
    }
}

/// One hour: its label and a hairline at its top.
private struct HomeTimelineHourRow: View {
    let label: String

    var body: some View {
        HStack(alignment: .top, spacing: 0) {
            Text(label)
                .font(.caption2.monospacedDigit())
                .foregroundStyle(.tertiary)
                .frame(width: HomeTimelineLayout.labelWidth, alignment: .leading)
            Rectangle()
                .fill(Color(nsColor: .separatorColor))
                .frame(height: Stroke.hairline)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .accessibilityHidden(true)
    }
}

/// A meeting at its time: "09:30 Budget review · 30 min" on the event tint,
/// amber when it overlaps another; a click opens it in Calendar.
private struct HomeTimelineMeetingBlock: View {
    let meeting: HomeTimelineMeeting
    let onLink: (HomeLink) -> Void

    var body: some View {
        let tint = meeting.overlaps ? Tone.warning : Color.accentColor
        let plate = RoundedRectangle(cornerRadius: Radius.mark, style: .continuous)
        Button { onLink(meeting.link) } label: {
            (Text(meeting.label) + Text(meeting.length.map { " · \($0)" } ?? "").foregroundStyle(.secondary))
                .font(.caption.weight(.medium))
                .lineLimit(1)
                .truncationMode(.tail)
                .padding(.horizontal, Spacing.compact)
                .padding(.vertical, Spacing.tight)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .background(tint.opacity(ChipTint.fillOpacity), in: plate)
                .overlay(alignment: .leading) {
                    Rectangle()
                        .fill(tint)
                        .frame(width: Stroke.selection)
                }
                .clipShape(plate)
                .contentShape(plate)
        }
        .buttonStyle(.plain)
        .help(meeting.label)
    }
}

/// The current time: a red dot and line (today only).
private struct HomeTimelineNowLine: View {
    var body: some View {
        HStack(spacing: 0) {
            Circle()
                .fill(Tone.error)
                .frame(width: IconSize.stateDot, height: IconSize.stateDot)
            Rectangle()
                .fill(Tone.error)
                .frame(height: Stroke.selection)
        }
        .accessibilityHidden(true)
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
