import SwiftUI
import WatchtowerInterface
import WatchtowerKit

/// One goal of the With Watchman block (#3675 screen A): the session that shows its Watchman view (the umbrella), the goal,
/// how far it is and how long Watchman has had it; the goal's other sessions fold under it (#1509).
struct WatchmanListRow: Equatable, Identifiable {
    /// The session's id.
    let id: Int64
    let title: String
    /// Empty while the session is armed without a goal.
    let goal: String
    let tasksMerged: Int
    let tasksTotal: Int
    /// "1 of 4 tasks", or that the goal has none yet; empty while the tower publishes no progress, and without a goal
    /// (the tower publishes a zero for that too).
    let counts: String
    /// The Mac's words of its state, less the plain "Working" or "Running": "2 asks open" and "not watched" stay.
    let state: [MetaItem]
    /// The folder it runs in and the session it came from, as on an ordinary row; shown while it works too.
    let labels: [MetaItem]
    /// How long Watchman has had it; nil when the tower does not say.
    let time: String?
    /// The goal's target, by which the fold is remembered; 0 without a goal.
    let goalTarget: Int64
    /// The goal's other sessions, in the list's order; empty from an older tower.
    let folded: [SessionRowModel]
    /// How many of them wait for the owner, by the tower's rule.
    let foldWaiting: Int
    private let toneRow: SessionRowModel

    /// `asOf` and `publishedAt`: see `WatchmanClock`; the time stops counting while the Mac is asleep.
    init(
        _ record: WatchmanSession,
        session: TerminalSessionState,
        now: Date,
        asOf: Date?,
        publishedAt: Date? = nil,
        folded: [SessionRowModel] = [],
        foldWaiting: Int = 0
    ) {
        let row = SessionRowModel(session, now: now, asOf: asOf)
        id = session.id
        title = session.title
        goal = record.goal?.text ?? ""
        tasksMerged = record.progress?.merged ?? 0
        tasksTotal = record.progress?.tasks ?? 0
        counts = record.progress.map {
            if $0.tasks > 0 { return WatchmanPhoneText.tasksOf(merged: $0.merged, total: $0.tasks) }
            return record.goal == nil ? "" : WatchmanGoalProgress.noTasks
        } ?? ""
        state = Self.stateItems(session, row: row)
        labels = [row.folderLabel, row.fromParent].compactMap { $0 }.map { MetaItem(text: $0, tone: .secondary, role: .info) }
        let clock = WatchmanClock.time(now: now, asOf: asOf, publishedAt: publishedAt)
        time = record.since.map { WatchmanPhoneText.duration(clock.timeIntervalSince($0)) }
        goalTarget = record.goal?.targetID ?? 0
        self.folded = folded
        self.foldWaiting = foldWaiting
        toneRow = row
    }

    /// The other sessions drawn under the fold line: all of them while it is open, else only the one on screen beside
    /// the list.
    func shownFolded(isOpen: Bool, onScreen: (Int64) -> Bool) -> [SessionRowModel] {
        isOpen ? folded : folded.filter { onScreen($0.id) }
    }

    /// A folded row's words: its state in the Mac's words, its folder, and the session it came from unless that is the
    /// umbrella it stands under.
    func foldedWords(_ row: SessionRowModel) -> WatchmanStateWords {
        let isState = { (item: MetaItem) in
            switch item.role {
            case .session, .ask: true
            default: false
            }
        }
        let labels = [row.folderLabel, row.parentID == id ? nil : row.fromParent].compactMap { $0 }
        return WatchmanStateWords(
            state: row.panelMetaItems.filter(isState), labels: labels.map { MetaItem(text: $0, tone: .secondary, role: .info) })
    }

    /// A state in the Mac's words. The Mac joins the parts of its caption with " · " into one text ("Working · not
    /// watched · 2 asks open"); a working session's first part is left out when it is the plain word, and nothing else.
    private static func stateItems(_ session: TerminalSessionState, row: SessionRowModel) -> [MetaItem] {
        let items = row.panelMetaItems.enumerated().filter { $0.offset == 0 || $0.element.role == .ask }.map(\.element)
        guard let caption = items.first, let beside = besidePlainWork(session) else { return items }
        return beside.map { MetaItem(text: $0, tone: caption.tone, role: caption.role) } + items.dropFirst()
    }

    /// What a working session's caption says beside the plain "Working" or "Running"; nil when it does not start so.
    private static func besidePlainWork(_ session: TerminalSessionState) -> [String]? {
        let words = session.stateCaption.components(separatedBy: " · ")
        guard [.working, .running].contains(session.stateKind), ["Working", "Running"].contains(words[0]) else { return nil }
        return Array(words.dropFirst())
    }

