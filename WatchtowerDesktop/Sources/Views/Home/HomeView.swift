import SwiftUI
import WatchtowerCore

/// The Home tab: where the app opens. Binds `AppState.homeCenter`'s snapshot
/// to `HomeContent`; it never reads on its own, so coming back to Home shows
/// the snapshot the center already holds. Only the shown period's AI spend (a
/// CLI read, not the DB) is read while Home is on screen.
struct HomeView: View {
    @Environment(AppState.self) private var appState

    var body: some View {
        TimelineView(.everyMinute) { context in
            // One calendar for the page and today's brief, so both agree on "today".
            let calendar = Calendar.current
            HomeContent(
                snapshot: appState.homeCenter.snapshot,
                today: context.date,
                calendar: calendar,
                digestsTurnOn: appState.digestsTurnOnState,
                onLink: { appState.openHomeLink($0) },
                onDecideCoach: { await appState.decideCoachProposal(id: $0, accept: $1) },
                onOpenCoach: { appState.openCoachInAnalytics(workbench: $0) },
                onRetryWorkbench: { Task { await appState.homeCenter.rereadNow() } },
                onHideGettingReady: { appState.homeCenter.hideGettingReady() },
                onRetryWatchman: { Task { await appState.homeCenter.rereadNow() } },
                switches: appState.homeCenter.switches,
                onSwitches: { appState.homeCenter.setSwitches($0) },
                inbox: appState.homeInbox.state(now: context.date),
                onInboxAct: { row in Task { await appState.homeInbox.press(row) } },
                onOpenInbox: { appState.openInboxFromHome($0) },
                onRetryInbox: { Task { await appState.homeInbox.retry() } },
                dismiss: appState.homeInbox.dismiss,
                onDismiss: { Task { await appState.homeInbox.planDismiss() } },
                onConfirmDismiss: { appState.homeInbox.startDismiss($0) },
                onCancelDismiss: { appState.homeInbox.cancelDismiss() },
                brief: HomeBriefState(
                    brief: appState.homeInbox.brief(now: context.date, calendar: calendar),
                    briefFailed: appState.homeInbox.readFailed,
                    readiness: HomeDayZoneView.readinessLine(
                        appState.readinessCenter.readiness[.briefing], briefingHour: appState.readinessCenter.briefingHour,
                        madeToday: appState.readinessCenter.briefMadeToday)),
                onRetryBrief: { parts in appState.retryHomeBrief(parts) },
                onReconnect: { appState.openAccountConnection(source: $0) },
                purges: appState.accountPurgeCenter?.openRows ?? [],
                learn: appState.learnCenter.zone,
                learnActions: appState.learnZoneActions,
                coachNote: appState.homeCenter.coachNote,
                aiSpend: appState.homeCenter.aiSpend(appState.homeCenter.switches.numbers),
                onAllowBackgroundAI: { appState.presentBackgroundAIConsent() },
                backgroundAI: HomeBackgroundAICard.make(appState.backgroundAI),
                modules: appState.homeModuleRows,
                moduleStore: appState.modules,
                showsWatchman: appState.showsWatchmanOnHome,
                recoveryCard: appState.databaseKeyRecovery.homeCard,
                onCreateRecoveryPhrase: { appState.createRecoveryPhraseFromHome() },
                onRecoveryNotNow: { appState.dismissRecoveryPhraseCard() }
            )
            // Waiting for you reads on arrival and each minute Home shows.
            .task(id: context.date) { await appState.homeInbox.refresh() }
        }
        // The shown period's AI spend only; the switch restarts the loop.
        .task(id: appState.homeCenter.switches.numbers) { await appState.homeCenter.refreshAISpend() }
        // The recovery phrase card's inputs: on arrival (initial) and
        // whenever a create or a forget finishes.
        .onChange(of: appState.databaseRecoveryCenter.revision, initial: true) {
            appState.refreshRecoveryPhraseCard()
        }
    }
}

