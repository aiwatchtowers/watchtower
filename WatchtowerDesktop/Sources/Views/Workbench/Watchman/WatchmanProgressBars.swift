import DesignKit
import SwiftUI
import WatchtowerCore

/// The goal's progress in the side panel: the tasks in one bar with a part per stage, and the legend (spec
/// 2026-12-29-watchman-manager, part 5; the criteria have their own count in "Done when"). A press opens Progress.
struct WatchmanProgressBars: View {
    let criteria: [WatchmanGoalPanel.Criterion]
    let isReached: Bool
    /// nil until Progress was read.
    let plan: WatchmanPanelPlan?
    /// Why there is no plan yet: the read's error; nil while it runs.
    let error: String?
    let openProgress: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            if let plan, plan.total > 0 {
                VStack(alignment: .leading, spacing: Spacing.compact) {
                    taskBar(plan)
                    legend(plan)
                }
            } else {
                note
            }
        }
        .padding(.horizontal, Spacing.regular)
        .padding(.top, Spacing.regular)
    }

    private func taskBar(_ plan: WatchmanPanelPlan) -> some View {
        let top = plan.top(criteria, isReached: isReached)
        return Button(action: openProgress) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                line(top)
                WatchmanPartsBar(parts: WatchmanPanelStage.allCases.map {
                    .init(count: plan.counts[$0] ?? 0, color: WatchmanMarks.barFill($0))
                })
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(WatchmanSessionCopy.tasksSentence(plan))
        .accessibilityValue(top.state ?? top.title)
    }

    /// The counts by stage, wrapped to the panel's width; the bar's own sentence says them to VoiceOver.
    private func legend(_ plan: WatchmanPanelPlan) -> some View {
        FlowLayout(spacing: Spacing.regular) {
            ForEach(WatchmanPanelStage.allCases.filter { (plan.counts[$0] ?? 0) > 0 }, id: \.self) { stage in
                HStack(spacing: Spacing.small) {
                    Circle()
                        .fill(WatchmanMarks.stage(stage).1)
                        .frame(width: IconSize.stateDot, height: IconSize.stateDot)
                    Text("\(plan.counts[stage] ?? 0) \(WatchmanSessionCopy.stageLabel(stage))")
                        .font(.caption.monospacedDigit())
                        .foregroundStyle(.secondary)
                }
            }
        }
        .accessibilityHidden(true)
    }

    /// In place of the tasks: reading, could not read, or none. It opens Progress too, where Retry is.
    private var note: some View {
        Button(action: openProgress) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                Text(plan == nil ? error ?? WatchmanSessionCopy.progressLoading : WatchmanSessionCopy.noTasks)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.leading)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
                stateChip(isReached ? WatchmanSessionCopy.reached : WatchmanSessionCopy.working)
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }

    private func line(_ top: WatchmanPanelPlan.Top) -> some View {
        HStack(spacing: Spacing.compact) {
            Text(top.title)
                .font(.callout.weight(.semibold).monospacedDigit())
                // The rewrite title is a sentence: at the panel's narrowest it takes a second line.
                .lineLimit(top.state == nil ? 2 : 1)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
            if let state = top.state { stateChip(state) }
        }
    }

    private func stateChip(_ text: String) -> some View {
        Chip(text: text, color: isReached ? Tone.success : Tone.status("purple"))
    }
}

/// A bar of coloured parts as wide as their counts, none so thin that it cannot be seen (`WatchmanBarLayout`).
struct WatchmanPartsBar: View {
    struct Part {
        let count: Int
        let color: Color

        var isEmpty: Bool { count < 1 }
    }

    let parts: [Part]

    static let minimumWidth: CGFloat = 3

    var body: some View {
        let shown = parts.filter { !$0.isEmpty }
        GeometryReader { geometry in
            let gaps = Spacing.tight * CGFloat(max(shown.count - 1, 0))
            let widths = WatchmanBarLayout.widths(counts: shown.map(\.count), total: geometry.size.width - gaps,
                                                  minimum: Self.minimumWidth)
            HStack(spacing: Spacing.tight) {
                ForEach(Array(shown.enumerated()), id: \.offset) { index, part in
                    Rectangle().fill(part.color).frame(width: widths[index])
                }
            }
        }
        .frame(height: Spacing.regular)
        // Barely rounded: a capsule's ends would cut most of a part of `minimumWidth`.
        .clipShape(RoundedRectangle(cornerRadius: Spacing.tight, style: .continuous))
    }
}
