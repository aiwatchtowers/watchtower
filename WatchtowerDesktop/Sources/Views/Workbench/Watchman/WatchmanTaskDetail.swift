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
            // How the last press ended was read; the block under it may have changed place meanwhile.
            .onDisappear { actions.blocks?.dismissNotice(task: targetID) }
        if let item = model.task(targetID) {
            let index = model.tasks.firstIndex { $0.targetID == targetID }
            let stage = WatchmanPanelPlan.stage(item)
            let isHeld = stage == .needsYou || stage == .waiting
            WatchmanPanelHeader(
                title: index.map {
                    WatchmanSessionCopy.taskTitle(index: $0 + 1, total: model.tasks.count, session: item.sessionID)
                } ?? WatchmanSessionCopy.goal,
                link: item.sessionID > 0 ? WatchmanSessionCopy.open : nil
            ) { actions.openSession(item.sessionID) }
            WatchmanDetailText(text: item.title, emphasized: true)
            HStack(spacing: Spacing.regular) {
                if isHeld {
                    Chip(text: WatchmanSessionCopy.stageLabel(stage), color: WatchmanMarks.stage(stage).1)
                } else {
                    WatchmanStageBar(item: item)
                    Text(WatchmanSessionCopy.taskMeta(item))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
            .padding(.horizontal, Spacing.regular)
            if !isHeld, let note = WatchmanPanelPlan.stuckNote(item, now: model.now, calendar: model.calendar) {
                WatchmanDetailText(text: note)
            }
            if let desk = actions.blocks { hold(item, isHeld: isHeld, desk: desk) }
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
                WatchmanPanelHeader(title: WatchmanSessionCopy.changes, link: WatchmanSessionCopy.diff) {
                    actions.openChanges(item.sessionID)
                }
            }
        } else if targetID == model.panel?.targetID, let desk = actions.blocks {
            // The goal's own row, held no more.
            WatchmanPanelHeader(title: WatchmanSessionCopy.goal)
            WatchmanDetailText(text: model.panel?.goal ?? "", emphasized: true)
            notice(desk, isHeld: false, title: model.panel?.goal ?? "")
        }
    }

    /// What holds the task, and how the last press on it ended.
    @ViewBuilder private func hold(_ item: WatchmanProgress.Item, isHeld: Bool, desk: WatchmanBlockDesk) -> some View {
        if isHeld {
            WatchmanBlockCard(
                card: .init(block: item.block ?? .unread, target: targetID), desk: desk,
                links: .init(answer: actions.openAsk, decide: actions.openItem, startAgain: { await actions.startAgain(targetID, item.title) },
                             reread: {
                                 await actions.rereadJournal()
                                 return await model.rereadProgress()
                             }),
                calendar: model.calendar, now: model.now, showsDetails: item.block == nil)
                .id(targetID)
                .padding(.horizontal, Spacing.regular)
                .padding(.top, Spacing.regular)
        }
        notice(desk, isHeld: isHeld, title: item.title)
    }

    @ViewBuilder private func notice(_ desk: WatchmanBlockDesk, isHeld: Bool, title: String) -> some View {
        if let notice = desk.notice(task: targetID, isHeld: isHeld) {
            WatchmanBlockNotice(
                notice: notice,
                startAgain: notice.start.map { card in
                    { Task { await desk.startAgain(card) { await actions.startAgain(targetID, title) } } }
                },
                isStarting: notice.start.map(desk.isRunning) ?? false)
                .padding(.horizontal, Spacing.regular)
                .padding(.top, Spacing.regular)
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
        if item.blocked, item.block?.needsOwner == false { return Tone.warning }
        if item.blocked || (current == .review && item.rounds.last?.sentBack == true) { return Tone.error }
        return Tone.status("purple")
    }
}