/// Home's page (Home switches spec, "Layout"): the header ("Home" and the
/// date, D10), banners, Getting ready, then the blocks on `HomeGridLayout`
/// and one quiet line of links under them. No `@Environment(AppState.self)`:
/// values and closures only, so ViewInspector can drive it.
struct HomeContent: View {
    /// nil until the first read.
    let snapshot: HomeSnapshot?
    let today: Date
    /// The calendar the feed was built with; its zone formats the feed's times.
    let calendar: Calendar
    let digestsTurnOn: DigestsTurnOnState
    let onLink: (HomeLink) -> Void
    let onDecideCoach: (Int64, Bool) async -> String?
    let onOpenCoach: (Int64) -> Void
    /// The Workbench block's Retry: re-reads its asks and coach proposal.
    let onRetryWorkbench: () -> Void
    /// Watchman's Retry after a failed read (C11): the same re-read.
    let onRetryWatchman: () -> Void
    let onHideGettingReady: () -> Void
    /// Home's switches (`HomeCenter.switches`) and the owner's press on one.
    let switches: HomeSwitches
    let onSwitches: (HomeSwitches) -> Void
    /// Waiting for you: the Inbox feed's waiting rows (`HomeInboxCenter`).
    let inbox: HomeWaitingState
    /// A row's own press (`HomeInboxCenter.press`).
    let onInboxAct: (HomeWaitingRow) -> Void
    /// Where a Waiting for you press opens the Inbox.
    let onOpenInbox: (HomeInboxDestination) -> Void
    let onRetryInbox: () -> Void
    /// Older's Dismiss (`HomeInboxCenter.dismiss`) and its presses: plan
    /// (the button and its Retry), the dialog's Dismiss K and Cancel.
    let dismiss: HomeDismissState
    let onDismiss: () -> Void
    let onConfirmDismiss: ([Int64]) -> Void
    let onCancelDismiss: () -> Void
    /// Day: today's brief from the Inbox feed, its read state and the
    /// readiness line before it.
    let brief: HomeBriefState
    /// Retry for the Day reads that failed.
    let onRetryBrief: (Set<HomeBriefPart>) -> Void
    /// Open account purges (board #601): the red banner above Getting ready.
    let purges: [AccountPurge]
    let onReconnect: (String) -> Void
    /// Learn Watchtower: the block while it has cards, else the links line's
    /// link; nil shows neither (the catalog failed).
    let learn: LearnSelection?
    let learnActions: LearnZoneActions
    /// See all's one sheet: opened from the block or the link, it outlives
    /// either hiding (Got it on the last card, Show again from the link).
    @State private var showsLearnAll: Bool
    let coachNote: String?
    /// The numbers' AI spend for the shown period (`HomeCenter.aiSpend(_:)`).
    let aiSpend: HomeAISpend
    /// Background AI paused or turned off by the organization (#1886): one
    /// card above the Getting ready zone, never hidden with it.
    let backgroundAI: HomeBackgroundAICard?
    let onAllowBackgroundAI: () -> Void
    /// The "Not set up" card's rows and the store behind their buttons; nil
    /// rows: no card.
    let modules: HomeModuleRows?
    let moduleStore: ModuleStateStore?
    /// The card opens unfolded; the owner's own press is the card's state.
    let unfoldsModules: Bool
    /// Watchman's own block; without it Watchman may have a row in the card.
    let showsWatchman: Bool
    /// The one-time recovery phrase card (spec §8.1, O7 (b)), above the
    /// first zone.
    let recoveryCard: RecoveryPhraseHomeCard?
    let onCreateRecoveryPhrase: () -> Void
    let onRecoveryNotNow: () -> Void

