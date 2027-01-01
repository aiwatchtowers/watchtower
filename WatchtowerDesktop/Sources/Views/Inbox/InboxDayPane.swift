import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The Inbox's Morning brief card (spec §6.3, R3, R10): the day's plan on top,
/// its briefing below, either half alone when the day has only that one.
/// When the feed sends a short brief (`ShortBrief`, quiet start Task 18) the
/// card starts with its few lines or its sentence, then **What else
/// happened**, which opens all of the above under them, unchanged.
/// Header: **Discuss in Chat** only: in the folder model nothing pins a day
/// card, so it has no Done (ask #607).
/// Opening the card marks its briefing read (`ActionStripViewModel.select`),
/// not this view.
/// Today with nothing yet (the list's placeholder card) says when the brief
/// comes and offers **Make today's brief and plan**; today's plan without a
/// brief offers **Make today's brief** (G4: the old Briefings and Day Plan
/// screens' Generate buttons). Both run the CLI, so they need the owner
/// (OWNER-02). A half whose feature is off (Settings → Features) is never
/// offered: the placeholder then makes only the other one.
/// The reading pane's `InboxCardColumn` scrolls and pads the card.
struct InboxDayPane: View {
    let card: InboxDayCard
    /// "YYYY-MM-DD": only today's card offers Add and Regenerate (R10).
    let today: String
    @Bindable var plan: DayPlanViewModel
    /// Regenerate runs the `day-plan` CLI, which needs the owner (OWNER-02).
    let owner: Owner
    /// The header's Discuss in Chat; the pane takes no environment, so
    /// tests drive it with a closure.
    let onCommand: (InboxCardCommand) -> Void
    let onOpenSource: (DayPlanItem) -> Void
    var onOpenBriefingLink: (BriefingLink) -> Void = { _ in }
    /// Returns the failure to show, or nil.
    var onMakeTask: (BriefingTaskSource) async -> String? = { _ in nil }
    /// AppState's briefing view model, whose `briefing generate` survives
    /// leaving the Inbox; nil (no CLI) hides the Make buttons.
    var briefing: BriefingViewModel?
    /// When the brief comes (readiness, hour) on today's empty card.
    var emptyState: EmptyStateContext = .neutral
    var onOpenConnections: () -> Void = {}
    /// The Inbox re-reads once a Make run ended.
    var onMade: () async -> Void = {}
    /// The inline row open when the card shows (a design shot opens one).
    var initialRow: InboxDayPlanRow?
    /// The briefing and day-plan features are on (`InboxFeedSnapshot`).
    var briefingOn = true
    var dayPlanOn = true
    /// The feed's short brief of this day; nil draws the card without one.
    var short: ShortBrief?
    /// "What else happened" is open (`ActionStripViewModel.isBriefRestOpen`).
    var restOpen: Binding<Bool> = .constant(true)
    /// The brief is on screen, or its `rest_open` changed there (`ActionStripViewModel.briefRestShown`).
    var onRestShown: () -> Void = {}
    /// A meeting's hour is told in it.
    var timeZone: TimeZone = .current
    /// A line's button (`AppState.openBriefLine`).
    var onOpenLine: (BriefLine) -> Void = { _ in }
    /// Waits for the meeting's start; false when the wait was cancelled. A test hands in its own.
    var waitForStart: (Date) async -> Bool = { await InboxBriefWait.until($0) }
    /// The shown meeting has started: the feed is read again.
    var onMeetingStart: () async -> Void = {}

