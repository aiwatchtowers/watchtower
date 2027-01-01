import SwiftUI
import WatchtowerCore

/// Watchman / Take back for one session (the session strip) or one target
/// (the target panel), over `WatchmanCenter` (spec 2026-11-16 §2, D47). In
/// the strip an armed session has one button over the places of two, with
/// a menu (spec 2026-12-09-watchman-mode §4). The arm sheet a first arm opens is the workbench page's
/// (`WatchmanArmSheet`); a failed call stays under the control.
struct WatchmanArmControl: View {
    enum Style {
        /// One row in the session strip.
        case strip
        /// The strip of a split pane (spec 2026-12-09
        /// workbench-header-compact §4): the unarmed button is its icon, the
        /// armed one leaves out its first word; the words are the tooltips.
        case stripCompact
        /// The target panel's block with its caption.
        case panel
    }

    let center: WatchmanCenter
    let scope: WatchmanArmScope
    /// The workbench the sheet's title names.
    let workbench: String
    let style: Style
    /// The session's or target's title the short and edit sheets name (nil:
    /// the session's own title, else its id).
    var title: String?
    /// The session's workbench (the strip): while Watchman still learns it
    /// the chip reads the learning percent. nil: never.
    var workbenchID: Int64?
    /// The session that shows the Watchman view of this one's goal (the strip): the line in the armed button's place,
    /// or that button's first menu item when the session has a Take back of its own.
    var umbrella: WatchmanUmbrellaLine?
    /// "since 01:40" on this clock (a design shot pins one).
    @Environment(\.calendar) private var calendar
    @State private var showsNotices = false

    private typealias Copy = WatchmanArmingCopy
    /// The tint of Watchman's own marks (the armed chip and card).
    static let tone = Tone.status("purple")

    /// The armed button's tint: green once it says that the goal is reached.
    static func armedTone(_ text: String) -> Color { text == Copy.stripReached ? Tone.status("green") : tone }

    /// How the scope stands.
    enum Arming: Equatable {
        case unarmed
        /// Handed over itself: Take back is here.
        case armed
        /// A session under an armed target: taken back on the target.
        case viaTarget
        /// A sub-session of a session Watchman has: taken back there.
        case viaSession

        init(_ state: WatchmanArmedState) {
            self = switch state.arming {
            case .none: .unarmed
            case .direct: .armed
            case .viaTarget: .viaTarget
            case .viaSession: .viaSession
            }
        }
    }