    init(
        snapshot: HomeSnapshot?,
        today: Date,
        calendar: Calendar = .current,
        digestsTurnOn: DigestsTurnOnState = .idle,
        onLink: @escaping (HomeLink) -> Void,
        onDecideCoach: @escaping (Int64, Bool) async -> String? = { _, _ in nil },
        onOpenCoach: @escaping (Int64) -> Void = { _ in },
        onRetryWorkbench: @escaping () -> Void = {},
        onHideGettingReady: @escaping () -> Void,
        onRetryWatchman: @escaping () -> Void = {},
        switches: HomeSwitches = HomeSwitches(),
        onSwitches: @escaping (HomeSwitches) -> Void = { _ in },
        inbox: HomeWaitingState = HomeWaitingState(),
        onInboxAct: @escaping (HomeWaitingRow) -> Void = { _ in },
        onOpenInbox: @escaping (HomeInboxDestination) -> Void = { _ in },
        onRetryInbox: @escaping () -> Void = {},
        dismiss: HomeDismissState = HomeDismissState(),
        onDismiss: @escaping () -> Void = {},
        onConfirmDismiss: @escaping ([Int64]) -> Void = { _ in },
        onCancelDismiss: @escaping () -> Void = {},
        brief: HomeBriefState = HomeBriefState(),
        onRetryBrief: @escaping (Set<HomeBriefPart>) -> Void = { _ in },
        onReconnect: @escaping (String) -> Void = { _ in },
        purges: [AccountPurge] = [],
        learn: LearnSelection? = nil,
        learnActions: LearnZoneActions = .none,
        coachNote: String? = nil,
        aiSpend: HomeAISpend = .unavailable,
        onAllowBackgroundAI: @escaping () -> Void = {},
        backgroundAI: HomeBackgroundAICard? = nil,
        modules: HomeModuleRows? = nil,
        moduleStore: ModuleStateStore? = nil,
        showsWatchman: Bool = true,
        recoveryCard: RecoveryPhraseHomeCard? = nil,
        onCreateRecoveryPhrase: @escaping () -> Void = {},
        onRecoveryNotNow: @escaping () -> Void = {},
        showsLearnAll: Bool = false,
        unfoldsModules: Bool = false
    ) {
        self.unfoldsModules = unfoldsModules
        self.modules = modules
        self.moduleStore = moduleStore
        self.showsWatchman = showsWatchman
        self.recoveryCard = recoveryCard
        self.onCreateRecoveryPhrase = onCreateRecoveryPhrase
        self.onRecoveryNotNow = onRecoveryNotNow
        _showsLearnAll = State(initialValue: showsLearnAll)
        self.aiSpend = aiSpend
        self.backgroundAI = backgroundAI
        self.onAllowBackgroundAI = onAllowBackgroundAI
        self.purges = purges
        self.learn = learn
        self.learnActions = learnActions
        self.coachNote = coachNote
        self.onReconnect = onReconnect
        self.calendar = calendar
        self.inbox = inbox
        self.onInboxAct = onInboxAct
        self.onOpenInbox = onOpenInbox
        self.onRetryInbox = onRetryInbox
        self.dismiss = dismiss
        self.onDismiss = onDismiss
        self.onConfirmDismiss = onConfirmDismiss
        self.onCancelDismiss = onCancelDismiss
        self.brief = brief
        self.onRetryBrief = onRetryBrief
        self.onDecideCoach = onDecideCoach
        self.onOpenCoach = onOpenCoach
        self.onRetryWorkbench = onRetryWorkbench
        self.onRetryWatchman = onRetryWatchman
        self.snapshot = snapshot
        self.today = today
        self.digestsTurnOn = digestsTurnOn
        self.onLink = onLink
        self.onHideGettingReady = onHideGettingReady
        self.switches = switches
        self.onSwitches = onSwitches
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.wide) {
                header
                if !purges.isEmpty {
                    AccountPurgeBanner(rows: purges, zone: calendar.timeZone, onReconnect: onReconnect)
                }
                if let backgroundAI {
                    HomeBackgroundAICardView(card: backgroundAI, onAllow: onAllowBackgroundAI)
                }
                if let recoveryCard {
                    HomeRecoveryPhraseCardView(
                        card: recoveryCard, onCreate: onCreateRecoveryPhrase, onNotNow: onRecoveryNotNow)
                }
                if let snapshot {
                    GettingReadyZoneView(
                        zone: snapshot.gettingReady, firstSync: snapshot.firstSync,
                        digestsTurnOn: digestsTurnOn, onLink: onLink, onHide: onHideGettingReady)
                    grid(snapshot)
                } else {
                    ProgressView()
                        .frame(maxWidth: .infinity)
                }
            }
            .padding(.horizontal, Spacing.hero)
            .padding(.top, Spacing.wide)
            .padding(.bottom, Spacing.hero)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .detailBackground()
        .navigationTitle("Home")
        .sheet(isPresented: $showsLearnAll) {
            if let learn {
                LearnAllSheet(selection: learn, actions: learnActions) { showsLearnAll = false }
            }
        }
        // A failed catalog read leaves nothing to list: close rather than
        // keep an empty sheet up.
        .onChange(of: learn == nil) { _, gone in
            if gone { showsLearnAll = false }
        }
    }

    /// The blocks on `HomeGridLayout`, each tagged with its slot, then the
    /// links line across the width.
    private func grid(_ snapshot: HomeSnapshot) -> some View {
        VStack(alignment: .leading, spacing: Spacing.page) {
            HomeGridLayout(spacing: Spacing.page) {
                HomeWaitingZoneView(
                    state: inbox, view: switches.waiting,
                    onView: { view in
                        var next = switches
                        next.waiting = view
                        onSwitches(next)
                    },
                    onAct: onInboxAct, onOpen: onOpenInbox, onRetry: onRetryInbox, dismiss: dismiss,
                    onDismiss: onDismiss, onConfirmDismiss: onConfirmDismiss, onCancelDismiss: onCancelDismiss)
                    .homeGridSlot(.waiting)
                HomeDayZoneView(
                    day: snapshot.day, feed: snapshot.feed, state: brief, view: switches.day,
                    onView: { view in
                        var next = switches
                        next.day = view
                        onSwitches(next)
                    },
                    onLink: onLink, onOpenBrief: { onOpenInbox(.brief(cardID: $0)) }, onRetry: onRetryBrief, calendar: calendar)
                    .homeGridSlot(.day)
                if Self.showsWorkbench(snapshot, coachNote: coachNote) {
                    WorkbenchZoneView(
                        summary: snapshot.workbenchSummary, coach: snapshot.coach, failed: snapshot.workbenchFailed,
                        onLink: onLink, onRetry: onRetryWorkbench, onDecideCoach: onDecideCoach, onOpenCoach: onOpenCoach,
                        coachNote: coachNote)
                        .homeGridSlot(.workbench)
                }
                if let modules, let moduleStore {
                    HomeModulesCard(rows: modules, store: moduleStore, isUnfolded: unfoldsModules) { onLink(.connect(.anySource)) }
                        .homeGridSlot(.modules)
                }
                if let learn, !learn.home.isEmpty {
                    LearnZoneView(selection: learn, actions: learnActions) { showsLearnAll = true }
                        .homeGridSlot(.learn)
                }
                if showsWatchman {
                    WatchmanHomeRow(
                        counts: snapshot.watchman, off: snapshot.watchmanOff, failed: snapshot.watchmanFailed,
                        onOpen: { onLink(.watchmanJournal) }, onTurnOn: { onLink(.watchmanTurnOn) },
                        onRetry: onRetryWatchman)
                        .homeGridSlot(.watchman)
                }
                // From the first numbers read on; the shown range's numbers,
                // none while its read is in flight.
                if snapshot.numbers != nil || snapshot.numbersWeek != nil {
                    NumbersZoneView(
                        numbers: switches.numbers == .week ? snapshot.numbersWeek : snapshot.numbers,
                        aiSpend: aiSpend, view: switches.numbers,
                        onView: { view in
                            var next = switches
                            next.numbers = view
                            onSwitches(next)
                        },
                        onLink: onLink)
                        .homeGridSlot(.numbers)
                }
            }
            let showsLearnLink = Self.showsLearnLink(learn)
            if !snapshot.links.isEmpty || showsLearnLink {
                LinksZoneView(
                    links: snapshot.links, failed: snapshot.linksFailed,
                    onLearn: showsLearnLink ? { showsLearnAll = true } : nil, onLink: onLink)
            }
        }
    }

    /// The links line carries Learn Watchtower only while the block is
    /// hidden: every card seen, the catalog not empty (spec §4).
    static func showsLearnLink(_ learn: LearnSelection?) -> Bool {
        guard let learn else { return false }
        return learn.home.isEmpty && learn.total > 0
    }

    private static func showsWorkbench(_ snapshot: HomeSnapshot, coachNote: String?) -> Bool {
        snapshot.showsWorkbench || coachNote != nil
    }

    /// The content width two columns start at (spec §3).
    static let twoColumnWidth: CGFloat = 900

    private var header: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text("Home")
                .font(.largeTitle.bold())
            Text(Self.dateLine(today))
                .foregroundStyle(.secondary)
        }
    }

    /// "Thursday, October 15". UI text is English only.
    static func dateLine(_ date: Date) -> String {
        dateFormatter.string(from: date)
    }

    private static let dateFormatter: DateFormatter = {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.dateFormat = "EEEE, MMMM d"
        return formatter
    }()
}

