import SwiftUI
import WatchtowerInterface
import WatchtowerKit

/// The Watchman screen's panel (#3675 screen B, watchman-manager mockup): the goal, how many of its tasks are merged
/// with the session's state, the tasks bar with its legend, and Progress. The whole panel opens Progress; with nothing
/// to draw it is not there.
struct WatchmanStatusPanel: View {
    let record: WatchmanSession
    let session: TerminalSessionState?
    let openProgress: () -> Void

    var body: some View {
        if opensProgress {
            Button(action: openProgress) { panel(record.progress) }
                .buttonStyle(.plain)
                .accessibilityLabel(spoken)
                .accessibilityHint(WatchmanPhoneText.progress)
        } else if isDrawn {
            panel(nil)
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(spoken)
        }
    }

    /// Nothing to say of a session the replica does not have.
    private var chip: WatchmanStateChip? { session.map(WatchmanStateChip.init) }

    /// What the panel says of the goal's tasks.
    enum Line: Equatable {
        case tasks(String)
        case noTasks(String)
        /// Every task is merged and only a criterion's text holds the goal.
        case held(String)

        var text: String {
            switch self {
            case let .tasks(text), let .noTasks(text), let .held(text): text
            }
        }
    }

    /// Nil while the tower publishes no progress, and of a session with no goal and no task.
    var line: Line? {
        guard let progress = record.progress else { return nil }
        if let held = WatchmanProgressRows.heldLine(progress) { return .held(held) }
        guard progress.tasks > 0 else { return record.goal == nil ? nil : .noTasks(WatchmanGoalProgress.noTasks) }
        return .tasks(WatchmanPhoneText.tasksOf(merged: progress.merged, total: progress.tasks))
    }

    /// A goal, a line of tasks or a state: without one the panel is an empty box.
    var isDrawn: Bool { record.goal != nil || line != nil || chip != nil }
    var opensProgress: Bool { record.progress != nil && isDrawn }
    /// With no line, Progress stands under the chip.
    var linkUnderChip: Bool { opensProgress && line == nil }

    /// The panel in words: the tasks, the goal, the state.
    var spoken: String {
        var parts: [String] = []
        if case .tasks = line, let progress = record.progress {
            parts.append(WatchmanTasksBarModel(progress).spoken)
        } else if let line {
            parts.append(line.text)
        }
        if let goal = record.goal { parts.append(goal.text) }
        if let chip { parts.append(chip.text) }
        return parts.joined(separator: ", ")
    }

    private func panel(_ progress: WatchmanProgress?) -> some View {
        WatchmanPanel {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                if let goal = record.goal {
                    Text(goal.text).font(TypeScale.rowEmphasis).lineLimit(2).multilineTextAlignment(.leading)
                }
                if let progress, let line {
                    tasks(line, bar: WatchmanTasksBarModel(progress))
                } else {
                    if let chip { WatchmanStateChipView(chip: chip) }
                    if linkUnderChip { WatchmanProgressLink().frame(maxWidth: .infinity, alignment: .trailing) }
                }
            }
        }
    }

    @ViewBuilder
    private func tasks(_ line: Line, bar: WatchmanTasksBarModel) -> some View {
        HStack(spacing: Spacing.regular) {
            switch line {
            case .noTasks: Text(line.text).foregroundStyle(.secondary)
            case .tasks: Text(line.text).fontWeight(.semibold).fixedSize()
            case .held: Text(line.text).fontWeight(.semibold).multilineTextAlignment(.leading)
            }
            Spacer(minLength: 0)
            // The held line needs the row's width; the state stands under its bar.
            if let chip, !isHeld(line) { WatchmanStateChipView(chip: chip) }
            if case .tasks = line { Text(bar.percent).monospacedDigit().foregroundStyle(.secondary).fixedSize() }
        }
        .font(TypeScale.meta)
        switch line {
        case .tasks: WatchmanTasksBar(bar: bar)
        case .noTasks: WatchmanProgressLink().frame(maxWidth: .infinity, alignment: .trailing)
        case .held:
            WatchmanTasksSegments(bar: bar)
            HStack(spacing: Spacing.regular) {
                if let chip { WatchmanStateChipView(chip: chip) }
                Spacer(minLength: 0)
                WatchmanProgressLink()
            }
        }
    }

    private func isHeld(_ line: Line) -> Bool {
        if case .held = line { true } else { false }
    }
}

/// The session's state on the panel: Working in purple with what stands beside it, a wait for the owner in the waiting tone, else the Mac's words.
struct WatchmanStateChip: Equatable {
    let text: String
    let tone: PhoneTone

    init(text: String, tone: PhoneTone) {
        self.text = text
        self.tone = tone
    }

    /// The Mac's resolved state decides, never the count of open asks: a failed or finished session can have some too.
    init(_ session: TerminalSessionState) {
        switch session.stateKind {
        case .needsApproval: self.init(text: WatchmanPhoneText.needsApproval, tone: .waitingForYou)
        case .waitingOnAsk: self.init(text: WatchmanPhoneText.waitingForYou, tone: .waitingForYou)
        case .working, .running: self.init(text: WatchmanListRow.workingWords(session).joined(separator: " · "), tone: .purple)
        default:
            let tone = PhoneTone(session.stateTone)
            self.init(text: session.stateCaption.components(separatedBy: " · ")[0], tone: tone == .secondary ? .gray : tone)
        }
    }
}

