import DesignKit
import SwiftUI
import WatchtowerCore

/// A plan task opened from the side panel: its stage, what the agent does now, its review rounds and its changes.
/// Which criterion a task serves and its diff stat are not stored, so they are not shown.
struct WatchmanTaskDetail: View {
    let model: WatchmanSessionViewModel
    let targetID: Int64
    let actions: WatchmanSessionActions

    var body: some View {
        WatchmanBackLink(model: model)
        if let index = model.tasks.firstIndex(where: { $0.targetID == targetID }) {
            let item = model.tasks[index]
            WatchmanPanelHeader(
                title: WatchmanSessionCopy.taskTitle(index: index + 1, total: model.tasks.count, session: item.sessionID),
                link: item.sessionID > 0 ? WatchmanSessionCopy.open : nil,
                action: { actions.openSession(item.sessionID) }, open: nil
            )
            WatchmanDetailText(text: item.title, emphasized: true)
            HStack(spacing: Spacing.regular) {
                WatchmanStageBar(item: item)
                Text(WatchmanSessionCopy.taskMeta(item))
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .padding(.horizontal, Spacing.regular)
            if !item.now.isEmpty {
                WatchmanPanelHeader(title: WatchmanSessionCopy.now)
                WatchmanDetailText(text: item.now)
            }
            if !item.rounds.isEmpty {
                WatchmanPanelHeader(title: WatchmanSessionCopy.rounds)
                ForEach(Array(item.rounds.enumerated().reversed()), id: \.offset) { number, round in
                    let mark = WatchmanMarks.round(round)
                    WatchmanPanelRow(mark: mark.0, tone: mark.1,
                                     text: WatchmanSessionCopy.roundLine(round, number: number + 1,
                                                                         calendar: model.calendar))
                }
            }
            if item.sessionID > 0 {
                WatchmanPanelHeader(title: WatchmanSessionCopy.changes, link: WatchmanSessionCopy.diff,
                                    action: { actions.openChanges(item.sessionID) }, open: nil)
            }
        }
    }
}

/// A task's stages — Plan, Code, Review, Merged — as segments: done green, the current one purple (red when its
/// last review round sent it back), the rest empty.
struct WatchmanStageBar: View {
    let item: WatchmanProgress.Item

    var body: some View {
        HStack(spacing: Spacing.tight) {
            ForEach(WatchmanProgress.Stage.allCases, id: \.self) { stage in
                Capsule()
                    .fill(color(stage))
                    .frame(width: IconSize.tile * 0.6, height: Spacing.small)
            }
        }
        .accessibilityElement()
        .accessibilityLabel(WatchmanSessionCopy.stageName(item.stage))
    }

    private func color(_ stage: WatchmanProgress.Stage) -> Color {
        let all = WatchmanProgress.Stage.allCases
        guard let current = item.stage, let at = all.firstIndex(of: current), let index = all.firstIndex(of: stage)
        else { return Fill.rest }
        if index < at || current == .merged { return Tone.success }
        if index > at { return Fill.rest }
        if item.blocked || (current == .review && item.rounds.last?.sentBack == true) { return Tone.error }
        return Tone.status("purple")
    }
}
