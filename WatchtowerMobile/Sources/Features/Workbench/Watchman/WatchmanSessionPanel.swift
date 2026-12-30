import SwiftUI
import WatchtowerInterface
import WatchtowerKit

/// The Watchman screen's panel (#3675 screen B, watchman-manager mockup): the goal, how many of its tasks are merged
/// with the session's state, the tasks bar with its legend, and Progress. The whole panel opens Progress.
struct WatchmanStatusPanel: View {
    let record: WatchmanSession
    let session: TerminalSessionState?
    let openProgress: () -> Void

    var body: some View {
        if let progress = record.progress {
            Button(action: openProgress) { panel(progress) }
                .buttonStyle(.plain)
                .accessibilityLabel(spoken)
                .accessibilityHint(WatchmanPhoneText.progress)
        } else {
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

    /// Nil while the tower publishes no progress.
    var line: Line? {
        guard let progress = record.progress else { return nil }
        if let held = WatchmanProgressRows.heldLine(progress) { return .held(held) }
        guard progress.tasks > 0 else { return .noTasks(WatchmanGoalProgress.noTasks) }
        return .tasks(WatchmanPhoneText.tasksOf(merged: progress.merged, total: progress.tasks))
    }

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
                } else if let chip {
                    WatchmanStateChipView(chip: chip)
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

/// The goal's tasks as the bar draws them: merged, in review and coding in colour, planned and the rest (waiting) grey.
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
        var parts: [Part] = []
        if progress.merged > 0 { parts.append(Part(text: "\(progress.merged) merged", tone: .green, count: progress.merged)) }
        let moving = progress.items.filter { !$0.blocked && [.review, .code, .plan].contains($0.stage) }
        // A task sent back from review is coded again (the tower's stage), and is named by the round that sent it back.
        let isSentBack = { (item: WatchmanProgress.Item) in item.rounds.last?.sentBack == true }
        let inReview = moving.filter { $0.stage == .review || isSentBack($0) }.sorted { $0.rounds.count > $1.rounds.count }
        // Reviews first, the furthest round first; each stage and round is one part, as the legend names it.
        let others = [WatchmanProgress.Stage.code, .plan].flatMap { stage in moving.filter { $0.stage == stage && !isSentBack($0) } }
        for item in inReview + others {
            let part = isSentBack(item)
                ? Part(text: WatchmanPhoneText.reviewRound(item), tone: .red, count: 1)
                : Part(text: WatchmanPhoneText.stage(item), tone: Self.tone(item.stage), count: 1)
            let same = parts.firstIndex { $0.text == part.text && $0.tone == part.tone }
            if let same {
                parts[same] = Part(text: part.text, tone: part.tone, count: parts[same].count + 1)
            } else {
                parts.append(part)
            }
        }
        self.parts = parts.map { $0.tone == .green ? $0 : Part(text: "\($0.count) \($0.text)", tone: $0.tone, count: $0.count) }
        rest = max(0, progress.tasks - parts.reduce(0) { $0 + $1.count })
    }

    private static func tone(_ stage: WatchmanProgress.Stage) -> PhoneTone {
        switch stage {
        case .review: .blue
        case .code: .purple
        default: .gray
        }
    }

    /// 0% only while none is merged, 100% only when all are.
    var percent: String {
        guard total > 0, merged > 0 else { return "0%" }
        return merged >= total ? "100%" : "\(min(99, max(1, merged * 100 / total)))%"
    }

    /// The bar's value: "1 of 4 tasks merged, 1 review 3, 1 coding".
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
                    HStack(spacing: Spacing.cozy) { legend }
                    WatchmanProgressLink().frame(maxWidth: .infinity, alignment: .trailing)
                }
                VStack(alignment: .leading, spacing: Spacing.small) {
                    legend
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
