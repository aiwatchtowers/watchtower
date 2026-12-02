import Foundation
import WatchtowerCore

/// One per Inbox Tune engine: tells every live panel on it that a turn
/// ended (a sent `remember:`'s mark is read at `started` by the factory's
/// hook, `EmbeddedChatEngineFactory.ownerMessageHandler`). Two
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

    static func of(_ engine: EmbeddedChatEngine, conversationID: Int64) -> InboxTuningTurnFanOut {
        if let existing = byEngine.object(forKey: engine) { return existing }
        let fanOut = InboxTuningTurnFanOut(conversationID: conversationID)
        byEngine.setObject(fanOut, forKey: engine)
        engine.onTurnFinished = { _ in Task { await fanOut.turnFinished() } }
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
