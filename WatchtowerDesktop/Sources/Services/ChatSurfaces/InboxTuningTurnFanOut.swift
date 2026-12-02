import Foundation
import GRDB
import os
import WatchtowerCore

private let inboxTuningFanOutLog = Logger(subsystem: Constants.bundleID, category: "inbox-tuning-chat")

/// One per Inbox Tune engine: titles the conversation after each turn —
/// whether or not a panel is still open — then tells every live panel on it.
/// Two panels may share a conversation's engine (it lives in the center), so
/// neither sets the engine's one `onTurnFinished` for itself.
@MainActor
final class InboxTuningTurnFanOut {
    private static let byEngine = NSMapTable<EmbeddedChatEngine, InboxTuningTurnFanOut>.weakToStrongObjects()

    private let dbPool: DatabasePool
    private let writes: ChatWrites
    private let conversationID: Int64
    private var panels: [WeakPanel] = []

    private struct WeakPanel {
        weak var chat: InboxTuningChat?
    }

    private init(dbPool: DatabasePool, writes: ChatWrites, conversationID: Int64) {
        self.dbPool = dbPool
        self.writes = writes
        self.conversationID = conversationID
    }

    static func of(
        _ engine: EmbeddedChatEngine, dbPool: DatabasePool, writes: ChatWrites, conversationID: Int64
    ) -> InboxTuningTurnFanOut {
        if let existing = byEngine.object(forKey: engine) { return existing }
        let fanOut = InboxTuningTurnFanOut(dbPool: dbPool, writes: writes, conversationID: conversationID)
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
        let conversationID = self.conversationID
        do {
            try await InboxTuningChatSurface.setTitleIfEmpty(dbPool: dbPool, writes: writes,
                                                             conversationID: conversationID)
        } catch {
            // Cosmetic: the chat stays untitled until a later turn titles it.
            inboxTuningFanOutLog.error(
                "titling Tune conversation \(conversationID): \(error.localizedDescription, privacy: .private)")
        }
        for panel in panels {
            await panel.chat?.turnFinished(conversationID: conversationID)
        }
    }
}
