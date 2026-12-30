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
        VStack(alignment: .leading, spacing: Spacing.compact) {
            top
            if let plan {
                let stages = plan.legend(isReached: isReached)
                if !stages.isEmpty { legend(stages, counts: plan.counts) }
                if let note = plan.rootNote(isReached: isReached) {
                    Text(note)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
        .padding(.horizontal, Spacing.regular)
        .padding(.top, Spacing.regular)
    }

    /// The top line, and the bar once the goal has tasks. A press opens Progress, where Retry of a failed read is.
    private var top: some View {
        let top = WatchmanPanelPlan.top(plan, error: error, criteria: criteria, isReached: isReached)
        let tasks = plan.flatMap { $0.total > 0 ? $0 : nil }
        return Button(action: openProgress) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                line(top, hasTasks: tasks != nil)
                if let tasks {
                    WatchmanPartsBar(parts: WatchmanPanelStage.allCases.map {
                        .init(count: tasks.counts[$0] ?? 0, color: WatchmanMarks.barFill($0))
                    })
                }
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(tasks.map(WatchmanSessionCopy.tasksSentence) ?? top.title)
        .accessibilityValue(top.state ?? top.title)
    }

    /// The counts by stage, wrapped to the panel's width; the bar's own sentence says them to VoiceOver.
    private func legend(_ stages: [WatchmanPanelStage], counts: [WatchmanPanelStage: Int]) -> some View {
        FlowLayout(spacing: Spacing.regular) {
            ForEach(stages, id: \.self) { stage in
                HStack(spacing: Spacing.small) {
                    Circle()
                        .fill(WatchmanMarks.stage(stage).1)
                        .frame(width: IconSize.stateDot, height: IconSize.stateDot)
                    Text("\(counts[stage] ?? 0) \(WatchmanSessionCopy.stageLabel(stage))")
                        .font(.caption.monospacedDigit())
                        .foregroundStyle(.secondary)
                }
            }
        }
        .accessibilityHidden(true)
    }

    private func line(_ top: WatchmanPanelPlan.Top, hasTasks: Bool) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Text(top.title)
                .font(hasTasks ? .callout.weight(.semibold).monospacedDigit() : .callout)
                .foregroundStyle(plan == nil ? AnyShapeStyle(.secondary) : AnyShapeStyle(.primary))
                .multilineTextAlignment(.leading)
                // A count stays on one line; the rewrite title is a sentence, and so is an error.
                .lineLimit(hasTasks ? (top.state == nil ? 2 : 1) : nil)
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