    /// A working session's words for the panel's chip, by the row's own rule: "Working", then what the row shows.
    static func workingWords(_ session: TerminalSessionState) -> [String] {
        // The words do not depend on the time.
        let shown = stateItems(session, row: SessionRowModel(session, now: .distantPast)).map(\.text)
        return (besidePlainWork(session) == nil ? [] : [WatchmanPhoneText.stateWorking]) + shown
    }

    /// What VoiceOver reads for the row: everything it draws, its counts before its state.
    var spoken: String {
        var parts = [title, WatchmanPhoneText.withWatchman]
        if !goal.isEmpty { parts.append(goal) }
        if tasksTotal > 0 {
            parts.append(WatchmanPhoneText.tasksValue(merged: tasksMerged, total: tasksTotal))
        } else if !counts.isEmpty {
            parts.append(counts)
        }
        parts += (state + labels).map(\.text)
        if let time { parts.append(time) }
        return parts.joined(separator: ", ")
    }

    /// The state words' tones; a plainly working row draws none.
    var toneUses: [ToneUse] {
        (state.isEmpty ? [] : toneRow.toneUses)
            + (foldWaiting > 0 ? [ToneUse(element: "session \(id) fold waiting", tone: .waitingForYou, role: .waiting)] : [])
            + folded.flatMap(\.toneUses)
    }
}

/// The With Watchman block's rows on one purple panel; each opens its session, a long press offers what `menu` gives.
/// Drawn in the Workbench's list column: a row is a `RouteLink`, and the one the detail shows is marked (iPhone Duo
/// spec §3, §5). A goal's other sessions stand under a fold line of their own, folded until the owner opens it.
struct WatchmanListBlock: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnMode) private var mode

    let rows: [WatchmanListRow]
    let menu: (Int64) -> [WorkchatMenuItem]
    let onClose: (Int64) -> Void

    var body: some View {
        WatchmanPanel(padding: PhoneStateRow.plateInsets) {
            VStack(spacing: 0) {
                ForEach(Array(rows.enumerated()), id: \.element.id) { index, row in
                    if index > 0 { CardRowDivider() }
                    link(row.id) { WatchmanListRowView(row: row) }
                    if !row.folded.isEmpty {
                        CardRowDivider()
                        fold(row)
                    }
                }
            }
        }
    }

    private func link(_ id: Int64, @ViewBuilder label: () -> some View) -> some View {
        RouteLink(SessionRoute(id: id), label: label)
            .buttonStyle(.plain)
            .openedRow(SessionRoute(id: id), in: .workbench, scrollID: WorkbenchRowAnchor.session(id))
            .contextMenu { SessionRowMenu(id: id, menu: menu, onClose: onClose) }
    }

    @ViewBuilder
    private func fold(_ row: WatchmanListRow) -> some View {
        let isOpen = env.watchmanFolds.isOpen(goalTarget: row.goalTarget, hubID: env.activeHubID)
        WatchmanFoldLine(count: row.folded.count, waiting: row.foldWaiting, isOpen: isOpen) {
            withAnimation(Motion.toggle) { env.watchmanFolds.toggle(goalTarget: row.goalTarget, hubID: env.activeHubID) }
        }
        let shown = row.shownFolded(isOpen: isOpen) {
            mode != .stack && env.navigation.isOpen(SessionRoute(id: $0), in: .workbench)
        }
        if !shown.isEmpty {
            VStack(spacing: 0) {
                ForEach(shown) { session in
                    link(session.id) { WatchmanFoldedRowView(title: session.title, words: row.foldedWords(session)) }
                }
            }
            .overlay(alignment: .leading) { Rectangle().fill(Stroke.hairlineColor).frame(width: Stroke.hairline) }
            .padding(.leading, PhoneMetrics.watchmanAvatar / 2)
            .padding(.bottom, Spacing.regular)
        }
    }
}

/// "2 sessions", with how many of them wait for the owner; a tap folds or opens them.
private struct WatchmanFoldLine: View {
    let count: Int
    let waiting: Int
    let isOpen: Bool
    let toggle: () -> Void

