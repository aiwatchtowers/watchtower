import Foundation
import GRDB
import Observation
import WatchtowerChatText
import WatchtowerCore
import WatchtowerInterface

/// One open Inbox Tune panel (Inbox redesign spec §4): the engine of the
/// shown conversation (from the app-wide `EmbeddedChatCenter`, so a turn
/// keeps streaming after the panel goes),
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
/// `InboxTuningTurnFanOut`, and before a turn every such panel decides
/// AGENT-04's tool access again — the catalog's kind of the current
/// provider — as after a catalog read.
///
/// Turns another process runs in the shown conversation (the phone's,
/// through the hub's composed `ai query` child) show with no new poll: each
/// `feedRevision` bump (the daemon's `inbox.watch` publishes other
/// processes' commits) re-reads the engine's rows (`refresh()`), probes the
/// conversation's turn lock (`ChatTurnLockProbe`) and reads the remember
/// marks those turns recorded. While the lock is held by a turn that is not
/// this Mac's, the newest reply says "Answering from your iPhone…" and no
/// Retry is offered; a slow backstop tick runs only then, for a child killed
/// without a commit (spec 2026-11-28, "The turn lock").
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
    /// Another process runs a turn in the shown conversation now: its turn
    /// lock is held while this engine runs none.
    private(set) var foreignTurn = false
    /// How often the backstop looks again while a foreign turn shows.
    static let backstopInterval: Duration = .seconds(15)

    @ObservationIgnored private let dbPool: DatabasePool
    @ObservationIgnored private let writes: ChatWrites
    @ObservationIgnored private let center: EmbeddedChatCenter
    @ObservationIgnored private let decideTools: @MainActor () -> Bool
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let feedRevision: (@MainActor () -> Int)?
    @ObservationIgnored private let remember: RememberCenter?
    @ObservationIgnored private let lockHeld: @MainActor (Int64) -> Bool
    @ObservationIgnored private let backstopWait: @MainActor () async -> Void
    /// The backstop's loop while a foreign turn shows; nil otherwise.
    @ObservationIgnored private var backstop: Task<Void, Never>?
    /// The `remember:` messages with a mark each conversation showed.
    @ObservationIgnored private var marksSeen: [Int64: Set<Int64>] = [:]
    /// Test-only reading: the backstop loop runs.
    var backstopRunning: Bool { backstop != nil }
    @ObservationIgnored private var closed = false
    /// The read on its way (the `InboxFeedLoader.readUntilClean` shape):
    /// one at a time, so a read never lands over a newer one.
    @ObservationIgnored private var reading: Task<Void, Never>?
    /// Test-only reading (production reads it internally): a re-read was
    /// asked for while `reading` ran; it reads once more when done, however
    /// many asks came meanwhile.
    @ObservationIgnored private(set) var rereadPending = false
    /// Test-only reading: the reads that published (cards or the error).
    @ObservationIgnored private(set) var readsDone = 0
    /// Test-only: callers of `untilReadsDone`, each resumed once that many
    /// reads published, or at `close()`.
    @ObservationIgnored private var readCountWaiters: [(count: Int, resume: CheckedContinuation<Void, Never>)] = []
    /// The reads started; an awaited ask waits for the one after it.
    @ObservationIgnored private var readsStarted = 0
    /// Awaited asks: each resumes once a read at or after its own publishes.
    @ObservationIgnored private var waiters: [(read: Int, resume: CheckedContinuation<Void, Never>)] = []
    /// Test-only reading: the awaited asks not released yet.
    var waitingAsks: Int { waiters.count }
    /// Failures in a row whose error was held back for a newer read, and the
    /// conversation they were for: the `maxDeferredFailures`-th publishes it.
    @ObservationIgnored private var deferredFailures: (conversationID: Int64, count: Int)?
    /// After this many failed reads in a row for one conversation, the error
    /// is published even with a newer read pending: a database that keeps
    /// failing under a steady stream of feeds still releases the asks.
    static let maxDeferredFailures = 3
    /// Test-only hook: awaited between a read and its result being taken, so
    /// a test can land a feed (or fail the read) while a read is in flight.
    /// Production never sets it.
    @ObservationIgnored var readLanded: (@MainActor () async throws -> Void)?
    @ObservationIgnored private var catalogObserver: NSObjectProtocol?

    init(
        folderID: Int64,
        conversation: InboxTuningChatSurface.Conversation,
        dbPool: DatabasePool,
        writes: ChatWrites,
        center: EmbeddedChatCenter,
        decideTools: @escaping @MainActor () -> Bool = { InboxTuningChatSurface.toolsAvailable(provider: nil) },
        feedRevision: (@MainActor () -> Int)? = nil,
        remember: RememberCenter? = nil,
        lockHeld: (@MainActor (Int64) -> Bool)? = nil,
        backstopWait: @escaping @MainActor () async -> Void = { try? await Task.sleep(for: backstopInterval) },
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
        self.remember = remember
        self.lockHeld = lockHeld ?? Self.probe(dbPath: dbPool.path)
        self.backstopWait = backstopWait
        self.now = now
        let tools = decideTools()
        toolsAvailable = tools
        engine = center.engine(for: Self.spec(conversation, tools: tools, center: center))
        // The holder the shared engine saw last (another panel's look): a
        // send starting behind the phone's turn keeps it.
        foreignTurn = engine.turnHeldElsewhere
        center.markShown(engine.spec.key)
        attach(engine)
        catalogObserver = NotificationCenter.default.addObserver(
            forName: AIModelCatalog.didLoadNotification, object: AIModelCatalog.shared, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.refreshToolAccess() }
        }
        watchFeed()
        // A phone turn may already run when the panel opens.
        followTurns()
    }

    // MARK: - Panel

    /// The panel went away: the engine stays in the center (a running turn
    /// finishes), only this view of it stops.
    func close() {
        guard !closed else { return }
        closed = true
        if let catalogObserver { NotificationCenter.default.removeObserver(catalogObserver) }
        catalogObserver = nil
        readLanded = nil
        // A waiter on reads that will no longer come is let go.
        let waiting = readCountWaiters
        readCountWaiters = []
        waiting.forEach { $0.resume.resume() }
        backstop?.cancel()
        backstop = nil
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
    /// Returns once a read that started after this ask has landed — never
    /// later, however many feeds keep the loop reading (`scheduleRefresh`).
    func refreshCards() async {
        let read = readsStarted + 1
        scheduleRefresh()
        guard readsDone < read else { return }
        await withCheckedContinuation { waiters.append((read, $0)) }
    }

    /// Asks for a read without waiting for it: one read at a time (the
    /// `InboxFeedLoader.readUntilClean` shape); an ask while one runs makes
    /// the loop read once more, however many asks came.
    func scheduleRefresh() {
        if reading != nil {
            rereadPending = true
            return
        }
        reading = Task { await readUntilClean() }
    }

    /// Test-only reading: callers of `untilReadsDone` still waiting.
    var readWaiterCount: Int { readCountWaiters.count }

    /// Test-only: returns once `count` reads have published (a panel's
    /// re-look after a turn ends reads its cards), or once the panel closed,
    /// with no clock.
    func untilReadsDone(_ count: Int) async {
        guard !closed, readsDone < count else { return }
        await withCheckedContinuation { readCountWaiters.append((count, $0)) }
    }

    /// Test-only reading: the read loop on its way, if any.
    var pendingRead: Task<Void, Never>? { reading }

    /// Reads until no ask is left. Only a read that published (cards, or the
    /// panel's error) counts and releases the asks waiting on it: a failure
    /// superseded by a newer ask publishes nothing, so its waiters stay for
    /// the read after it. The loop always ends on a read that published —
    /// an unpublished one always reads again.
    private func readUntilClean() async {
        repeat {
            rereadPending = false
            readsStarted += 1
            let read = readsStarted
            if await readOnce() {
                readsDone += 1
                let reached = readCountWaiters.filter { $0.count <= readsDone }
                readCountWaiters.removeAll { $0.count <= readsDone }
                reached.forEach { $0.resume.resume() }
                let ready = waiters.filter { $0.read <= read }
                waiters.removeAll { $0.read <= read }
                ready.forEach { $0.resume.resume() }
            } else {
                rereadPending = true
            }
        } while rereadPending
        reading = nil
    }

    /// One read; whether it published its cards or the panel's error.
    private func readOnce() async -> Bool {
        let conversationID = self.conversationID
        let now = self.now()
        do {
            let (rows, recent, figures) = try await dbPool.read { db in
                (try AgentActionQueries.fetchByConversation(db, conversationID: conversationID),
                 try InboxTuningChatSurface.recent(db),
                 try InboxTuningChatSurface.figures(db, now: now))
            }
            try await readLanded?()
            // A switch meanwhile: the rows read belong to another
            // conversation. Nothing is published; the loop reads again for
            // the one now shown.
            guard conversationID == self.conversationID else { return false }
            self.recent = recent
            self.figures = figures
            let ids = Set(rows.map(\.id))
            let vanished = (actions + gone).filter { !ids.contains($0.id) }
            gone = vanished.reduce(into: [AgentAction]()) { kept, row in
                if !kept.contains(where: { $0.id == row.id }) { kept.append(row) }
            }
            actions = rows
            loadError = nil
            deferredFailures = nil
            return true
        } catch {
            // The conversation changed: this failure is not the shown one's.
            guard conversationID == self.conversationID else { return false }
            // A newer read follows (asked for meanwhile): the error is held
            // back for it, never shown over the cards it brings — up to
            // `maxDeferredFailures` in a row, then shown anyway.
            if rereadPending {
                let count = (deferredFailures?.conversationID == conversationID ? deferredFailures?.count ?? 0 : 0) + 1
                if count < Self.maxDeferredFailures {
                    deferredFailures = (conversationID, count)
                    return false
                }
            }
            loadError = InboxTuningTexts.cardsReadFailed(error.localizedDescription)
            deferredFailures = nil
            return true
        }
    }

    // MARK: - Turns (InboxTuningTurnFanOut)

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

    /// A turn of this engine ended or never started: a send refused busy
    /// means another process's turn holds the conversation, so the lock is
    /// probed again at once, with no watch event needed.
    func turnFinished(conversationID: Int64) async {
        guard isShowing(conversationID) else { return }
        followTurns()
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
        // The held-back failures counted for the conversation shown before.
        deferredFailures = nil
        engine = center.engine(for: currentSpec())
        // The holder this conversation's engine saw last, never the one
        // seen in the conversation shown before (a starting send keeps it).
        foreignTurn = engine.turnHeldElsewhere
        center.markShown(engine.spec.key)
        attach(engine)
        followTurns()
    }

    private func currentSpec() -> ChatSurfaceSpec {
        Self.spec(InboxTuningChatSurface.Conversation(id: conversationID, contextID: contextID),
                  tools: toolsAvailable, center: center)
    }

    /// Before a turn, every panel open on the engine decides the tool access
    /// again — not only the one whose spec the engine holds, which may have
    /// closed meanwhile.
    private static func spec(
        _ conversation: InboxTuningChatSurface.Conversation,
        tools: Bool,
        center: EmbeddedChatCenter
    ) -> ChatSurfaceSpec {
        let key = EmbeddedChatKey(contextType: InboxTuningChatSurface.contextType, contextID: conversation.contextID,
                                  conversationID: conversation.id)
        let willSend: @MainActor () -> Void = { [weak center] in
            guard let engine = center?.loaded(key) else { return }
            InboxTuningTurnFanOut.existing(for: engine)?.willSend()
        }
        return InboxTuningChatSurface.spec(contextID: conversation.contextID, conversationID: conversation.id,
                                           tools: tools, onWillSend: willSend)
    }

    private func attach(_ engine: EmbeddedChatEngine) {
        InboxTuningTurnFanOut.of(engine, conversationID: conversationID).add(self)
    }

    // MARK: - Turns another process runs

    /// The production probe: the shown conversation's turn lock beside the
    /// database file. A probe that fails reads as free (logged): the panel
    /// then shows the stored rows as they are.
    private static func probe(dbPath: String) -> @MainActor (Int64) -> Bool {
        { conversationID in
            do {
                return try ChatTurnLockProbe.isHeld(dbPath: dbPath, conversationID: conversationID)
            } catch {
                NSLog("InboxTuningChat: probing the turn lock of %lld failed: %@", conversationID, "\(error)")
                return false
            }
        }
    }

    /// One look at the shown conversation as other processes left it: its
    /// rows (a turn can start and finish between two looks, so they are
    /// re-read whatever the lock says), whose turn holds the lock, the Retry
    /// that follows, and the remember marks its turns recorded.
    ///
    /// Whose turn: while this engine's own turn streams, the lock is its
    /// child's. While its send is starting (its child may be taking the
    /// lock), the holder seen before is kept. Otherwise — idle, or queued
    /// for a slot with no child yet — a held lock is this Mac's own only
    /// while the newest reply is the latest turn this engine ran itself
    /// (`ownReplyID`; its child may still hold the flock as it exits after a
    /// Stop), and any other holder is another process's turn.
    func followTurns() {
        guard !closed else { return }
        let held = lockHeld(conversationID)
        // Until the rows are read, a held lock blocks Retry.
        engine.setTurnHeldElsewhere(held && !engine.isStreaming)
        engine.refresh()
        let newest = engine.messages.last { $0.message.isAssistant }?.id
        if engine.isStreaming || !held {
            foreignTurn = false
        } else if !engine.isStarting {
            // Idle, or queued for a slot (no child yet): a held lock with a
            // newest reply that is not this engine's is another process's.
            foreignTurn = newest == nil || newest != engine.ownReplyID
        }
        // (Starting with the lock held: it may be this send's own child or
        // the turn seen before, so what was seen is kept.)
        engine.setTurnHeldElsewhere(foreignTurn)
        engine.retryFromNewestReply()
        followRememberMarks()
        armBackstop()
    }

    /// The remember marks of the shown chat's `remember:` messages. The
    /// first look at a conversation reads them back; on a later look, a
    /// message that got its mark since is new, and an addition among them
    /// tells an open Settings to reload. What each conversation showed is
    /// kept across switches.
    private func followRememberMarks() {
        guard let remember else { return }
        let remembers = engine.messages.filter { item in
            item.message.isUser && RememberCommand.parse(ChatOwnerText.displayParts(item.message.text).body) != nil
        }
        let ids = remembers.map { $0.id }
        let seen = marksSeen[conversationID]
        remember.loadOutcomes(messageIDs: ids, announcing: seen.map { Set(ids).subtracting($0) } ?? [])
        marksSeen[conversationID, default: []].formUnion(ids.filter { remember.mark(for: $0) != nil })
    }

    /// While a foreign turn shows, looks again every `backstopInterval`: a
    /// child killed with `kill -9` commits nothing, so no watch event comes.
    /// Stops once the turn is gone or the panel closed.
    private func armBackstop() {
        guard foreignTurn, backstop == nil else { return }
        let wait = backstopWait
        backstop = Task { [weak self] in
            while !Task.isCancelled {
                await wait()
                guard let self, !Task.isCancelled, !self.closed else { return }
                self.followTurns()
                guard self.foreignTurn else { break }
            }
            self?.backstop = nil
        }
    }

    /// Re-reads the cards on every new Inbox feed while open: a decision or
    /// a delete made on the phone, in Needs approval or by the CLI reaches
    /// the feed, and so this panel, with no click here. The next watch is
    /// armed before the read awaits, so a feed landing meanwhile asks for one
    /// more read without waiting for it (`scheduleRefresh` coalesces them).
    private func watchFeed() {
        guard let feedRevision, !closed else { return }
        withObservationTracking {
            _ = feedRevision()
        } onChange: { [weak self] in
            Task { @MainActor in
                guard let self, !self.closed else { return }
                self.watchFeed()
                self.scheduleRefresh()
                self.followTurns()
            }
        }
    }
}
