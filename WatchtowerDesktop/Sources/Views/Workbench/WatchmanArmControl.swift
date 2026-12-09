import SwiftUI
import WatchtowerCore

/// Hand to Watchman / Take back for one session (the session strip) or one
/// target (the target panel), over `WatchmanCenter` (spec 2026-11-16 §2,
/// D47). The arm sheet a first arm opens is the workbench page's
/// (`WatchmanArmSheet`); a failed call stays under the control.
struct WatchmanArmControl: View {
    enum Style {
        /// One row in the session strip.
        case strip
        /// The strip of a split pane (spec 2026-12-09
        /// workbench-header-compact §4): the buttons are their icons, the
        /// armed chip Watchman's filled shield; the words are the tooltips.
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
    /// "since 01:40" on this clock (a design shot pins one).
    @Environment(\.calendar) private var calendar

    private typealias Copy = WatchmanArmingCopy
    /// The tint of Watchman's own marks (the armed chip and card).
    static let tone = Tone.status("purple")

    /// How the scope stands in the last status read.
    enum Arming: Equatable {
        case unarmed
        /// Handed over itself: Take back is here.
        case armed
        /// A session under an armed target: taken back on the target.
        case viaTarget
    }

    static func arming(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> Arming {
        guard let status else { return .unarmed }
        switch scope {
        case let .session(id):
            // Under an armed target it stays the twin's whatever its own row
            // says: Take back here would not return it.
            if let entry = status.armedSessions[id], entry.target != 0 { return .viaTarget }
            return status.isArmed(session: id) ? .armed : .unarmed
        case let .target(id):
            return status.isArmed(target: id) ? .armed : .unarmed
        case .allRunning:
            return status.mode == .off ? .unarmed : .armed
        }
    }

    /// "since": the session's own arming time (its target's when it
    /// came with one) or the target row's; else the status's `mode_since`.
    static func since(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> Date? {
        guard let status else { return nil }
        let own: Date? = switch scope {
        case let .session(id): status.armedSessions[id]?.armedAt
        case let .target(id): status.armed.first { $0.scope == .target && $0.id == id }?.armedAt
        case .allRunning: nil
        }
        return own ?? status.modeSince
    }

    private var arming: Arming { Self.arming(scope, in: center.lastStatus) }
    private var busy: Bool { center.armingHere.contains(scope) }
    private var viaTargetHelp: String { Self.viaTargetHelp(scope, in: center.lastStatus) }

    /// The via-target tooltip: the covering target, and whether the session
    /// also has its own row.
    /// The covering target of a session that also has its own arming row.
    static func directUnderTarget(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> Int64? {
        guard case let .session(id) = scope, let status, let entry = status.armedSessions[id], entry.target != 0,
              status.armed.contains(where: { $0.scope == .session && $0.id == id }) else { return nil }
        return entry.target
    }

    static func viaTargetHelp(_ scope: WatchmanArmScope, in status: WatchmanStatus?) -> String {
        guard case let .session(id) = scope, let status, let entry = status.armedSessions[id] else { return "" }
        let direct = status.armed.contains { $0.scope == .session && $0.id == id }
        return Copy.viaTargetHelp(target: entry.target, direct: direct)
    }
    private var since: Date? { Self.since(scope, in: center.lastStatus) }

    /// The strip chip: `Watchman · learning <p>%` while the workbench is
    /// still learning (tuning spec §3), else `Watchman · since <HH:MM>`.
    static func chipText(
        _ scope: WatchmanArmScope, workbench: Int64?, in status: WatchmanStatus?, calendar: Calendar
    ) -> String {
        if let workbench, let percent = status?.workbench(workbench)?.learningPercent {
            return Copy.stripLearning(percent: percent)
        }
        return Copy.stripArmed(since: since(scope, in: status), calendar: calendar)
    }

    private var chipText: String {
        Self.chipText(scope, workbench: workbenchID, in: center.lastStatus, calendar: calendar)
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
        Self.noticeLines(arming: arming, daemon: center.daemon, notice: center.armNotices[scope])
    }

    var body: some View {
        Group {
            switch style {
            case .strip: strip
            case .stripCompact: strip.labelStyle(.iconOnly)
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
            if hasNotices { notices.frame(maxWidth: ListLayout.textColumn).layoutPriority(1) }
            switch arming {
            case .armed:
                armedChip
                    .help([chipText, instructionHelp].compactMap(\.self).joined(separator: "\n"))
                instructionButton
                takeBackButton.help(Copy.takeBackHelp)
            case .viaTarget:
                armedChip
                    .help([chipText, Self.chipHelp(viaTarget: viaTargetHelp, instruction: instructionHelp)].joined(separator: "\n"))
                instructionButton
                // Also handed over itself: Take back removes that row only.
                if let target = Self.directUnderTarget(scope, in: center.lastStatus) {
                    takeBackButton.help(Copy.takeBackDirectHelp(target: target))
                }
            case .unarmed:
                handButton.help(Copy.handHelp)
            }
        }
    }

    /// The handed-over mark: `● Watchman · since 01:40`, or in a split
    /// Watchman's filled shield with that text as its label.
    @ViewBuilder private var armedChip: some View {
        if style == .stripCompact {
            Image(systemName: "checkmark.shield.fill")
                .foregroundStyle(Self.tone)
                .accessibilityLabel(chipText)
        } else {
            Chip(text: chipText, color: Self.tone, dot: true)
                .fixedSize()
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
                Text(Copy.targetArmed(since: since, calendar: calendar))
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

    /// A via-target chip's tooltip: the session's own instruction first,
    /// then where it is taken back.
    static func chipHelp(viaTarget: String, instruction: String?) -> String {
        [instruction, viaTarget].compactMap(\.self).filter { !$0.isEmpty }.joined(separator: "\n")
    }

    /// The first line of the scope's instruction, the chip's tooltip; nil
    /// without one.
    private var instructionHelp: String? {
        Copy.instructionHelp(center.instructions[scope] ?? "")
    }

    /// Instruction…: the edit sheet, the text it opens with as its tooltip.
    private var instructionButton: some View {
        Button {
            Task { await center.editInstruction(scope, title: title) }
        } label: {
            Label(Copy.instructionButton, systemImage: Copy.instructionIcon)
        }
        .buttonStyle(.kitSecondary)
        .fixedSize()
        .help(instructionHelp ?? Copy.instructionButton)
        .disabled(busy)
    }

    private var handButton: some View {
        Button {
            Task { await center.handTo(scope, workbench: workbench, title: title) }
        } label: {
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

    /// The lines under the control: the daemon is stopped, the arming could
    /// not be read (with Retry), the last call's notice.
    private var hasNotices: Bool {
        !lines.isEmpty || center.armingReadError != nil
    }

    @ViewBuilder private var notices: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let error = center.armingReadError {
                HStack(spacing: Spacing.small) {
                    NoticeLine(text: Copy.statusReadFailed(error))
                    Button(Copy.retry) { Task { await center.reread() } }
                        .buttonStyle(.kitQuiet)
                        .fixedSize()
                }
            }
            ForEach(lines, id: \.self) { NoticeLine(text: $0) }
        }
    }

    private static func targetID(_ scope: WatchmanArmScope) -> Int64 {
        if case let .target(id) = scope { return id }
        return 0
    }
}

/// A failed call's line under (or beside) its control: a warning mark and
/// the text, the whole of it in the tooltip.
private struct NoticeLine: View {
    let text: String

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.small) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Tone.warning)
            Text(text).lineLimit(2).truncationMode(.tail)
        }
        .font(.caption)
        .help(text)
    }
}