/// Home's one background AI card (#1886, spec §6.3): what waits while it is
/// paused, and the way back to the consent screen (none while the
/// organization decided).
struct HomeBackgroundAICardView: View {
    let card: HomeBackgroundAICard
    let onAllow: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(spacing: Spacing.regular) {
                Image(systemName: "pause.circle")
                    .foregroundStyle(card.managed ? Color.secondary : Tone.warning)
                Text(card.title).font(.headline)
                Spacer()
                if card.managed { ManagedByOrganizationBadge() }
            }
            Text(card.body)
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            if let action = card.actionTitle {
                Button(action, action: onAllow)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }
}

/// Home's one-time recovery phrase card (spec §8.1 "Home card", mockup 6):
/// the sentence, Create Recovery Phrase… and Not Now.
struct HomeRecoveryPhraseCardView: View {
    let card: RecoveryPhraseHomeCard
    let onCreate: () -> Void
    let onNotNow: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Image(systemName: "key")
                    .foregroundStyle(.secondary)
                Text(card.text)
                    .fixedSize(horizontal: false, vertical: true)
            }
            HStack(spacing: Spacing.regular) {
                // Secondary, not primary: Watchman's Turn On is Home's one
                // prominent action (WatchmanHomeRow, C7).
                Button(card.createButton, action: onCreate)
                    .buttonStyle(.kitSecondary)
                Button(card.notNowButton, action: onNotNow)
                    .buttonStyle(.kitQuiet)
            }
            .controlSize(.small)
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
    }
}