    @State private var openRow: InboxDayPlanRow?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.page) {
            header
            if let short {
                InboxShortBriefView(short: short, timeZone: timeZone, onOpen: onOpenLine)
                InboxBriefRestButton(isOpen: restOpen)
                if restOpen.wrappedValue { fullDay }
            } else {
                fullDay
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .task(id: card.date) {
            openRow = initialRow
            await plan.loadFor(date: card.date)
        }
        .onChange(of: ShownRest(date: card.date, restOpen: short?.restOpen == true), initial: true) { onRestShown() }
        // One wait, gone with the pane or with the meeting it waits for.
        .task(id: meetingStart) {
            guard let meetingStart, await waitForStart(meetingStart) else { return }
            await onMeetingStart()
        }
    }

    private struct ShownRest: Equatable {
        let date: String
        let restOpen: Bool
    }

    /// When the shown meeting's line leaves the brief; nil without one.
    private var meetingStart: Date? {
        short?.lines.compactMap(ShortBriefText.start).min()
    }

    /// The day in full: the plan, every section of the briefing and the Make rows.
    @ViewBuilder
    private var fullDay: some View {
        if showsNothingReady {
            InboxDayNothingReady(
                owner: owner,
                briefing: briefing,
                plan: plan,
                emptyState: emptyState,
                briefingOn: briefingOn,
                dayPlanOn: dayPlanOn,
                onMake: { Task { await makeBriefAndPlan() } },
                onOpenConnections: onOpenConnections
            )
        }
        // The view model holds one date; until it has read this
        // card's, the plan half waits rather than show another day.
        // Today with no plan yet still shows it, to make one.
        if showsPlan {
            InboxDayPlanBlock(
                plan: plan,
                isToday: card.date == today,
                owner: owner,
                openRow: $openRow,
                onOpenSource: onOpenSource
            )
        }
        if let briefing = card.briefing {
            BriefingSectionsView(briefing: briefing, onOpen: onOpenBriefingLink, onMakeTask: onMakeTask)
        } else if showsPlan, briefingOn, card.date == today, owner.isKnown, let briefing {
            InboxDayBriefRow(briefing: briefing) { Task { await makeBrief() } }
        }
    }

    private var showsPlan: Bool {
        guard plan.loadedDate == card.date, !showsNothingReady else { return false }
        return plan.plan != nil || (card.date == today && owner.isKnown && dayPlanOn)
    }

    /// Today's card while it has neither a brief nor a plan.
    private var showsNothingReady: Bool {
        card.date == today && card.briefing == nil && plan.loadedDate == card.date && plan.plan == nil
    }

    /// **Make today's brief and plan**: `briefing generate`, then, unless the
    /// CLI refused it, `day-plan generate --date <today>`; then the Inbox
    /// re-reads. A refusal stays on the view models, shown inline. A half
    /// whose feature is off is skipped (**Make today's brief** / **plan**).
    func makeBriefAndPlan() async {
        guard let briefing, !briefing.isGenerating, !plan.isGenerating, briefingOn || dayPlanOn else { return }
        if briefingOn { await briefing.generateBriefing() }
        if dayPlanOn, !briefingOn || briefing.generateError == nil {
            // By date: the owner may have opened another day meanwhile.
            await plan.regenerate(feedback: nil, date: today)
        }
        await onMade()
    }

    /// **Make today's brief** on a plan-only card.
    func makeBrief() async {
        guard let briefing, !briefing.isGenerating else { return }
        await briefing.generateBriefing()
        await onMade()
    }

    private var header: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                if short != nil {
                    Text(InboxListRow.briefTitle).font(.title3.weight(.semibold))
                    Text(Self.longDateLabel(card.date)).font(.callout).foregroundStyle(.secondary)
                } else {
                    Text(InboxListRow.briefTitle).font(.headline)
                    Text(Self.dateLabel(card.date)).font(.caption).foregroundStyle(.secondary)
                    if let role = card.briefing?.role, !role.isEmpty {
                        Text(role).font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
            Spacer()
            // Today's placeholder has nothing to discuss yet.
            if !card.isEmpty {
                headerActions
            }
        }
    }

    /// Discuss in Chat, trailing in the header. The day card has no source
    /// link and no Hand to Agent…, so it needs none of `InboxCommonRow`'s
    /// wrapping row (which stretches to the pane's width).
    private var headerActions: some View {
        Button("Discuss in Chat") {
            let subject = InboxCardSubject(day: card, items: plan.loadedDate == card.date ? plan.items : [])
            onCommand(.chat(subject, message: InboxCardTexts.discussMessage(subject)))
        }
        .buttonStyle(.kitQuiet)
        .controlSize(.small)
    }

    /// "Wed 22 Oct" for "2026-10-22"; the raw string when it does not parse.
    static func dateLabel(_ date: String) -> String {
        guard let day = dayFormatter.date(from: date) else { return date }
        return labelFormatter.string(from: day)
    }

    /// "Tuesday, December 8" for "2026-12-08"; the raw string when it does not parse.
    static func longDateLabel(_ date: String) -> String {
        guard let day = dayFormatter.date(from: date) else { return date }
        return longLabelFormatter.string(from: day)
    }

    private static let longLabelFormatter: DateFormatter = {
        let formatter = DateFormatter()
        formatter.dateFormat = "EEEE, MMMM d"
        formatter.locale = Locale(identifier: "en_US_POSIX")
        return formatter
    }()

    private static let dayFormatter: DateFormatter = {
        let formatter = DateFormatter()
        formatter.dateFormat = "yyyy-MM-dd"
        formatter.locale = Locale(identifier: "en_US_POSIX")
        return formatter
    }()

    private static let labelFormatter: DateFormatter = {
        let formatter = DateFormatter()
        formatter.dateFormat = "EEE d MMM"
        formatter.locale = Locale(identifier: "en_US_POSIX")
        return formatter
    }()
}

