import Foundation
import WatchtowerCore

/// One per Inbox Tune engine: tells every live panel on it that a turn
/// ended, and shows a sent `remember:`'s mark once the turn started. Two
/// panels may share a conversation's engine (it lives in the center), so
/// neither sets the engine's one `onTurnFinished` for itself.
///
/// The conversation's title and the `remember:` line are the composed
/// `ai query --compose inbox_tuning` child's writes (spec 2026-11-28, "Who
/// writes which rows"): the line and its outcome before its `started`, the
/// title in its `complete` end transaction. The Mac only reads them.
@MainActor
final class InboxTuningTurnFanOut {
    private static let byEngine = NSMapTable<EmbeddedChatEngine, InboxTuningTurnFanOut>.weakToStrongObjects()

    private let conversationID: Int64
    private var panels: [WeakPanel] = []

    private struct WeakPanel {
        weak var chat: InboxTuningChat?
    }

    private init(conversationID: Int64) {
        self.conversationID = conversationID
    }

    /// `remember`: the app's remember marks. The owner row's id is known at
    /// `started`, and the child recorded the outcome before it, so a Mac
    /// send shows its mark (Undo for an added line) at once.
    static func of(
        _ engine: EmbeddedChatEngine, conversationID: Int64, remember: RememberCenter?
    ) -> InboxTuningTurnFanOut {
        if let existing = byEngine.object(forKey: engine) { return existing }
        let fanOut = InboxTuningTurnFanOut(conversationID: conversationID)
        byEngine.setObject(fanOut, forKey: engine)
        engine.onTurnFinished = { _ in Task { await fanOut.turnFinished() } }
        engine.onOwnerMessageStored = { [weak remember] _, _, messageID in
            remember?.loadOutcomes(messageIDs: [messageID])
        }
        return fanOut
    }

    static func existing(for engine: EmbeddedChatEngine) -> InboxTuningTurnFanOut? {
        byEngine.object(forKey: engine)
    }

    /// A turn is about to start: each panel open on this conversation
    /// decides the tool access again (the first change rebuilds the spec).
    func willSend() {
        for panel in panels {
            guard let chat = panel.chat, chat.isShowing(conversationID) else { continue }
            chat.refreshToolAccess()
        }
    }

    func add(_ chat: InboxTuningChat) {
        panels.removeAll { $0.chat == nil || $0.chat === chat }
        panels.append(WeakPanel(chat: chat))
    }

    private func turnFinished() async {
        for panel in panels {
            await panel.chat?.turnFinished(conversationID: conversationID)
        }
    }
}