/// Two columns side by side, split about 60/40 (1.55 : 1) across the whole
/// width when it is at least `HomeContent.twoColumnWidth`; each column is as
/// tall as its own content. Narrower, the two stack in one column, the
/// first first, `spacing` apart. `ProjectDetailView` lays out with it; Home
/// uses `HomeGridLayout`.
struct HomeColumnsLayout: Layout {
    static let feedShare: CGFloat = 1.55 / 2.55
    var spacing: CGFloat

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        size(proposedWidth: proposal.width, count: subviews.count) { index, columnWidth in
            subviews[index].sizeThatFits(ProposedViewSize(width: columnWidth, height: nil)).height
        }
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        let frames = frames(width: bounds.width, count: subviews.count) { index, columnWidth in
            subviews[index].sizeThatFits(ProposedViewSize(width: columnWidth, height: nil)).height
        }
        for (subview, frame) in zip(subviews, frames) {
            subview.place(
                at: CGPoint(x: bounds.minX + frame.minX, y: bounds.minY + frame.minY), anchor: .topLeading,
                proposal: ProposedViewSize(width: frame.width, height: nil))
        }
    }

    /// The proposed width; nil or an infinite proposal is the breakpoint
    /// itself (the ideal width: two columns).
    static func layoutWidth(_ proposed: CGFloat?) -> CGFloat {
        proposed.flatMap { $0.isFinite ? $0 : nil } ?? HomeContent.twoColumnWidth
    }

    /// The size for a proposed width: that width (`layoutWidth`) by the
    /// bottom of the lowest frame. Pure, like `frames`.
    func size(proposedWidth: CGFloat?, count: Int, height: (Int, CGFloat) -> CGFloat) -> CGSize {
        let width = Self.layoutWidth(proposedWidth)
        let frames = frames(width: width, count: count, height: height)
        return CGSize(width: width, height: frames.map(\.maxY).max() ?? 0)
    }

    /// Two columns from the breakpoint up, one below it.
    static func isTwoColumn(_ width: CGFloat) -> Bool {
        width >= HomeContent.twoColumnWidth
    }

    /// Each subview's frame within `width`, from its height at the width it
    /// is offered: side by side in two columns, else stacked `spacing` apart.
    /// Pure, so the arrangement is testable without a layout pass.
    func frames(width: CGFloat, count: Int, height: (Int, CGFloat) -> CGFloat) -> [CGRect] {
        if Self.isTwoColumn(width) {
            var x: CGFloat = 0
            return zip(0..<count, columnWidths(width)).map { index, columnWidth in
                defer { x += columnWidth + spacing }
                return CGRect(x: x, y: 0, width: columnWidth, height: height(index, columnWidth))
            }
        }
        var y: CGFloat = 0
        return (0..<count).map { index in
            let rowHeight = height(index, width)
            defer { y += rowHeight + spacing }
            return CGRect(x: 0, y: y, width: width, height: rowHeight)
        }
    }

    /// The feed's and the right column's widths.
    func columnWidths(_ width: CGFloat) -> [CGFloat] {
        let feed = ((width - spacing) * Self.feedShare).rounded()
        return [feed, width - spacing - feed]
    }
}