    /// The scope in a status read. A session's own state comes from the
    /// center, which reads the database (`armedState`).
    static func state(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> WatchmanArmedState {
        switch scope {
        case let .session(id):
            return WatchmanArmedState(session: id, in: status)
        case let .target(id):
            guard let status, let entry = status.armed.first(where: { $0.scope == .target && $0.id == id }) else {
                return .unarmed
            }
            return WatchmanArmedState(arming: .direct(since: entry.armedAt ?? status.modeSince), ownRow: true)
        case .allRunning:
            guard let status, status.mode != .off else { return .unarmed }
            return WatchmanArmedState(arming: .direct(since: status.modeSince))
        }
    }

    static func arming(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> Arming {
        Arming(state(scope, in: status))
    }

    /// "since": the session's own arming time (its target's when it
    /// came with one) or the target row's; else the status's `mode_since`.
    static func since(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> Date? {
        state(scope, in: status).since
    }

    private var state: WatchmanArmedState {
        if case let .session(id) = scope { return center.armedState(sessionID: id) }
        return Self.state(scope, in: center.lastStatus)
    }

    private var arming: Arming { Arming(state) }
    private var busy: Bool { center.armingHere.contains(scope) }

    /// The covering targets of a session that also has its own arming row.
    static func directUnderTargets(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> [Int64] {
        directUnderTargets(state(scope, in: status))
    }

    private static func directUnderTargets(_ state: WatchmanArmedState) -> [Int64] {
        state.ownRow ? state.targets : []
    }

    /// The tooltip of a session not (only) handed over itself: the covering
    /// targets or session, and whether the session also has its own row.
    static func viaTargetHelp(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> String {
        viaTargetHelp(state(scope, in: status))
    }

    private static func viaTargetHelp(_ state: WatchmanArmedState) -> String {
        Copy.throughHelp(state) ?? ""
    }

    /// Take back's tooltip: what still hands the session over after it.
    static func takeBackHelp(_ state: WatchmanArmedState) -> String {
        if !state.targets.isEmpty { return Copy.takeBackDirectHelp(targets: state.targets) }
        return state.through.map { Copy.takeBackDirectHelp(session: $0.session) } ?? Copy.takeBackHelp
    }

    /// The menu's line over Take back; nil when only its own row hands the
    /// session over.
    static func alsoThrough(_ state: WatchmanArmedState) -> String? {
        if !state.targets.isEmpty { return Copy.alsoThroughTargets(state.targets) }
        return state.through.map { Copy.alsoThroughSession($0.session) }
    }

    /// The strip's armed text: `Watchman · learning <p>%` while the workbench
    /// is still learning (tuning spec §3), then the goal's `Watchman · 7/10
    /// tasks · 10 h`, without a goal `Watchman · since <HH:MM>`.
    static func chipText(
        _ scope: WatchmanArmScope, workbench: Int64?, in status: WatchmanStatus?, calendar: Calendar
    ) -> String {
        chipText(state(scope, in: status), workbench: workbench, in: status, now: Date(), calendar: calendar)
    }

    static func chipText(
        _ state: WatchmanArmedState, workbench: Int64?, in status: WatchmanStatus?, now: Date, calendar: Calendar
    ) -> String {
        if let workbench, let percent = status?.workbench(workbench)?.learningPercent {
            return Copy.stripLearning(percent: percent)
        }
        if let goal = state.goal { return Copy.stripGoal(goal, since: state.since, now: now) }
        return Copy.stripArmed(since: state.since, calendar: calendar)
    }

    private var chipText: String {
        Self.chipText(state, workbench: workbenchID, in: center.lastStatus, now: center.now, calendar: calendar)
    }

    /// The warning lines under a control: the daemon is stopped while it is
    /// handed over (nothing decides), then the last call's notice.
    static func noticeLines(arming: Arming, daemon: WatchmanDaemonState, notice: String?) -> [String] {
        var lines: [String] = []
        if arming != .unarmed, daemon == .stopped { lines.append(Copy.daemonStopped) }
        if let notice { lines.append(notice) }
        return lines
    }

    private var lines: [String] {
        Self.noticeLines(arming: arming, daemon: center.daemon, notice: center.armNotice(scope))
    }

    var body: some View {
        Group {
            switch style {
            case .strip, .stripCompact: strip
            case .panel: panel
            }
        }
        // Each appearance rereads the arming (an arm made elsewhere shows);
        // a handed strip keeps rereading while its workbench learns, from
        // the moment learning starts (a first hand-over turns it on).
        .task(id: FollowKey(scope: scope, learning: followed != nil)) {
            await center.reread(followingLearning: followed)
        }
    }

    private struct FollowKey: Hashable {
        let scope: WatchmanArmScope
        let learning: Bool
    }

    /// The workbench whose learning a strip follows: its own, only while
    /// the strip is handed to Watchman and the workbench still learns — an
    /// unarmed strip reads the status once and never polls.
    static func followedWorkbench(_ workbench: Int64?, arming: Arming, in status: WatchmanStatus?) -> Int64? {
        guard arming != .unarmed, let workbench, status?.workbench(workbench)?.isStillLearning == true else {
            return nil
        }
        return workbench
    }

    private var followed: Int64? { Self.followedWorkbench(workbenchID, arming: arming, in: center.lastStatus) }

    // MARK: - Strip

    private var strip: some View {
        HStack(spacing: Spacing.regular) {
            // A notice wins room over the session name, which truncates.
            if hasNotices { stripNotices.frame(maxWidth: ListLayout.textColumn).layoutPriority(1) }
            if let umbrella, !state.ownRow, case let .session(id) = scope {
                WithWatchmanLink(line: umbrella, detail: armedDetail, isCompact: isCompact, items: ownItems(id))
            } else if arming == .unarmed {
                stripHandButton
            } else {
                armedMenu
            }
        }
    }

    private var isCompact: Bool { style == .stripCompact }

    /// The session's goal is reached. The tower drops the arming rows as it stamps the goal, so the strip says it
    /// from the goal, and only on a session it had.
    private var isReached: Bool {
        guard case let .session(id) = scope else { return false }
        return center.reachedByWatchman.contains(id)
    }

    /// The hand-over, also when it reads `◈ Goal reached ⌄`. One place in either case: the mode button stays beside it,
    /// so the strip keeps its width.
    private var stripHandButton: some View {
        let text = isReached ? Copy.stripReached : Copy.handTo
        return Button(action: handOver) {
            if isReached {
                Self.reachedLabel(isCompact: isCompact) { stripIcon }
            } else {
                HStack(spacing: Spacing.small) {
                    stripIcon
                    if !isCompact { Text(text) }
                }
            }
        }
        .buttonStyle(.kitStrip(width: isCompact ? StripButton.iconWidth : StripButton.width, tint: isReached ? Self.armedTone(text) : nil))
        .accessibilityLabel(text)
        .help(isReached ? "\(text)\n\(Copy.handHelp)" : Copy.handHelp)
        .disabled(busy)
    }

    /// `◈ Goal reached ⌄` in one place: a smaller type and gap than the other buttons, or it does not fit. A split's
    /// strip has room for the icon only.
    static func reachedLabel(isCompact: Bool, @ViewBuilder icon: () -> some View) -> some View {
        shortLabel(Copy.stripReachedShort, isCompact: isCompact, icon: icon)
    }

    private static func shortLabel(_ text: String, isCompact: Bool, @ViewBuilder icon: () -> some View) -> some View {
        HStack(spacing: Spacing.tight) {
            icon()
            if !isCompact {
                Text(text)
                Image(systemName: "chevron.down").imageScale(.small)
            }
        }
        .font(.subheadline.weight(.semibold))
    }

    /// `◈ Watchman · 7/10 tasks · 10 h ▾` over the places of the Watchman and the
    /// mode button, so the strip keeps its width. Under an umbrella the mode button stays and the goal's count is
    /// there, so this one says `◈ Watchman ▾` in its own place.
    private var armedMenu: some View {
        Menu {
            armedMenuItems
        } label: {
            if state.umbrella == nil {
                Self.armedLabel(chipText, isCompact: isCompact) { stripIcon }
            } else {
                Self.shortLabel(Copy.handTo, isCompact: isCompact) { stripIcon }
            }
        }
        .menuStyle(.button)
        .menuIndicator(.hidden)
        .buttonStyle(.kitStrip(width: armedWidth, tint: Self.armedTone(chipText)))
        .accessibilityLabel(chipText)
        .help([chipText, armedDetail]
            .filter { !$0.isEmpty }.joined(separator: "\n"))
        .disabled(busy)
    }

    private var armedDetail: String { Self.chipHelp(viaTarget: Self.viaTargetHelp(state), instruction: instructionHelp) }

    private var armedWidth: CGFloat {
        if state.umbrella != nil { return isCompact ? StripButton.iconWidth : StripButton.width }
        return isCompact ? StripButton.iconDoubleWidth : StripButton.doubleWidth
    }

    /// The armed button's label; a split's strip drops "Watchman · ". A count too long for the button leaves its time
    /// to the tooltip.
    static func armedLabel(_ text: String, isCompact: Bool, @ViewBuilder icon: () -> some View) -> some View {
        let shown = isCompact ? String(text.trimmingPrefix(Copy.stripPrefix)) : text
        return HStack(spacing: Spacing.small) {
            icon()
            // Two views, not a ForEach over the texts: they are often equal, and equal ids crash ViewThatFits.
            ViewThatFits(in: .horizontal) {
                Text(shown)
                Text(withoutTime(shown))
            }
            Image(systemName: "chevron.down").imageScale(.small)
        }
    }

    /// "Watchman · 88/188 tasks" of "Watchman · 88/188 tasks · 59 min"; any other text as it is.
    static func withoutTime(_ text: String) -> String {
        text.range(of: " tasks · ").map { text[..<$0.lowerBound] + " tasks" } ?? text
    }

    /// The shield, or a spinner while this session's command runs.
    @ViewBuilder private var stripIcon: some View {
        if busy {
            ProgressView().controlSize(.mini)
        } else {
            Image(systemName: WatchmanStyle.icon)
        }
    }

    private func ownItems(_ id: Int64) -> WatchmanOwnItems {
        WatchmanOwnItems(editInstruction: editInstruction, openJournal: center.openJournal.map { open in { open(id) } })
    }

    @ViewBuilder private var armedMenuItems: some View {
        if case let .session(id) = scope {
            if let umbrella {
                Button(umbrella.words, action: umbrella.open)
                Divider()
            }
            Button(Copy.menuGoal) { Task { await center.editGoal(sessionID: id, title: title) } }
            ownItems(id)
            // Without a row of its own the session is taken back on its target or its parent.
            if state.ownRow {
                Divider()
                if let line = Self.alsoThrough(state) { Text(line) }
                Button(Copy.takeBack) {
                    // A failure is the control's notice.
                    Task { try? await center.takeBack(sessionID: id) }
                }
                .help(Self.takeBackHelp(state))
            }
        }
    }

    // MARK: - Panel

    @ViewBuilder private var panel: some View {
        let target = Self.targetID(scope)
        VStack(alignment: .leading, spacing: Spacing.compact) {
            if arming == .unarmed {
                handButton
                Text(Copy.targetUnarmedCaption(target: target))
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            } else {
                armedCard(target)
            }
            notices
        }
    }

    private func armedCard(_ target: Int64) -> some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            HStack(spacing: Spacing.regular) {
                Image(systemName: WatchmanStyle.icon).foregroundStyle(Self.tone)
                Text(Copy.targetArmed(since: state.since, calendar: calendar))
                    .font(.callout.weight(.semibold))
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: Spacing.regular)
                takeBackButton
            }
            Text(Copy.targetArmedCaption(target: target))
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            // Under the caption: the panel is narrow, and the line keeps its width.
            instructionButton
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Self.tone.opacity(ChipTint.fillOpacity), in: RoundedRectangle(cornerRadius: Radius.row))
    }

    // MARK: - Parts

    /// The armed button's tooltip: the session's own instruction first,
    /// then where it is taken back.
    static func chipHelp(viaTarget: String, instruction: String?) -> String {
        [instruction, viaTarget].compactMap(\.self).filter { !$0.isEmpty }.joined(separator: "\n")
    }

    /// The first line of the scope's instruction, the chip's tooltip; nil
    /// without one.
    private var instructionHelp: String? {
        Copy.instructionHelp(center.instructions[scope] ?? "")
    }

    private func editInstruction() {
        Task { await center.editInstruction(scope, title: title) }
    }

    private func handOver() {
        Task { await center.handTo(scope, workbench: workbench, title: title) }
    }

    /// Instruction…: the edit sheet, the text it opens with as its tooltip.
    private var instructionButton: some View {
        Button(action: editInstruction) {
            Label(Copy.instructionButton, systemImage: Copy.instructionIcon)
        }
        .buttonStyle(.kitSecondary)
        .fixedSize()
        .help(instructionHelp ?? Copy.instructionButton)
        .disabled(busy)
    }

    private var handButton: some View {
        Button(action: handOver) {
            Label(Copy.handTo, systemImage: WatchmanStyle.icon)
        }
        .buttonStyle(.kitSecondary)
        .fixedSize()
        .disabled(busy)
    }

    private var takeBackButton: some View {
        Button(Copy.takeBack) {
            Task { await center.disarm(scope) }
        }
        .buttonStyle(.kitSecondary)
        .fixedSize()
        .disabled(busy)
    }

    /// In a narrow strip the line alone gives way first, before the folder and the session's name.
    var yieldsFirst: Bool { umbrella != nil && !state.ownRow && !hasNotices }

    /// The lines under the control: the daemon is stopped, the arming could
    /// not be read (with Retry), the last call's notice.
    private var hasNotices: Bool {
        !lines.isEmpty || center.armingReadError != nil
    }

    /// The strip is one row: its notice is cut there, and a click shows the
    /// whole of it with what can be done about it.
    private var stripNotices: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            readErrorLine(isCut: true)
            if !lines.isEmpty {
                Button { showsNotices = true } label: {
                    NoticeLine(text: lines.joined(separator: "\n"), isCut: true)
                }
                .buttonStyle(.plain)
                .accessibilityHint(Copy.showNotices)
                .popover(isPresented: $showsNotices, arrowEdge: .bottom) {
                    VStack(alignment: .leading, spacing: Spacing.regular) { noticeLines }
                        .padding(Spacing.large)
                        .frame(width: ListLayout.textColumn, alignment: .leading)
                        .popoverSurface()
                }
                // The last line gone (accepted, reread) leaves nothing to show.
                .onDisappear { showsNotices = false }
            }
        }
    }

