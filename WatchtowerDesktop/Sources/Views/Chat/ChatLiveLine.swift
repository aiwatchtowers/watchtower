import SwiftUI
import WatchtowerCore

/// The line over the main chat's composer (spec 2026-12-19-chat-finish §6): while an answer runs, its current action,
/// its working helpers and its time; after it, how many helpers it used. Workchat's own line and list, read from the
/// chat's feed. Absent with nothing to say, so the composer stands as before.
struct ChatLiveLine: View {
    let chatVM: ChatViewModel
    /// A fixed clock for the visual fixtures and the tests.
    var referenceDate: Date?

    var body: some View {
        let messages = chatVM.liveMessages
        let running = chatVM.conversation.isTurnRunning
        let finished = ChatLiveWork.finishedHelpers(messages)
        if running || !finished.isEmpty {
            // The feed is pushed, not polled: what is here is current, so the snapshot is as of each tick.
            TimelineView(.periodic(from: .now, by: 1)) { context in
                let now = referenceDate ?? context.date
                LiveWorkLine(
                    snapshot: ChatLiveWork.snapshot(messages: messages, running: running, now: now),
                    error: nil,
                    loaded: true,
                    working: running,
                    stateAt: nil,
                    done: finished.map(ChatLiveWork.reference),
                    finished: ChatLiveWork.finished(finished),
                    paneKey: chatVM.livePaneKey,
                    memory: chatVM.livePanes,
                    onRetry: {},
                    onOpenAgent: { agent in ChatLiveWork.helperID(agent).map(chatVM.openHelper) },
                    referenceDate: now
                )
            }
        }
    }
}