private struct WatchmanStateChipView: View {
    let chip: WatchmanStateChip

    var body: some View {
        Text(chip.text)
            .font(TypeScale.pill)
            .fontWeight(.semibold)
            .lineLimit(1)
            // Black on the waiting tone, as the section pills: white on system orange is about 2:1.
            .foregroundStyle(chip.tone == .waitingForYou ? SectionHeader.titleBadgeInk(on: chip.tone) : .white)
            .padding(.horizontal, Spacing.regular)
            .padding(.vertical, Spacing.tight)
            .background(SectionHeader.titleBadgeFill(chip.tone), in: Capsule())
    }
}

/// The goal's tasks as the bar draws them: merged, in review, coding and blocked in colour, planned and the rest grey.
struct WatchmanTasksBarModel: Equatable {
    struct Part: Equatable {
        let text: String
        let tone: PhoneTone
        let count: Int
    }

    let merged: Int
    let total: Int
    let parts: [Part]
    /// The tasks no part shows.
    let rest: Int

    init(_ progress: WatchmanProgress) {
        merged = progress.merged
        total = progress.tasks
        // One part per stage, as the mockup's legend names them. A task sent back from review is coded again, so it is
        // one of the coding ones.
        let open = progress.items.filter { !$0.blocked }
        let counts: [(String, PhoneTone, Int)] = [
            (WatchmanGoalProgress.Stage.merged.word, .green, progress.merged),
            (WatchmanGoalProgress.Stage.review.word, .blue, open.count { $0.stage == .review }),
            (WatchmanGoalProgress.Stage.coding.word, .purple, open.count { $0.stage == .code }),
            // The row's word; merged wins over blocked.
            (WatchmanPhoneText.blocked, .waitingForYou, progress.items.count { $0.blocked && $0.stage != .merged }),
            (WatchmanGoalProgress.Stage.planned.word, .gray, open.count { $0.stage == .plan })
        ]
        parts = counts.filter { $0.2 > 0 }.map { Part(text: "\($0.2) \($0.0)", tone: $0.1, count: $0.2) }
        rest = max(0, progress.tasks - parts.reduce(0) { $0 + $1.count })
    }

    /// The Mac's number.
    var percent: String { WatchmanGoalProgress.percent(merged, of: total) }

    /// The bar's value: "1 of 4 tasks merged, 1 in review, 1 coding".
    var spoken: String {
        ([WatchmanPhoneText.tasksValue(merged: merged, total: total)] + parts.filter { $0.tone != .green }.map(\.text))
            .joined(separator: ", ")
    }
}

/// The tasks bar, its legend and Progress.
private struct WatchmanTasksBar: View {
    let bar: WatchmanTasksBarModel

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            WatchmanTasksSegments(bar: bar)
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Spacing.cozy) {
                    legend
                    Spacer(minLength: Spacing.regular)
                    WatchmanProgressLink()
                }
                VStack(alignment: .leading, spacing: Spacing.small) {
                    FlowRow(spacing: Spacing.cozy) { legend }
                    WatchmanProgressLink().frame(maxWidth: .infinity, alignment: .trailing)
                }
            }
        }
    }

    private var legend: some View {
        ForEach(Array(bar.parts.enumerated()), id: \.offset) { _, part in
            HStack(spacing: Spacing.small) {
                Circle().fill(part.tone.color).frame(width: PhoneMetrics.priorityDot, height: PhoneMetrics.priorityDot)
                Text(part.text).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(1)
            }
        }
    }
}

/// The bar alone: a part per stage, as wide as its count.
struct WatchmanTasksSegments: View {
    let bar: WatchmanTasksBarModel

    var body: some View {
        GeometryReader { geometry in
            let unit = geometry.size.width / CGFloat(max(1, bar.parts.reduce(bar.rest) { $0 + $1.count }))
            HStack(spacing: 0) {
                ForEach(Array(bar.parts.enumerated()), id: \.offset) { _, part in
                    Rectangle()
                        .fill(part.tone.color.opacity(part.tone == .gray ? ChipTint.strokeOpacity : 1))
                        .frame(width: unit * CGFloat(part.count))
                }
                Rectangle().fill(PhoneTone.gray.color.opacity(ChipTint.strokeOpacity))
            }
        }
        .frame(height: PhoneMetrics.segmentBar)
        .clipShape(Capsule())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(bar.spoken)
    }
}

/// "Progress ›" in purple: the panel around it is the button.
private struct WatchmanProgressLink: View {
    var body: some View {
        HStack(spacing: Spacing.tight) {
            Text(WatchmanPhoneText.progress).lineLimit(1)
            Image(systemName: "chevron.right").imageScale(.small)
        }
        .font(TypeScale.meta.weight(.semibold))
        .foregroundStyle(PhoneTone.purple.color)
        .fixedSize()
    }
}
