import Foundation
import GRDB
import Observation
import os
import WatchtowerCore
import WatchtowerInterface

private let inboxTuningLog = Logger(subsystem: Constants.bundleID, category: "inbox-tuning-chat")

/// One open Inbox Tune panel (Inbox redesign spec §4, the `TuningChat`
/// shape): the engine of the shown conversation (from the app-wide
/// `EmbeddedChatCenter`, so a turn keeps streaming after the panel goes),
/// the recent Tune conversations, the empty state's figures and the shown
/// conversation's proposals — its `agent_actions` rows. Made when the panel
/// opens, `close()`d when it goes.
///
/// The panel decides nothing itself: Accept, Decline and Dismiss go
/// through the Inbox's own `ActionStripViewModel` (STRIP-03), the same feed
/// Needs approval uses. Writers of a proposal's status are this panel, the
/// Inbox card, the phone (both `inbox.act` through the tower) and the CLI
/// `watchtower actions`; Go's claim lets the first decision win, and a later
/// one gets "already" (no change) or the changed refusal on its card.
///
/// AGENT-04: the tool access is `decideTools()` — the catalog's kind of the
/// current provider — read again before each owner turn and whenever the
/// catalog finishes a read; a change rebuilds the spec before the turn.
@MainActor
@Observable
final class InboxTuningChat {
    /// The folder open when the panel opened: a new conversation's context.
    let folderID: Int64
    private(set) var engine: EmbeddedChatEngine
    private(set) var conversationID: Int64
    /// The shown conversation's folder (its `context_id`).
    private(set) var contextID: String
    private(set) var toolsAvailable: Bool
    /// The newest Tune conversations (`InboxTuningChatSurface.recent`).
    private(set) var recent: [ChatConversation] = []
    /// The shown conversation's proposals, oldest first.
    private(set) var actions: [AgentAction] = []
    /// Proposals this panel drew that are no longer in the table (deleted
    /// before the owner decided): drawn as gone, never dropped silently.
    private(set) var gone: [AgentAction] = []
    /// The empty state's figures; nil until read.
    private(set) var figures: InboxTuningTexts.Figures?
    /// Why the last read failed; nil after one that worked.
    private(set) var loadError: String?

    @ObservationIgnored private let dbPool: DatabasePool
    @ObservationIgnored private let writes: ChatWrites
    @ObservationIgnored private let center: EmbeddedChatCenter
    @ObservationIgnored private let decideTools: @MainActor () -> Bool
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private var closed = false
    @ObservationIgnored private var catalogObserver: NSObjectProtocol?
    /// The spec's `willSend` reaches the panel through this, never holding it.
    @ObservationIgnored private let willSend = WeakChat()