/// Today's card before its brief and plan exist. Per half: a fresh install
/// (the feature not ready yet) gets the briefing's first-run copy and its
/// readiness line; an established one only says when today's comes (owner,
/// ask #299, from the old Day Plan screen). Then **Make today's brief and
/// plan**, its progress and any CLI refusal. With no owner, the OWNER-02
/// message and no time promised (the daemon makes neither without one).
struct InboxDayNothingReady: View {
    let owner: Owner
    let briefing: BriefingViewModel?
    @Bindable var plan: DayPlanViewModel
    let emptyState: EmptyStateContext
    var briefingOn = true
    var dayPlanOn = true
    let onMake: () -> Void
    let onOpenConnections: () -> Void

    /// The Make button's title: only the halves whose feature is on.
    static func makeTitle(briefingOn: Bool, dayPlanOn: Bool) -> String {
        switch (briefingOn, dayPlanOn) {
        case (true, false): "Make today's brief"
        case (false, true): "Make today's plan"
        default: "Make today's brief and plan"
        }
    }

    static func todaysBriefLine(hour: Int) -> String {
        "Today's brief at or after \(String(format: "%02d:00", hour))"
    }

    static func todaysPlanLine(hour: Int) -> String {
        "Today's plan at or after \(String(format: "%02d:00", hour))"
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            Text("Nothing is ready for today yet.")
                .font(.headline)
            if briefingOn {
                half(.briefing, copyKey: "briefings", title: InboxDayBriefRow.noBriefText,
                     established: Self.todaysBriefLine(hour: emptyState.briefingHour))
            }
            if dayPlanOn {
                half(.dayPlan, copyKey: "dayPlan", established: Self.todaysPlanLine(hour: emptyState.briefingHour))
            }
            if !owner.isKnown {
                NoOwnerEmptyState(openConnections: onOpenConnections)
            } else if let briefing {
                makeControls(briefing)
            }
        }
    }

    /// One half's "when": the established line, or the first-run copy
    /// under its own title or `title`. The brief's says it of today: the
    /// owner may have had briefs before the Inbox was cleared (C145).
    @ViewBuilder
    private func half(
        _ feature: ReadinessFeature, copyKey: String, title: String? = nil, established: String
    ) -> some View {
        let readiness = emptyState.readiness(feature)
        if readiness == .ready {
            if owner.isKnown {
                Text(established)
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
        } else if let copy = EmptyStateCopyTable.copy(
            for: copyKey, briefingHour: emptyState.briefingHour
        ) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(title ?? copy.title).font(.callout.weight(.medium))
                Text(copy.landsHere)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                if let line = FeatureEmptyState<EmptyView>.readinessLine(readiness) {
                    Text(line).font(.callout)
                }
            }
        }
    }

    @ViewBuilder
    private func makeControls(_ briefing: BriefingViewModel) -> some View {
        let running = briefing.isGenerating || plan.isGenerating
        HStack(spacing: Spacing.regular) {
            Button(Self.makeTitle(briefingOn: briefingOn, dayPlanOn: dayPlanOn), action: onMake)
                .buttonStyle(.kitPrimary)
                .disabled(running)
            if running {
                ProgressView().controlSize(.small)
                Text(briefing.isGenerating ? "Making today's brief…" : "Making today's plan…")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
        if let error = briefing.generateError ?? plan.generationError {
            Text(error)
                .font(.caption)
                .foregroundStyle(Tone.error)
                .textSelection(.enabled)
        }
    }
}

/// Today's plan without a brief: **Make today's brief**, its progress and any
/// CLI refusal.
struct InboxDayBriefRow: View {
    static let noBriefText = "No brief for today yet."

    let briefing: BriefingViewModel
    let onMake: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            SectionHeader(title: "Brief", systemImage: "sun.max")
            Text(Self.noBriefText)
                .font(.callout)
                .foregroundStyle(.tertiary)
            HStack(spacing: Spacing.regular) {
                Button("Make today's brief", action: onMake)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .disabled(briefing.isGenerating)
                if briefing.isGenerating {
                    ProgressView().controlSize(.small)
                }
            }
            if let error = briefing.generateError {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .textSelection(.enabled)
            }
        }
    }
}