    private var notices: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            readErrorLine(isCut: false)
            noticeLines
        }
    }

    @ViewBuilder private func readErrorLine(isCut: Bool) -> some View {
        if let error = center.armingReadError {
            HStack(spacing: Spacing.small) {
                NoticeLine(text: Copy.statusReadFailed(error), isCut: isCut)
                Button(Copy.retry) { Task { await center.reread() } }
                    .buttonStyle(.kitQuiet)
                    .fixedSize()
            }
        }
    }

    @ViewBuilder private var noticeLines: some View {
        ForEach(lines, id: \.self) { NoticeLine(text: $0) }
        if let risk = center.protectionRisk(scope) {
            WatchmanAcceptRiskButton(risk: risk, busy: center.acceptingRisk.contains(scope),
                                     error: center.acceptErrors[scope]) {
                Task { await center.acceptRisk(risk, scope: scope) }
            }
        }
    }

    private static func targetID(_ scope: WatchmanArmScope) -> Int64 {
        if case let .target(id) = scope { return id }
        return 0
    }
}

/// A failed call's line under (or beside) its control: a warning mark and
/// the text; `isCut` keeps it to two lines with the whole in the tooltip.
private struct NoticeLine: View {
    let text: String
    var isCut = false

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.small) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Tone.warning)
            Text(text)
                .lineLimit(isCut ? 2 : nil)
                .truncationMode(.tail)
                .fixedSize(horizontal: false, vertical: !isCut)
        }
        .font(.caption)
        .help(text)
    }
}
