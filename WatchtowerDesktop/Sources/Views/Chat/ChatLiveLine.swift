import ChatWire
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
            // The feed is pushed, not polled: a change of it runs `body` again, so a tick only moves the clock and looks
            // at the browser's panel; the messages, merged anew by each read, are the ones read above.
            TimelineView(.periodic(from: .now, by: 1)) { context in
                let now = referenceDate ?? context.date
                LiveWorkLine(
                    snapshot: snapshot(of: messages, running: running, at: now),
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

    /// The running answer's work in `messages` with this chat's browser in it; nil when no answer runs.
    func snapshot(of messages: [ChatFeed.Message], running: Bool, at now: Date) -> LiveWorkSnapshot? {
        let browser = Self.browser(in: chatVM.browserPanels, conversationID: chatVM.conversationID, messages: messages, running: running)
        return ChatLiveWork.snapshot(messages: messages, running: running, browser: browser, now: now)
    }

    /// What this chat's browser does, read from its panel; nil unless the agent works there now (spec §9). It reads the
    /// panel's model and nothing else: no browser is made, no panel opened. The model is observed, and the line ticks.
    static func browser(
        in center: BrowserPanelCenter,
        conversationID: Int64?,
        messages: [ChatFeed.Message],
        running: Bool
    ) -> ChatBrowserActivity? {
        guard let conversationID,
              let verb = ChatLiveWork.browserVerb(messages: messages, running: running),
              let panel = center.existingModel(for: .chat(conversationID)) else { return nil }
        var showsPage = false
        if case .page = panel.state { showsPage = true }
        return ChatBrowserActivity.make(address: panel.address, showsPage: showsPage, agentAtWheel: panel.status == .agent,
                                        verb: verb)
    }
}