    var body: some View {
        Button(action: toggle) {
            HStack(spacing: Spacing.compact) {
                Image(systemName: isOpen ? "chevron.down" : "chevron.right")
                    .frame(minWidth: PhoneMetrics.stateMark)
                // At the largest text sizes the two do not fit one line.
                ViewThatFits(in: .horizontal) {
                    HStack(spacing: Spacing.compact) { words(pillLines: 1) }
                    VStack(alignment: .leading, spacing: Spacing.small) { words(pillLines: nil) }
                }
                Spacer(minLength: 0)
            }
            .font(TypeScale.meta)
            .foregroundStyle(.secondary)
            .frame(minHeight: PhoneMetrics.minTouch)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(WatchmanPhoneText.foldSpoken(count: count, waiting: waiting))
        .accessibilityValue(isOpen ? "Expanded" : "Collapsed")
    }

    @ViewBuilder
    private func words(pillLines: Int?) -> some View {
        Text(WatchmanPhoneText.sessionsCount(count)).lineLimit(1)
        if waiting > 0 { WatchmanWaitingPill(text: WatchmanPhoneText.waitingCount(waiting), lines: pillLines) }
    }
}

/// One of the goal's other sessions: its title and its state's words.
private struct WatchmanFoldedRowView: View {
    let title: String
    let words: WatchmanStateWords

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(title).font(TypeScale.rowEmphasis).lineLimit(1)
            WatchmanStateWordsLine(words: words)
        }
        .padding(.leading, PhoneMetrics.watchmanAvatar / 2 + Spacing.cozy)
        .padding(.vertical, Spacing.regular)
        .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
        .contentShape(Rectangle())
        .accessibilityElement(children: .combine)
    }
}

private struct WatchmanListRowView: View {
    let row: WatchmanListRow

    var body: some View {
        HStack(alignment: .top, spacing: Spacing.cozy) {
            WatchmanShield(size: PhoneMetrics.watchmanAvatar)
            VStack(alignment: .leading, spacing: Spacing.small) {
                Text(row.title).font(TypeScale.rowEmphasis).lineLimit(1)
                if !row.goal.isEmpty {
                    Text(row.goal).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(1)
                }
                if !(row.state + row.labels).isEmpty {
                    WatchmanStateWordsLine(words: WatchmanStateWords(state: row.state, labels: row.labels))
                }
                if !row.counts.isEmpty || row.time != nil {
                    HStack(spacing: Spacing.regular) {
                        Text(row.counts).lineLimit(2)
                        Spacer(minLength: 0)
                        if let time = row.time { Text(time).monospacedDigit().lineLimit(1).layoutPriority(1) }
                    }
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                }
            }
        }
        .padding(.vertical, Spacing.cozy)
        .frame(maxWidth: .infinity, alignment: .leading)
        .contentShape(Rectangle())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(row.spoken)
    }
}

/// A row's state words as the purple panel draws them. The Mac's green is about 1.8:1 there: a wait for the owner is a
/// pill on the waiting tone, every other word is plain text.
struct WatchmanStateWords: Equatable {
    static let ink = PhoneTone.primary.color

    let waiting: String?
    let items: [MetaItem]

    init(state: [MetaItem], labels: [MetaItem]) {
        let waits = state.filter { $0.tone == .waitingForYou }.map(\.text)
        waiting = waits.isEmpty ? nil : waits.joined(separator: " · ")
        items = state.filter { $0.tone != .waitingForYou }.map { MetaItem(text: $0.text, tone: .primary, role: $0.role) } + labels
    }
}

/// Words that wait for the owner, on the purple panel.
private struct WatchmanWaitingPill: View {
    let text: String
    /// Nil: it wraps.
    var lines: Int? = 1

    /// A capsule's ends would cut into wrapped lines.
    private var shape: AnyShape {
        lines == 1 ? AnyShape(Capsule()) : AnyShape(RoundedRectangle(cornerRadius: Radius.container, style: .continuous))
    }

    var body: some View {
        Text(text)
            .fontWeight(.semibold)
            .lineLimit(lines)
            .foregroundStyle(SectionHeader.titleBadgeInk(on: .waitingForYou))
            .padding(.horizontal, Spacing.compact)
            .padding(.vertical, Spacing.tight)
            .background(SectionHeader.titleBadgeFill(.waitingForYou), in: shape)
    }
}

private struct WatchmanStateWordsLine: View {
    let words: WatchmanStateWords

    var body: some View {
        HStack(spacing: Spacing.compact) {
            if let waiting = words.waiting { WatchmanWaitingPill(text: waiting) }
            if !words.items.isEmpty { MetaLine(items: words.items) }
        }
        .font(TypeScale.meta)
    }
}

/// A session row's long press in the workbench list, With Watchman and state sections alike.
struct SessionRowMenu: View {
    let id: Int64
    let menu: (Int64) -> [WorkchatMenuItem]
    let onClose: (Int64) -> Void

    var body: some View {
        ForEach(menu(id), id: \.self) { item in
            Button(item.title, systemImage: item.systemImage, role: item.isDestructive ? .destructive : nil) {
                if item == .close { onClose(id) }
            }
        }
    }
}
