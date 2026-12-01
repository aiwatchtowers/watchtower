import Foundation
import GRDB
import Observation
import WatchtowerCore
import WatchtowerInterface

/// One open Inbox Tune panel (Inbox redesign spec §4, the `TuningChat`
/// shape): the engine of the shown conversation (from the app-wide
/// `EmbeddedChatCenter`, so a turn keeps streaming after the panel goes),
/// the recent Tune conversations, the empty state's figures and the shown
/// conversation's proposals — its `agent_actions` rows. Made when the panel
/// opens, `close()`d when it goes.
///
/// The panel decides nothing itself: Accept, Decline, Retry and Dismiss go
/// through the Inbox's own `ActionStripViewModel` (STRIP-03), the same feed
/// Needs approval uses. Writers of a proposal's status are this panel, the
/// Inbox card, the phone (both `inbox.act` through the tower) and the CLI
/// `watchtower actions`; Go's claim lets the first decision win, and a later
/// one gets "already" (no change) or the changed refusal on its card. Each
/// new Inbox feed (`feedRevision`) re-reads the cards, so a decision or a
/// delete made elsewhere shows here with no click.
///
/// A turn's end reaches every panel open on the engine through
/// `TuningTurnFanOut` (it titles the conversation and tells each one), and
/// before a turn every such panel decides AGENT-04's tool access again —
/// the catalog's kind of the current provider — as after a catalog read.
@MainActor
@Observable
final class InboxTuningChat: TuningTurnPanel {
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
    @ObservationIgnored private let feedRevision: (@MainActor () -> Int)?
    @ObservationIgnored private var closed = false
    /// Counts the reads started: a read that lands after a newer one began
    /// is dropped, so reads overlapping on feeds never go back in time.
    @ObservationIgnored private var reads = 0
    /// Test seam: awaited between a read and its result being taken, so a
    /// test can land a feed while a read is in flight.
    @ObservationIgnored var readLanded: (@MainActor () async -> Void)?
    @ObservationIgnored private var catalogObserver: NSObjectProtocol?

    init(
        folderID: Int64,
        conversation: InboxTuningChatSurface.Conversation,
        dbPool: DatabasePool,
        writes: ChatWrites,
        center: EmbeddedChatCenter,
        decideTools: @escaping @MainActor () -> Bool = { InboxTuningChatSurface.toolsAvailable(provider: nil) },
        feedRevision: (@MainActor () -> Int)? = nil,
        now: @escaping () -> Date = Date.init
    ) {
        self.folderID = folderID
        conversationID = conversation.id
        contextID = conversation.contextID
        self.dbPool = dbPool
        self.writes = writes
        self.center = center
        self.decideTools = decideTools
        self.feedRevision = feedRevision
        self.now = now
        let tools = decideTools()
        toolsAvailable = tools
        engine = center.engine(for: Self.spec(conversation, tools: tools, dbPool: dbPool, center: center))
        center.markShown(engine.spec.key)
        attach(engine)
        catalogObserver = NotificationCenter.default.addObserver(
            forName: AIModelCatalog.didLoadNotification, object: AIModelCatalog.shared, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.refreshToolAccess() }
        }
        watchFeed()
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
        reads += 1
        let read = reads
        do {
            let (rows, recent, figures) = try await dbPool.read { db in
                (try AgentActionQueries.fetchByConversation(db, conversationID: conversationID),
                 try InboxTuningChatSurface.recent(db),
                 try InboxTuningChatSurface.figures(db, now: now))
            }
            await readLanded?()
            guard read == reads else { return }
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

    // MARK: - TuningTurnPanel

    func isShowing(_ conversationID: Int64) -> Bool {
        !closed && conversationID == self.conversationID
    }

    /// Before each owner turn (through the fan-out) and after a catalog
    /// read: AGENT-04's tool access is decided again and, when it changed,
    /// the engine gets the rebuilt spec before the turn reads it.
    func refreshToolAccess() {
        guard !closed else { return }
        let tools = decideTools()
        guard tools != toolsAvailable else { return }
        toolsAvailable = tools
        engine = center.engine(for: currentSpec())
    }

    func turnFinished(conversationID: Int64) async {
        guard isShowing(conversationID) else { return }
        await refreshCards()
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
                  tools: toolsAvailable, dbPool: dbPool, center: center)
    }

    /// Before a turn, every panel open on the engine decides the tool access
    /// again — not only the one whose spec the engine holds, which may have
    /// closed meanwhile.
    private static func spec(
        _ conversation: InboxTuningChatSurface.Conversation,
        tools: Bool,
        dbPool: DatabasePool,
        center: EmbeddedChatCenter
    ) -> ChatSurfaceSpec {
        let key = EmbeddedChatKey(contextType: InboxTuningChatSurface.contextType, contextID: conversation.contextID,
                                  conversationID: conversation.id)
        let outcomes: @MainActor (Date?) -> String? = { floor in
            InboxTuningChatSurface.outcomesBlock(dbPool: dbPool, conversationID: conversation.id, after: floor)
        }
        let willSend: @MainActor () -> Void = { [weak center] in
            guard let engine = center?.loaded(key) else { return }
            TuningTurnFanOut.existing(for: engine)?.willSend()
        }
        return InboxTuningChatSurface.spec(contextID: conversation.contextID, conversationID: conversation.id,
                                           tools: tools, outcomes: outcomes, onWillSend: willSend)
    }

    private func attach(_ engine: EmbeddedChatEngine) {
        TuningTurnFanOut.of(engine, dbPool: dbPool, writes: writes, conversationID: conversationID).add(self)
    }

    /// Re-reads the cards on every new Inbox feed while open: a decision or
    /// a delete made on the phone, in Needs approval or by the CLI reaches
    /// the feed, and so this panel, with no click here. The next watch is
    /// armed before the read awaits, so a feed landing meanwhile starts its
    /// own read (the older one's result is then dropped).
    private func watchFeed() {
        guard let feedRevision, !closed else { return }
        withObservationTracking {
            _ = feedRevision()
        } onChange: { [weak self] in
            Task { @MainActor in
                guard let self, !self.closed else { return }
                self.watchFeed()
                await self.refreshCards()
            }
        }
    }
}
