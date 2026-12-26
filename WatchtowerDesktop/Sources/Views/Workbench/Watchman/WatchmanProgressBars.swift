import DesignKit
import SwiftUI
import WatchtowerCore

/// The goal's progress in the side panel (spec 2026-12-25-watchman-fewer-handoffs, part 2): the criteria in steps, the
/// tasks in one bar with a part per stage, and the legend. A press on a bar opens Progress.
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
            if !criteria.isEmpty { criteriaBar }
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

    private var criteriaBar: some View {
        Button(action: openProgress) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                line(WatchmanSessionCopy.criteriaCount(met: met, total: criteria.count)) { stateChip }
                WatchmanCriteriaBar(verdicts: criteria.map(\.verdict))
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(WatchmanSessionCopy.criteriaSentence(criteria))
        .accessibilityValue(stateText)
    }

    private func taskBar(_ plan: WatchmanPanelPlan) -> some View {
        Button(action: openProgress) {
            VStack(alignment: .leading, spacing: Spacing.small) {
                line(WatchmanSessionCopy.tasksCount(merged: plan.merged.count, total: plan.total)) {
                    // With no criteria this is the only line, so it says how the goal stands.
                    if criteria.isEmpty {
                        stateChip
                    } else {
                        Text(WatchmanSessionCopy.percent(plan.merged.count, of: plan.total))
                            .font(.caption.monospacedDigit())
                            .foregroundStyle(.secondary)
                    }
                }
                WatchmanPartsBar(parts: WatchmanPanelStage.allCases.map {
                    .init(count: plan.counts[$0] ?? 0, color: WatchmanMarks.barFill($0))
                })
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(WatchmanSessionCopy.tasksSentence(plan))
        .accessibilityValue(criteria.isEmpty ? stateText : "")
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
                if criteria.isEmpty { stateChip }
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
    }

    private func line(_ title: String, @ViewBuilder trailing: () -> some View) -> some View {
        HStack(spacing: Spacing.compact) {
            Text(title)
                .font(.callout.weight(.semibold).monospacedDigit())
                .lineLimit(1)
                .frame(maxWidth: .infinity, alignment: .leading)
            trailing()
        }
    }

    private var met: Int { criteria.count { $0.verdict == .met } }
    private var stateText: String { isReached ? WatchmanSessionCopy.reached : WatchmanSessionCopy.working }
    private var stateChip: some View {
        Chip(text: stateText, color: isReached ? Tone.success : Tone.status("purple"))
    }
}

/// One step per criterion, in the goal's order; past `maxSteps` one continuous bar: met, not met, open.
struct WatchmanCriteriaBar: View {
    let verdicts: [WatchmanGoalPanel.Verdict]

    static let maxSteps = 12

    var body: some View {
        if verdicts.count > Self.maxSteps {
            WatchmanPartsBar(parts: [WatchmanGoalPanel.Verdict.met, .notMet, .open].map { verdict in
                .init(count: verdicts.count { $0 == verdict }, color: WatchmanMarks.barFill(verdict))
            })
        } else {
            HStack(spacing: Spacing.tight) {
                ForEach(Array(verdicts.enumerated()), id: \.offset) { _, verdict in
                    Capsule().fill(WatchmanMarks.barFill(verdict))
                }
            }
            .frame(height: Spacing.regular)
        }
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
