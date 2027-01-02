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
        engine.onTurnFinished = { [weak fanOut] _ in fanOut?.notify() }
        engine.onWaitingWhileIdle = { [weak fanOut] in fanOut?.look() }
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

    /// A message waits on the idle engine: the panel that saw the lock held may be closed, so each open one looks
    /// (and sends it, or arms its own backstop).
    private func look() {
        for panel in panels {
            guard let chat = panel.chat, chat.isShowing(conversationID) else { continue }
            chat.followTurns()
        }
    }

    func add(_ chat: InboxTuningChat) {
        panels.removeAll { $0.chat == nil || $0.chat === chat }
        panels.append(WeakPanel(chat: chat))
    }

    /// Test-only reading: the notices sent so far, and the latest one's
    /// task (a turn's end or a start that never came, told to each panel).
    private(set) var noticesSent = 0
    private(set) var lastNotice: Task<Void, Never>?

    private func notify() {
        noticesSent += 1
        lastNotice = Task { await turnFinished() }
    }

    private func turnFinished() async {
        for panel in panels {
            await panel.chat?.turnFinished(conversationID: conversationID)
        }
    }
}