/// A Home zone, as the mockup draws it: a small uppercase title with a
/// dimmer detail (a count, a progress), an optional accessory beside it (a
/// block's switch) and an optional trailing control over the content, on a
/// kit card. Rows inside use `.kitRow`, whose plate insets the text by
/// `Spacing.regular`; other content takes `homeZoneInset()` to line up.
struct HomeZone<Accessory: View, Trailing: View, Content: View>: View {
    let title: String
    /// After the title: "49", "6 of 11 ready"; nil shows the title alone.
    var detail: String?
    @ViewBuilder var accessory: Accessory
    @ViewBuilder var trailing: Trailing
    @ViewBuilder var content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            HStack(alignment: .center, spacing: Spacing.regular) {
                HomeZoneTitle(title: title, detail: detail)
                accessory
                Spacer(minLength: Spacing.regular)
                trailing
                    .buttonStyle(.kitQuiet)
                    .controlSize(.small)
            }
            .homeZoneInset()
            VStack(alignment: .leading, spacing: Spacing.tight) {
                content
            }
        }
        .padding(.vertical, Spacing.medium)
        .padding(.horizontal, Spacing.small)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        // As tall as the grid proposes when that is taller than its content
        // (only the blocks `HomeGridLayout` stretches); never taller on its own.
        .homeZoneFill()
        .card()
    }
}

extension HomeZone where Accessory == EmptyView {
    init(title: String, detail: String? = nil, @ViewBuilder trailing: () -> Trailing, @ViewBuilder content: () -> Content) {
        self.init(title: title, detail: detail, accessory: { EmptyView() }, trailing: trailing, content: content)
    }
}

extension HomeZone where Accessory == EmptyView, Trailing == EmptyView {
    init(title: String, detail: String? = nil, @ViewBuilder content: () -> Content) {
        self.init(title: title, detail: detail, trailing: { EmptyView() }, content: content)
    }
}

/// A zone's content at the proposed size, then as tall as a finite proposed
/// height when that is taller: the grid's stretch reaches the card, and a
/// nil proposal (the grid measuring) stays the content's own height.
private struct HomeZoneFill: Layout {
    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        let content = subviews.first?.sizeThatFits(proposal) ?? .zero
        let proposed = proposal.height.flatMap { $0.isFinite ? $0 : nil } ?? 0
        return CGSize(width: content.width, height: max(content.height, proposed))
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        subviews.first?.place(
            at: bounds.origin, anchor: .topLeading, proposal: ProposedViewSize(width: bounds.width, height: bounds.height))
    }
}

extension View {
    /// As tall as the grid proposes when that is taller than the content
    /// (`HomeZoneFill`), for blocks that draw their own card (Watchman, Numbers).
    func homeZoneFill() -> some View {
        HomeZoneFill { self }
    }
}

/// "WAITING ON YOU · 49": the zone's title in small caps, then its detail.
struct HomeZoneTitle: View {
    let title: String
    var detail: String?

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.small) {
            Text(title)
                .textCase(.uppercase)
                .tracking(Tracking.caps)
                .foregroundStyle(.secondary)
            if let detail {
                Text("· \(detail)")
                    .monospacedDigit()
                    .foregroundStyle(.tertiary)
            }
        }
        .font(.caption.weight(.bold))
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isHeader)
    }
}

extension View {
    /// Lines non-row content of a zone up with the text of its `.kitRow` rows.
    func homeZoneInset() -> some View {
        padding(.horizontal, Spacing.regular)
    }
}

/// "Couldn't read <zone> — see the log.": a zone whose read failed says so
/// and never reads as empty.
struct HomeZoneErrorLine: View {
    let zone: String

    var body: some View {
        HStack(spacing: Spacing.regular) {
            Image(systemName: "exclamationmark.triangle")
                .foregroundStyle(Tone.warning)
                .accessibilityHidden(true)
            Text("Couldn't read \(zone) — see the log.")
                .foregroundStyle(.secondary)
        }
        .padding(.vertical, Spacing.small)
        .homeZoneInset()
    }
}

/// A Connect row's dashed outline.
struct HomeDashedOutline: View {
    var body: some View {
        RoundedRectangle(cornerRadius: Radius.row, style: .continuous)
            .strokeBorder(Color(nsColor: .separatorColor), style: StrokeStyle(lineWidth: 1, dash: [4, 3]))
    }
}

/// An 8 pt status dot.
struct HomeStatusDot: View {
    let color: Color

    var body: some View {
        Circle()
            .fill(color)
            .frame(width: 8, height: 8)
            .accessibilityHidden(true)
    }
}