    init(
        folderID: Int64,
        conversation: InboxTuningChatSurface.Conversation,
        dbPool: DatabasePool,
        writes: ChatWrites,
        center: EmbeddedChatCenter,
        decideTools: @escaping @MainActor () -> Bool = { InboxTuningChatSurface.toolsAvailable(provider: nil) },
        now: @escaping () -> Date = Date.init
    ) {
        self.folderID = folderID
        conversationID = conversation.id
        contextID = conversation.contextID
        self.dbPool = dbPool
        self.writes = writes
        self.center = center
        self.decideTools = decideTools
        self.now = now
        let tools = decideTools()
        toolsAvailable = tools
        engine = center.engine(for: Self.spec(conversation, tools: tools, willSend: willSend))
        willSend.chat = self
        center.markShown(engine.spec.key)
        attach(engine)
        catalogObserver = NotificationCenter.default.addObserver(
            forName: AIModelCatalog.didLoadNotification, object: AIModelCatalog.shared, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.refreshToolAccess() }
        }
    }

    // MARK: - Panel

    /// The panel went away: the engine stays in the center (a running turn
    /// finishes), only this view of it stops.
    func close() {
        guard !closed else { return }
        closed = true
        if let catalogObserver { NotificationCenter.default.removeObserver(catalogObserver) }
        catalogObserver = nil
        center.markHidden(engine.spec.key)
    }

    /// Shows another Tune conversation (the recent list).
    func switchTo(_ id: Int64) {
        guard !closed, id != conversationID else { return }
        let context = recent.first { $0.id == id }?.contextID ?? String(folderID)
        show(InboxTuningChatSurface.Conversation(id: id, contextID: context))
        Task { await refreshCards() }
    }

    /// **New**: another conversation, started in the panel's folder.
    func startNew() async {
        do {
            let id = try await InboxTuningChatSurface.newConversation(writes: writes, folderID: folderID)
            guard !closed else { return }
            show(InboxTuningChatSurface.Conversation(id: id, contextID: String(folderID)))
            await refreshCards()
        } catch {
            loadError = InboxTuningTexts.newChatFailed(error.localizedDescription)
        }
    }

    /// A starter: sent at once, or put in the composer when it needs the
    /// owner's text.
    func send(starter: ChatStarterPrompt) {
        if starter.sendsImmediately {
            engine.send(starter.text)
        } else {
            engine.draft = starter.text
        }
    }

    // MARK: - Cards

    /// The shown conversation's proposals grouped by the turn that filed them.
    var byTurn: [String: [AgentAction]] { Dictionary(grouping: actions, by: \.turnID) }

    /// Re-reads the recent list, the figures and the shown conversation's
    /// proposals; a proposal drawn before and missing now is kept as gone.
    func refreshCards() async {
        let conversationID = self.conversationID
        let now = self.now()
        do {
            let (rows, recent, figures) = try await dbPool.read { db in
                (try AgentActionQueries.fetchByConversation(db, conversationID: conversationID),
                 try InboxTuningChatSurface.recent(db),
                 try InboxTuningChatSurface.figures(db, now: now))
            }
            self.recent = recent
            self.figures = figures
            // A switch meanwhile: the rows read belong to another conversation.
            if conversationID == self.conversationID {
                let ids = Set(rows.map(\.id))
                let vanished = (actions + gone).filter { !ids.contains($0.id) }
                gone = vanished.reduce(into: [AgentAction]()) { kept, row in
                    if !kept.contains(where: { $0.id == row.id }) { kept.append(row) }
                }
                actions = rows
            }
            loadError = nil
        } catch {
            loadError = InboxTuningTexts.cardsReadFailed(error.localizedDescription)
        }
    }

    // MARK: - Tool access

    /// Before each owner turn (the spec's `willSend`) and after a catalog
    /// read: AGENT-04's tool access is decided again and, when it changed,
    /// the engine gets the rebuilt spec before the turn reads it.
    func refreshToolAccess() {
        guard !closed else { return }
        let tools = decideTools()
        guard tools != toolsAvailable else { return }
        toolsAvailable = tools
        engine = center.engine(for: currentSpec())
    }

    // MARK: - Private

    private func show(_ conversation: InboxTuningChatSurface.Conversation) {
        center.markHidden(engine.spec.key)
        conversationID = conversation.id
        contextID = conversation.contextID
        actions = []
        gone = []
        loadError = nil
        engine = center.engine(for: currentSpec())
        center.markShown(engine.spec.key)
        attach(engine)
    }

    private func currentSpec() -> ChatSurfaceSpec {
        Self.spec(InboxTuningChatSurface.Conversation(id: conversationID, contextID: contextID),
                  tools: toolsAvailable, willSend: willSend)
    }

    private static func spec(
        _ conversation: InboxTuningChatSurface.Conversation, tools: Bool, willSend: WeakChat
    ) -> ChatSurfaceSpec {
        InboxTuningChatSurface.spec(contextID: conversation.contextID, conversationID: conversation.id,
                                    tools: tools) { willSend.chat?.refreshToolAccess() }
    }

    @MainActor
    private final class WeakChat {
        weak var chat: InboxTuningChat?
    }

    /// A turn's end titles its conversation (whether or not a panel is
    /// still open) and, while this panel shows it, re-reads the cards.
    private func attach(_ engine: EmbeddedChatEngine) {
        let dbPool = self.dbPool
        let writes = self.writes
        let conversationID = self.conversationID
        engine.onTurnFinished = { [weak self] _ in
            Task { @MainActor in
                do {
                    try await TuningChatSurface.setTitleIfEmpty(dbPool: dbPool, writes: writes,
                                                                conversationID: conversationID)
                } catch {
                    // Cosmetic: the chat stays untitled until a later turn titles it.
                    inboxTuningLog.error(
                        "titling Tune conversation \(conversationID): \(error.localizedDescription, privacy: .private)")
                }
                guard let self, !self.closed, self.conversationID == conversationID else { return }
                await self.refreshCards()
            }
        }
    }
}
