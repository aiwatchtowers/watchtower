import SwiftUI
import WatchtowerKit

/// The Watchman screen's panel (#3675 screen B): the goal, the criteria bar with the session's state, the tasks bar
/// with its legend, and Progress. The whole panel opens Progress.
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

    /// The panel in words: the goal, the state and both bars' values.
    var spoken: String {
        var parts: [String] = []
        if let goal = record.goal { parts += [goal.text, WatchmanPhoneText.criteriaValue(goal.criteria)] }
        if let chip { parts.append(chip.text) }
        if let progress = record.progress, progress.tasks > 0 { parts.append(WatchmanTasksBarModel(progress).spoken) }
        return parts.joined(separator: ", ")
    }

    private func panel(_ progress: WatchmanProgress?) -> some View {
        WatchmanPanel {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                if let goal = record.goal {
                    Text(goal.text).font(TypeScale.rowEmphasis).lineLimit(2).multilineTextAlignment(.leading)
                    HStack(spacing: Spacing.regular) {
                        Text(WatchmanPhoneText.criteriaOf(met: goal.criteria.filter { $0.verdict == .met }.count, total: goal.criteria.count))
                            .fontWeight(.semibold)
                        Spacer(minLength: 0)
                        if let chip { WatchmanStateChipView(chip: chip) }
                    }
                    .font(TypeScale.meta)
                    WatchmanCriteriaBar(criteria: goal.criteria, height: PhoneMetrics.segmentBar)
                }
                if let progress {
                    if progress.tasks > 0 {
                        WatchmanTasksBar(bar: WatchmanTasksBarModel(progress))
                    } else {
                        WatchmanProgressLink().frame(maxWidth: .infinity, alignment: .trailing)
                    }
                }
            }
        }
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

/// One segment per criterion: green met, red not met, grey open.
struct WatchmanCriteriaBar: View {
    let criteria: [WatchmanSession.Criterion]
    var height = PhoneMetrics.progressBar

    var body: some View {
        HStack(spacing: Spacing.tight) {
            ForEach(criteria) { criterion in
                Capsule().fill(WatchmanMark.tone(criterion.verdict).color.opacity(criterion.verdict == .open ? ChipTint.strokeOpacity : 1))
            }
        }
        .frame(height: height)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(WatchmanPhoneText.criteriaValue(criteria))
    }
}

/// The goal's tasks as the bar draws them: merged, in review and coding in colour, the rest (planned, waiting) grey.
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
        let moving = progress.items.filter { !$0.blocked && [.review, .code].contains($0.stage) }
        // A task sent back from review is coded again (the tower's stage), and is named by the round that sent it back.
        let isSentBack = { (item: WatchmanProgress.Item) in item.rounds.last?.sentBack == true }
        let inReview = moving.filter { $0.stage == .review || isSentBack($0) }.sorted { $0.rounds.count > $1.rounds.count }
        // Reviews first, the furthest round first; each stage and round is one part, as the legend names it.
        for item in inReview + moving.filter({ $0.stage == .code && !isSentBack($0) }) {
            let part = Part(text: isSentBack(item) ? WatchmanPhoneText.reviewRound(item) : WatchmanPhoneText.stage(item),
                            tone: isSentBack(item) ? .red : .blue, count: 1)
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

/// "1 of 4 tasks" with its percent, the bar, its legend and Progress.
private struct WatchmanTasksBar: View {
    let bar: WatchmanTasksBarModel

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.compact) {
            HStack {
                Text(WatchmanPhoneText.tasksOf(merged: bar.merged, total: bar.total)).fontWeight(.semibold)
                Spacer(minLength: Spacing.regular)
                Text(bar.percent).monospacedDigit().foregroundStyle(.secondary)
            }
            .font(TypeScale.meta)
            segments
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Spacing.cozy) {
                    legend
                    Spacer(minLength: Spacing.regular)
                    WatchmanProgressLink()
                }
                VStack(alignment: .leading, spacing: Spacing.small) {
                    legend
                    WatchmanProgressLink().frame(maxWidth: .infinity, alignment: .trailing)
                }
            }
        }
    }

    private var segments: some View {
        GeometryReader { geometry in
            let unit = geometry.size.width / CGFloat(max(1, bar.parts.reduce(bar.rest) { $0 + $1.count }))
            HStack(spacing: 0) {
                ForEach(Array(bar.parts.enumerated()), id: \.offset) { _, part in
                    Rectangle().fill(part.tone.color).frame(width: unit * CGFloat(part.count))
                }
                Rectangle().fill(PhoneTone.gray.color.opacity(ChipTint.strokeOpacity))
            }
        }
        .frame(height: PhoneMetrics.segmentBar)
        .clipShape(Capsule())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(bar.spoken)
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
