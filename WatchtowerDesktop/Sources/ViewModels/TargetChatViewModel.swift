import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

// MARK: - Action card

struct TargetActionCard: Identifiable, Equatable {
    let id = UUID()
    let messageID: UUID
    let action: ProposedAction
    var state: State
    /// The Intent an `update_intent` proposed in a brainstorm was written
    /// from: Approve writes only over it (C18). nil writes over any.
    var expectedIntent: String?

    enum State: Equatable {
        case pending
        case applied(String)
        case rejected
        case failed(String)
    }
}

extension Array where Element == TargetActionCard {
    /// One-line composition summary for the collapsed batch block, grouped by
    /// action kind in first-appearance order: "9× check off · 21× edit".
    var batchBreakdown: String {
        var order: [TargetActionKind] = []
        var counts: [TargetActionKind: Int] = [:]
        for card in self {
            if counts[card.action.type] == nil { order.append(card.action.type) }
            counts[card.action.type, default: 0] += 1
        }
        return order.map { "\(counts[$0] ?? 0)× \($0.batchLabel)" }.joined(separator: " · ")
    }

    /// "1 pending · 2 applied · 1 failed" once any card is decided; nil while
    /// the whole batch is still pending (a fresh batch's default state).
    var batchStateSummary: String? {
        var pending = 0, applied = 0, failed = 0, rejected = 0
        for card in self {
            switch card.state {
            case .pending: pending += 1
            case .applied: applied += 1
            case .failed: failed += 1
            case .rejected: rejected += 1
            }
        }
        guard pending != count else { return nil }
        var parts: [String] = []
        if pending > 0 { parts.append("\(pending) pending") }
        if applied > 0 { parts.append("\(applied) applied") }
        if failed > 0 { parts.append("\(failed) failed") }
        if rejected > 0 { parts.append("\(rejected) rejected") }
        return parts.joined(separator: " · ")
    }
}

extension TargetActionKind {
    /// Short noun for the batch breakdown line.
    var batchLabel: String {
        switch self {
        case .updateStatus: "status change"
        case .updateNotes: "note"
        case .updateProgress: "progress update"
        case .addSubItem: "new checkpoint"
        case .createChildTarget: "new sub-task"
        case .linkTarget: "link"
        case .toggleSubItem: "check off"
        case .editSubItem: "edit"
        case .deleteSubItem: "deletion"
        case .setSubItemDue: "item due date"
        case .updateDueDate: "due date"
        case .updatePriority: "priority"
        case .updateBallOn: "ball-on"
        case .updateTitle: "rename"
        case .updateIntent: "context update"
        case .addLabel: "new label"
        case .removeLabel: "label removal"
        }
    }
}

// MARK: - ViewModel

/// The target's assistant chat for ONE tab (`chat_conversations.context_type
/// = "target"`), on the shared embedded chat component: the engine streams,
/// persists and queues; this controller keeps what is specific to a task —
/// the `watchtower-action` proposal cards, Approve / Approve all / Reject,
/// execute-mode auto-apply (TGT-BRIEF-01..03), the tree-scoped address check
/// and the registry proposals (`AgentActionFeed`). An action surface
/// (AGENT-04): `.actions("target")` while the provider reaches the MCP server.
@MainActor
@Observable
final class TargetChatViewModel {
    var actionCards: [TargetActionCard] = []
    /// The latest turn's failure, or a deleted task. Cleared by the host; a
    /// brief's own outcome is its `BriefTurn`.
    var errorMessage: String?

    /// The task was deleted (elsewhere — the CLI, the agent, another window)
    /// after this chat loaded it. Terminal, as in the CustomTrack/TargetWatches
    /// VMs: no new turn is sent, and every decision fails at the executor,
    /// which re-checks the row instead of trusting `target`'s snapshot.
    private(set) var targetGone = false

    /// Stable identity: the target is always persisted by the time this VM
    /// exists.
    var targetID: Int { target.id }

    /// The tab's chat: rows, live reply, composer draft, queue.
    let engine: EmbeddedChatEngine

    private var target: Target
    private let viewModel: TargetsViewModel
    /// The center that handed out `engine`, held for the hold below.
    private weak var center: EmbeddedChatCenter?
    private let dbManager: DatabaseManager
    // Cancelled by stop() (main actor) — the container calls it on tab close
    // and on container eviction; there is no deinit touching this.
    private var observationTask: Task<Void, Never>?

    /// Called after the chat did something that counts as activity on the target:
    /// an applied action or a finished turn. The host screen uses it to re-read the
    /// target row (a daemon-written next step included) and re-derive its
    /// next-step staleness badge. Never fires an AI call by itself; nil by default.
    var onTargetActivity: (() -> Void)?

    /// Called with the text of a user turn the moment it is sent. The tab
    /// container uses it to auto-title a brand-new tab from its first message.
    /// Only real user turns fire it — action follow-ups and system notices do
    /// not. Never fires an AI call by itself; nil by default.
    var onUserMessage: ((String) -> Void)?
    @ObservationIgnored private var briefTurn: BriefTurn?

    /// Cards whose write is under way (an Approve, Approve all, or an
    /// execute-mode auto-apply waiting for the database, board #670): still
    /// `.pending`, but their Approve and Reject do nothing and are disabled.
    private(set) var applyingCardIDs: Set<UUID> = []

    /// The chat's brainstorm mark, as last read or written. A mark that cannot
    /// be read counts as open: then every change waits for the owner.
    private(set) var brainstorm: BrainstormState = .none
    /// Why End Brainstorm did not end it; shown under its line.
    private(set) var brainstormError: String?
    private(set) var isEndingBrainstorm = false
    /// Writes of the mark under way.
    private var brainstormWrites = 0
    @ObservationIgnored private let writes: ChatWrites
    @ObservationIgnored private var turnStart = TurnStart()

    /// This target's text was accepted in a brainstorm, and no message the
    /// owner sent since has gone out: until then the assistant only proposes
    /// and every follow-up tells it to wait. In memory only, as the cards are.
    @ObservationIgnored private var waitsForOwner = false
    /// The newest owner message sent before that text was accepted: one still
    /// waiting in the queue then does not end the wait when it goes.
    @ObservationIgnored private var lastMessageBeforeText = 0
    /// The turn being started ended that wait; one that never went out did not.
    @ObservationIgnored private var turnEndedWait = false
    /// The mark is being written on this chat, which had none: a message the
    /// owner sends meanwhile is an ordinary one.
    @ObservationIgnored private var isOpeningBrainstorm = false

    /// What a turn's prompt was built on. Kept until its reply is read, so a
    /// target reloaded meanwhile, or a brainstorm ended meanwhile, changes
    /// nothing for that reply.
    private struct TurnStart {
        var brainstorm = false
        /// By target id: this target and those of its tree the prompt lists.
        var intents: [Int: String] = [:]
    }

    /// Cards still awaiting a decision — drives the "Approve all" affordance.
    var pendingActionCount: Int {
        actionCards.filter { $0.state == .pending }.count
    }

    /// Proposal cards for this tab — the target chat is an action surface
    /// alongside its block grammar (AGENT-04).
    let actionFeed: AgentActionFeed

    /// Provider kind is chosen app-wide for Discuss chats; the VM passes
    /// `model: nil` and the CLI resolves the provider. AGENT-04: tools only
    /// for a provider the catalog knows runs as a CLI child, so a local HTTP
    /// server, or a catalog not read yet, is draft-only. Unless a test injects
    /// it, it is decided again when the catalog finishes a read
    /// (`AIModelCatalog.didLoadNotification`), never left at its first answer.
    private(set) var toolsAvailable: Bool
    @ObservationIgnored private let conversationID: Int64
    @ObservationIgnored private var catalogObserver: NSObjectProtocol?
    /// The app-wide provider (config.yaml's `ai.provider`; tests pass one).
    @ObservationIgnored private let providerID: @MainActor () -> String

    /// The rows as the tab renders them (and as tests read them).
    var messages: [ChatMessage] { engine.chatMessages }

    /// Busy streaming or waiting for a slot: either way, a turn is under way.
    var isStreaming: Bool { engine.isBusy }

    /// A turn under way, decisions waiting to reach the assistant, or a
    /// card's or the brainstorm mark's write waiting for the database — the
    /// container is never evicted while this holds.
    var hasPendingWork: Bool { engine.hasPendingWork || !applyingCardIDs.isEmpty || brainstormWrites > 0 }

    /// The composer's text (the engine's draft — it survives navigation).
    var inputText: String {
        get { engine.draft }
        set { engine.draft = newValue }
    }

    /// `conversationID` is the tab this VM speaks into. Finding or creating it is
    /// the container's job (`TargetAssistantViewModel` owns the target's tab
    /// list), so this VM only ever adopts a conversation that already exists.
    /// `center` hands out the app-wide engine (the shared turn limit); without
    /// one the chat runs its own (tests).
    init(
        target: Target,
        viewModel: TargetsViewModel,
        dbManager: DatabaseManager,
        writes: ChatWrites,
        conversationID: Int64,
        aiService: (any AIServiceProtocol)? = nil,
        cliRunner: CLIRunnerProtocol? = nil,
        // AGENT-04: nil = tools only for a provider known to run as a CLI.
        toolsAvailable: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
        center: EmbeddedChatCenter? = nil,
        providerID: @escaping @MainActor () -> String = { Constants.aiProviderID() }
    ) {
        self.providerID = providerID
        self.target = target
        self.viewModel = viewModel
        self.dbManager = dbManager
        self.actionFeed = AgentActionFeed(dbPool: dbManager.dbPool, cliRunner: cliRunner)
        self.toolsAvailable = toolsAvailable ?? AIModelCatalog.shared.isKnownCLI(providerID())
        self.conversationID = conversationID
        self.writes = writes
        let spec = Self.placeholderSpec(targetID: target.id, conversationID: conversationID)
        self.engine = center?.engine(for: spec) ?? EmbeddedChatEngine(
            spec: spec,
            store: DatabaseEmbeddedChatStore(dbPool: dbManager.dbPool, writes: writes, conversationID: conversationID),
            aiService: aiService ?? WatchtowerAIService(),
            gate: EmbeddedStreamGate(),
            currentProvider: Constants.aiProviderID
        )
        engine.update(spec: makeSpec(conversationID: conversationID))
        // The tab container keeps this engine as long as it keeps this VM:
        // the center's idle sweep must not release it from under the tab.
        self.center = center
        center?.markShown(spec.key)
        engine.onTurnFinished = { [weak self] outcome in self?.turnFinished(outcome) }
        refreshBrainstorm()
        // A turn withdrawn from the gate has no outcome; a shutdown's running turn still gets its own.
        engine.onTurnDropped = { [weak self] in
            guard let self, !self.engine.isBusy else { return }
            endBriefTurn(.over(error: nil))
        }
        startMessageObservation(conversationID: conversationID)
        actionFeed.start(conversationID: conversationID)
        if toolsAvailable == nil {
            catalogObserver = NotificationCenter.default.addObserver(
                forName: AIModelCatalog.didLoadNotification, object: AIModelCatalog.shared, queue: .main
            ) { [weak self] _ in
                MainActor.assumeIsolated { self?.refreshToolAccess() }
            }
        }
    }

    /// Shown above the feed while the chat runs draft-only because the
    /// provider catalog could not be read (not for a provider without tools).
    var toolsNotice: String? { toolsAvailable ? nil : AIModelCatalog.shared.unreadReason }

    /// The catalog finished a read: tool access is decided again and, when
    /// it changed, the engine's spec is rebuilt for the next turn.
    func refreshToolAccess() {
        let now = AIModelCatalog.shared.isKnownCLI(providerID())
        guard now != toolsAvailable else { return }
        toolsAvailable = now
        engine.update(spec: makeSpec(conversationID: conversationID))
    }

    /// Tears the VM's long-lived work down: the GRDB message observation and any
    /// running turn. Called by the container when a tab is closed and when the
    /// center evicts the whole container — a `@MainActor deinit` cannot touch
    /// these tasks (the `CustomTrackTimelineViewModel.stop()` precedent), and
    /// without it the observation would keep the pool observed forever.
    func stop() {
        if let catalogObserver { NotificationCenter.default.removeObserver(catalogObserver) }
        catalogObserver = nil
        observationTask?.cancel()
        observationTask = nil
        engine.stop()
        actionFeed.stop()
        center?.markHidden(engine.spec.key)
    }

    // MARK: - Spec

    /// The engine is created before `self` is complete; its real spec, whose
    /// closures reach back into this controller, replaces this one at once.
    private static func placeholderSpec(targetID: Int, conversationID: Int64) -> ChatSurfaceSpec {
        ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "target", contextID: String(targetID), conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: .draftOnly,
            ownerInstructions: true,
            systemPrompt: { "" },
            willSend: { _ in false },
            emptyHint: ""
        )
    }

    private func makeSpec(conversationID: Int64) -> ChatSurfaceSpec {
        let dbPool = dbManager.dbPool
        let tools = toolsAvailable
        return ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: "target", contextID: String(target.id), conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            // The target chat is an action surface (AGENT-04): a tool mode is
            // sent only while the provider reaches the MCP server.
            toolAccess: tools ? .actions(surface: "target") : .draftOnly,
            ownerInstructions: true,
            // The closures reach this controller weakly: the engine lives in the
            // app-wide center. Every path that lets the controller go releases
            // the engine too, so a missing controller is only ever logged.
            systemPrompt: { [weak self] in
                guard let self else { return Self.closedChat("system prompt", "") }
                return self.startTurn(dbPool: dbPool, toolsAvailable: tools)
            },
            actionCardsInChat: true,
            turnPrompt: { [weak self] input in self?.turnPrompt(input) ?? Self.closedChat("turn prompt", input.text) },
            postTurn: { [weak self] input in
                guard let self else {
                    return Self.closedChat("reply", ChatPostTurnResult(
                        displayText: input.reply, failure: "This chat was closed before its reply could be read."))
                }
                return await self.surfaceActions(input)
            },
            willSend: { [weak self] text in self?.willSend(text) ?? Self.closedChat("send", false) },
            mayContinue: { [weak self] in
                guard let self else { return Self.closedChat("follow-up", false) }
                // No AI turn is started about a task that no longer exists.
                self.reloadTarget()
                self.releaseHeldFollowUps()
                return !self.targetGone
            },
            emptyHint: "Ask it to dig through Slack, draft a reply, or update the task — it proposes changes "
                + "and you approve them."
        )
    }

    /// The turn's system prompt; what it was built on is kept for its reply.
    private func startTurn(dbPool: DatabasePool, toolsAvailable: Bool) -> String {
        refreshBrainstorm()
        let tree = Self.taskTree(target: target, dbPool: dbPool)
        turnStart = TurnStart(brainstorm: brainstorm == .open && !isOpeningBrainstorm,
                              intents: tree.intents.merging([target.id: target.intent]) { _, own in own })
        return Self.buildSystemPrompt(target: target, dbPool: dbPool, toolsAvailable: toolsAvailable,
                                      brainstorm: turnStart.brainstorm && !waitsForOwner, treeBlock: tree.block)
    }

    /// Decisions held for a later turn can never reach a deleted task; left
    /// queued they would pin this tab's container for good.
    private func releaseHeldFollowUps() {
        if targetGone { engine.discardFollowUps(reason: "the task was deleted") }
    }

    private static func closedChat<T>(_ what: String, _ fallback: T) -> T {
        NSLog("TargetChat: %@ asked of a chat whose controller is gone", what)
        return fallback
    }

    /// Before an owner turn: re-read the task (its checklist may have changed
    /// under this chat), refuse once it is gone, then let the container title
    /// a fresh tab.
    private func willSend(_ text: String) -> Bool {
        // This VM is cached per target in an app-wide container and holds a
        // `Target` VALUE, while the detail view around it is itself a mutation
        // site (checklist drag-reorder, inline edits) — so the snapshot the
        // prompt renders has to be re-read per turn. Sending a stale checklist
        // is not cosmetic: the model addresses sub-items by index + text, and
        // both are re-checked against the live list at apply time.
        reloadTarget()
        // Keeps the typed text: nothing was sent.
        guard !targetGone else {
            releaseHeldFollowUps()
            return false
        }
        onUserMessage?(text)
        return true
    }

    /// The floor is the PREVIOUS owner message, and it alone: a turn with no
    /// prior owner message has nothing to report anyway. Gating on the
    /// session id instead would silently exclude codex, which never emits
    /// one. The target context and the action contract are in the system
    /// prompt every turn carries (no session is resumed, #604 G11).
    private func turnPrompt(_ input: ChatTurnInput) -> String {
        if waitsForOwner, let message = input.ownerMessage, message > lastMessageBeforeText {
            waitsForOwner = false
            turnEndedWait = true
        }
        let text = Self.withoutContradiction(input)
        let outcomes = actionFeed.outcomesBlock(for: input)
        let prompt = outcomes.map { "\($0)\n\n\(text)" } ?? text
        // A Retry of a turn whose reply was lost after its writes landed.
        guard !input.alreadyApplied.isEmpty else { return prompt }
        let done = input.alreadyApplied.map { "- \($0.summary)" }.joined(separator: "\n")
        return "Your previous attempt at this turn already applied these changes (do NOT apply them again):\n"
            + "\(done)\n\n\(prompt)"
    }

    /// Follow-ups that go out together, one written before the accepted text
    /// and one after: "Continue with the task." gives way to the wait.
    private static func withoutContradiction(_ input: ChatTurnInput) -> String {
        let joined = input.followUps.joined(separator: "\n")
        guard input.followUps.contains(where: { $0.hasSuffix(FollowUpEnding.wait.rawValue) }),
              input.text.hasPrefix(joined) else { return input.text }
        let goOn = " " + FollowUpEnding.goOn.rawValue
        let kept = input.followUps.map { $0.hasSuffix(goOn) ? String($0.dropLast(goOn.count)) : $0 }
        return kept.joined(separator: "\n") + input.text.dropFirst(joined.count)
    }

    // MARK: - Commands

    /// Sends the composer's text as an owner turn; during a turn it waits. `queues`: false for a prompt the app wrote
    /// (a next-step button): refused during a turn, it stays in the field.
    func send(queues: Bool = true) {
        engine.sendDraft(queues: queues)
    }

    /// Sends the composer's text as a brief: the app's own turn, never queued. Nil when it was refused. The engine is
    /// idle then, so the next turn that ends is this one.
    func sendBrief() -> BriefTurn? {
        guard engine.sendDraft(pressed: false, queues: false) else { return nil }
        let turn = BriefTurn()
        briefTurn = turn
        return turn
    }

    /// How a brief's own turn ended: the owner's queued message may start in the same pass, so `isStreaming` and
    /// `errorMessage` do not tell.
    @MainActor
    final class BriefTurn {
        enum End: Equatable {
            case over(error: String?)
            case notStarted(message: String?)
        }

        fileprivate(set) var end: End?
    }

    private func endBriefTurn(_ end: BriefTurn.End) {
        briefTurn?.end = end
        briefTurn = nil
    }

    /// D14: this chat holds only the brainstorm `text` — one owner message,
    /// the same text — and not a word or a step of a reply, and that message
    /// can be retried (its run failed; after a restart the stored reply says
    /// so). Not a conversation yet: Brainstorm pressed again retries here.
    /// False while a turn is busy, for any other content, for a failure
    /// that cannot be retried, and once the brainstorm is no longer open.
    func awaitsBrainstormReply(to text: String) -> Bool {
        guard !engine.isBusy else { return false }
        refreshBrainstorm()
        guard brainstorm == .open else { return false }
        engine.refresh()
        let rows = engine.messages
        let owners = rows.filter(\.message.isUser)
        guard owners.count == 1, let owner = owners.first?.message,
              TargetComposerLogic.isSameBrainstorm(owner.text, text) else { return false }
        let silent = rows.allSatisfy { row in
            row.message.isUser || (row.message.isAssistant && row.steps.isEmpty
                && row.message.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
        }
        guard silent else { return false }
        engine.offerRetryOfStoredReply(hiddenPrompt: owner.text)
        return engine.canRetry
    }

    /// Retries the failed latest turn, as the chat's Retry does: the owner's
    /// message is not written again. The run's own turn once it started (or
    /// waits for a slot), nil when it did not.
    func retryBrainstorm() async -> BriefTurn? {
        guard !isStreaming else { return nil }
        errorMessage = nil
        engine.retry()
        guard isStreaming else { return nil }
        let turn = BriefTurn()
        briefTurn = turn
        await engine.started()
        if case .notStarted = turn.end { return nil }
        return turn
    }

    // MARK: - Brainstorm

    enum BrainstormOpening: Equatable {
        case opened
        /// The owner used this chat meanwhile; its mark is as it was.
        case taken
        /// The mark was not written; the reason.
        case failed(String)
    }

    /// Marks this empty chat as a brainstorm, before its first message goes
    /// out. Go refuses a chat that already has messages; one whose first
    /// message was on its way while the mark was written loses it again,
    /// unless it had the mark before. A mark that is stored as open counts,
    /// whatever became of the answer.
    func openBrainstorm() async -> BrainstormOpening {
        guard !isTaken else { return .taken }
        // Unreadable: it may have been open, so it is not taken back.
        let wasOpen = [nil, .open].contains(try? readBrainstorm())
        isOpeningBrainstorm = !wasOpen
        defer { isOpeningBrainstorm = false }
        var failure: String?
        do {
            try await writeBrainstorm(.open)
        } catch {
            failure = error.localizedDescription
        }
        guard isTaken else {
            guard let failure, (try? readBrainstorm()) != .open else { return .opened }
            return .failed(failure)
        }
        // Also after a failure: an answer that never came may hide a mark that was written.
        guard !wasOpen, brainstorm == .open else { return .taken }
        do {
            try await writeBrainstorm(.none)
        } catch {
            NSLog("TargetChat: the mark of a chat in use was not taken back: %@", error.localizedDescription)
        }
        return .taken
    }

    /// End Brainstorm: an ordinary chat again. On a failure it stays open and
    /// `brainstormError` says why.
    func endBrainstorm() async {
        guard brainstorm == .open, !isEndingBrainstorm else { return }
        isEndingBrainstorm = true
        defer { isEndingBrainstorm = false }
        brainstormError = nil
        do {
            try await writeBrainstorm(.none)
        } catch {
            if brainstorm == .open { brainstormError = error.localizedDescription }
        }
    }

    /// How a follow-up ends. After the accepted text the assistant waits for
    /// the owner, and says the brainstorm is over only when that was saved.
    private enum FollowUpEnding: String {
        case goOn = "Continue with the task."
        case over = "The brainstorm is over. Wait for the owner's next message; change nothing until then."
        case wait = "Wait for the owner's next message; change nothing until then."
    }

    /// The owner accepted, and the app applied, this target's text: the one
    /// change that ends a brainstorm. A mark that could not be written leaves
    /// it open, and the chat keeps asking. Either way the assistant now waits
    /// for the owner's next message.
    private func brainstormAccepted() async -> FollowUpEnding {
        refreshBrainstorm()
        guard brainstorm == .open else { return followUpEnding }
        waitForOwner()
        // Again after the write: a message sent during it goes out before this follow-up.
        defer { waitForOwner() }
        do {
            try await writeBrainstorm(.accepted)
        } catch {
            NSLog("TargetChat: the end of a brainstorm was not saved: %@", error.localizedDescription)
        }
        return brainstorm == .open ? .wait : .over
    }

    private func waitForOwner() {
        waitsForOwner = true
        lastMessageBeforeText = engine.lastOwnerMessage
    }

    /// The ending of any other decision's follow-up.
    private var followUpEnding: FollowUpEnding { waitsForOwner ? .wait : .goOn }

    private func isOwnText(_ action: ProposedAction) -> Bool {
        action.type == .updateIntent && (action.targetId ?? target.id) == target.id
    }

    /// A turn is under way or a message is stored; a failed read counts as one.
    private var isTaken: Bool {
        guard !engine.isBusy, !engine.hasPendingWork else { return true }
        do {
            return try !dbManager.dbPool.read { db in
                try ChatMessageQueries.fetchByConversation(db, conversationID: conversationID)
            }.isEmpty
        } catch {
            NSLog("TargetChat: messages not read: %@", String(describing: error))
            return true
        }
    }

    private func readBrainstorm() throws -> BrainstormState {
        try dbManager.dbPool.read { db in
            try ChatConversationQueries.brainstorm(db, conversationID: conversationID)
        }
    }

    private func refreshBrainstorm() {
        do {
            brainstorm = try readBrainstorm()
        } catch {
            NSLog("TargetChat: brainstorm mark not read: %@", String(describing: error))
            brainstorm = .open
        }
        if brainstorm != .open { brainstormError = nil }
    }

    /// Go writes the mark. After a failure `brainstorm` is what is stored.
    private func writeBrainstorm(_ state: BrainstormState) async throws {
        brainstormWrites += 1
        defer { brainstormWrites -= 1 }
        let id = conversationID
        do {
            let _: ChatDone = try await writes.perform(.chatSetBrainstorm) {
                ChatSetBrainstormRequest(requestID: $0, conversationID: id, state: state.rawValue)
            }
            brainstorm = state
        } catch {
            refreshBrainstorm()
            throw error
        }
    }

    /// The card of one action of a brainstorm's reply. A text is approved only
    /// over the Intent it was written from: the one the turn's prompt was built
    /// on, or, for a task the prompt did not list, the one stored now.
    private func brainstormCard(_ action: ProposedAction, messageID: UUID) -> TargetActionCard {
        var card = TargetActionCard(messageID: messageID, action: action, state: .pending)
        guard action.type == .updateIntent else { return card }
        let id = action.targetId ?? target.id
        if let intent = turnStart.intents[id] {
            card.expectedIntent = intent
            return card
        }
        do {
            card.expectedIntent = try dbManager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id)?.intent }
        } catch {
            card.state = .failed(error.localizedDescription)
        }
        return card
    }

    // MARK: - Turns

    /// Stops the running turn or withdraws a queued one; a turn whose rows
    /// are still being written (board #670) ends as stopped once they
    /// landed, and is never sent.
    func cancelStream() {
        engine.stop()
        engine.finishAsPartial()
    }

    /// A finished, stopped or failed turn: proposals made during it were
    /// inserted by the chat-mode MCP SUBPROCESS, which the feed's
    /// ValueObservation cannot see — the turn boundary is where they have to
    /// appear. The host re-reads the task.
    private func turnFinished(_ outcome: EmbeddedChatEngine.TurnOutcome) {
        // The owner's message is back in the box: still nothing from the owner.
        if case .notStarted = outcome, turnEndedWait { waitsForOwner = true }
        turnEndedWait = false
        switch outcome {
        case .failed(_, let message), .notStarted(let message):
            errorMessage = message
        case .completed, .stopped:
            break
        }
        actionFeed.refresh()
        reloadTarget()
        if case .notStarted = outcome {
            endBriefTurn(.notStarted(message: errorMessage))
        } else {
            endBriefTurn(.over(error: errorMessage))
        }
        releaseHeldFollowUps()
        viewModel.load()
        onTargetActivity?()
    }

    private func startMessageObservation(conversationID: Int64) {
        let dbPool = dbManager.dbPool
        observationTask = Task { [weak self] in
            let observation = ValueObservation.tracking { db in
                try ChatMessageQueries.fetchByConversation(db, conversationID: conversationID)
            }
            do {
                for try await records in observation.values(in: dbPool).dropFirst() {
                    guard !Task.isCancelled else { break }
                    // A vanished VM ends the observation — `continue` would keep
                    // the pool observed for the process's lifetime.
                    guard let self else { break }
                    // Another writer (a brief run, another window) added rows:
                    // adopt them while this tab is idle.
                    if !self.engine.isStreaming, records.count > self.engine.messages.count {
                        self.engine.refresh()
                    }
                }
            } catch {
                NSLog("TargetChat: message observation stopped: %@", String(describing: error))
            }
        }
    }

    // MARK: - Proposals

    /// Parses watchtower-action blocks out of the assistant's final text,
    /// surfaces a card per action, and auto-applies execute-mode actions (an
    /// explicit owner directive) through the same apply core the Approve
    /// button uses — no per-action follow-up AI turn.
    /// Propose-mode actions stay pending and await Approve.
    /// Returns the visible prose for the assistant turn plus the system-message
    /// texts (one apply-run summary + a warning per malformed block), which
    /// the engine stores AFTER the reply, keeping the transcript in
    /// assistant-then-system order.
    /// In a brainstorm (open when the turn started, or now), and after its
    /// accepted text until the owner writes, nothing applies by itself,
    /// whatever the mode, and the reply holds each proposed text.
    private func surfaceActions(_ input: ChatPostTurnInput) async -> ChatPostTurnResult {
        // Actions only from the text after the last tool call started: a block the
        // model revised after a tool result is applied once (TGT-BRIEF-03).
        let parsed = TargetActionParser.parse(reply: input.reply, finalText: input.finalText)
        refreshBrainstorm()
        let brainstorming = turnStart.brainstorm || brainstorm == .open || waitsForOwner
        let prose = brainstorming
            ? TargetBrainstorm.reply(prose: parsed.text, actions: parsed.actions, targetID: target.id) : parsed.text
        // When the AI emits only an action block, visible prose is empty; show a
        // placeholder so the turn isn't blank and gets persisted into the transcript.
        let displayText: String
        if !prose.isEmpty {
            displayText = prose
        } else if !parsed.actions.isEmpty {
            displayText = "(proposed \(parsed.actions.count) action(s))"
        } else if !parsed.errors.isEmpty {
            // Only malformed blocks: the warnings below say why.
            displayText = "(invalid action proposal)"
        } else if parsed.ignored > 0 {
            // Only drafts before a tool call: the notice below says why.
            displayText = "(no action proposed after the tool call)"
        } else {
            // Only registry tool calls (their receipts were written by the
            // chat-mode subprocess): the engine names them by status —
            // done, failed or waiting on the cards below — or fails the
            // empty reply. Their cards show at the turn's end
            // (`turnFinished` refreshes the feed).
            displayText = ""
        }

        let assistantMessageID = UUID(chatRowID: input.messageID)
        var appliedSummaries: [String] = []
        // Recognised from the failed attempt this Retry re-runs, or written now.
        var appliedChanges: [ChatAppliedChange] = []
        var alreadyApplied = input.alreadyApplied
        var failedSummaries: [String] = []
        var heldForApproval = 0
        for action in parsed.actions {
            let card = brainstorming ? brainstormCard(action, messageID: assistantMessageID)
                : TargetActionCard(messageID: assistantMessageID, action: action, state: .pending)
            actionCards.append(card)
            let autoApplies = action.autoApplies(inChatFor: target.id)
            let key = action.changeKey
            let done = autoApplies ? alreadyApplied.firstIndex { $0.key == key } : nil
            guard autoApplies, !brainstorming || done != nil else {
                if action.isExecute { heldForApproval += 1 }
                continue
            }
            if let done {
                appliedChanges.append(alreadyApplied.remove(at: done))
                setState(.applied("already applied before the retry"), of: card.id)
                continue
            }
            switch await applyAction(action, cardID: card.id) {
            case .success(let summary):
                appliedChanges.append(ChatAppliedChange(key: key, summary: summary))
                appliedSummaries.append(summary)
            case .failure(let error):
                failedSummaries.append("\(action.type.rawValue): \(error.localizedDescription)")
            }
        }
        if !appliedSummaries.isEmpty || !failedSummaries.isEmpty {
            // Execute-mode writes are target activity too — same contract as
            // the Approve paths, one ping per run.
            onTargetActivity?()
        }
        var systemMessages: [String] = []
        if !appliedSummaries.isEmpty || !failedSummaries.isEmpty {
            var parts: [String] = []
            if !appliedSummaries.isEmpty {
                parts.append("Applied: " + appliedSummaries.joined(separator: "; "))
            }
            if !failedSummaries.isEmpty {
                parts.append("Failed: " + failedSummaries.joined(separator: "; "))
            }
            systemMessages.append(parts.joined(separator: ". "))
        }
        if heldForApproval > 0 {
            // The reply may well claim the write was made. This message is what
            // the OWNER reads instead — like the Applied/Failed summary next to
            // it, it never reaches the model (a resumed turn carries the context
            // blocks and the contract, not transcript rows); what keeps the
            // model honest is the MODE rule in taskActionsContract.
            // Worded as "not applied automatically" rather than promising an
            // Approve: an action addressed outside the vertical line is held
            // here too, and approving that one fails at resolveActionTarget.
            systemMessages.append(brainstorming
                ? "\(heldForApproval) change(s) were NOT applied — decide on their cards."
                : "\(heldForApproval) change(s) aimed at another task were NOT applied " +
                "automatically — decide on their cards."
            )
        }
        systemMessages += Self.parseNotices(ignored: parsed.ignored, errors: parsed.errors)
        return ChatPostTurnResult(displayText: displayText, notices: systemMessages, applied: appliedChanges)
    }

    /// The notices of what the parse dropped: drafts written before a tool
    /// call, and one warning per malformed block.
    private static func parseNotices(ignored: Int, errors: [String]) -> [String] {
        var notices: [String] = []
        if ignored > 0 {
            notices.append(
                "\(ignored) action(s) written before a tool call were not used — " +
                "only the actions at the end of the reply count."
            )
        }
        return notices + errors.map { "⚠️ Invalid action proposal: \($0)" }
    }

    /// Feed a follow-up turn back into the conversation. The text is shown as a
    /// system message right away; when a turn is already busy the prompt waits
    /// in the engine and goes out once that turn completes (or rides the next
    /// owner message) — never dropped.
    private func sendFollowUp(_ text: String) {
        // The decision's outcome stays in the transcript; no AI turn is
        // started about a task that no longer exists.
        guard !targetGone else {
            engine.appendLocal(role: "system", text: text)
            return
        }
        engine.sendFollowUp(prompt: text, notice: text)
    }

    /// Approve a proposed action. `kind` lets the user override what gets created
    /// for the interchangeable add_sub_item / create_child_target proposals
    /// (checkpoint vs sub-task); nil keeps the AI's proposed kind.
    func approve(_ card: TargetActionCard, as kind: TargetActionKind? = nil) async {
        guard isDecidable(card.id) else { return }
        let action = Self.resolved(card.action, overrideKind: kind)
        switch await applyAction(action, cardID: card.id, expectedIntent: card.expectedIntent) {
        case .success(let summary):
            let ending = isOwnText(action) ? await brainstormAccepted() : followUpEnding
            sendFollowUp("Action applied: \(summary). \(ending.rawValue)")
        case .failure(let error):
            sendFollowUp("Action FAILED: \(error.localizedDescription). " +
                         "Do NOT assume it was applied; suggest how to proceed."
                         + (waitsForOwner ? " " + FollowUpEnding.wait.rawValue : ""))
        }
        // A decided action is target activity whether or not the write stuck —
        // the host screen must re-derive its staleness badge either way.
        onTargetActivity?()
    }

    /// Shared apply core for the Approve button and execute-mode auto-apply:
    /// reload the target (so the executor sees fresh state), apply through
    /// TargetActionExecutor, transition the card to .applied/.failed, and
    /// reload again so the chat context stays current. The card counts as
    /// applying while the write waits. The caller decides what (if anything)
    /// is fed back into the conversation.
    private func applyAction(
        _ action: ProposedAction, cardID: UUID, expectedIntent: String? = nil
    ) async -> Result<String, Error> {
        applyingCardIDs.insert(cardID)
        defer { applyingCardIDs.remove(cardID) }
        reloadTarget()
        do {
            let summary = try await applyLive(action, expectedIntent: expectedIntent)
            setState(.applied(summary), of: cardID)
            reloadTarget()
            return .success(summary)
        } catch {
            setState(.failed(error.localizedDescription), of: cardID)
            return .failure(error)
        }
    }

    /// One action on the live task (or the task of its tree it addresses).
    private func applyLive(_ action: ProposedAction, expectedIntent: String?) async throws -> String {
        try requireLiveTarget()
        let applyTarget = try resolveActionTarget(action)
        var summary = try await TargetActionExecutor.apply(action, target: applyTarget, viewModel: viewModel,
                                                           expectedIntent: expectedIntent)
        if applyTarget.id != target.id { summary += " [in task #\(applyTarget.id)]" }
        return summary
    }

    /// A card the owner may still decide: pending, and no write of it under way.
    private func isDecidable(_ cardID: UUID) -> Bool {
        !applyingCardIDs.contains(cardID) && actionCards.contains { $0.id == cardID && $0.state == .pending }
    }

    /// Whether the card's write is under way (its buttons are disabled).
    func isApplying(_ card: TargetActionCard) -> Bool {
        applyingCardIDs.contains(card.id)
    }

    /// Cards are found by id after an await: the list may have grown meanwhile.
    private func setState(_ state: TargetActionCard.State, of cardID: UUID) {
        guard let idx = actionCards.firstIndex(where: { $0.id == cardID }) else { return }
        actionCards[idx].state = state
    }

    /// Approve every pending card in one pass. Approving them one by one costs a
    /// full AI turn each (the follow-up restarts the stream), so a batch of 20-odd
    /// proposals is applied here as 20 writes and reported in a single follow-up.
    /// The AI's proposed kind is kept for each card — the per-card checkpoint /
    /// sub-task override stays a per-card decision.
    /// `messageID` scopes the pass to one turn's batch (the inline "Approve all"
    /// row above a batch of cards); nil approves every pending card in the chat.
    /// Above this many cards, the batch follow-up switches from an itemized
    /// list to a bare count (failures stay itemized).
    nonisolated static let compactBatchThreshold = 8

    func approveAll(messageID: UUID? = nil) async {
        let pending = actionCards
            .filter { isDecidable($0.id) && (messageID == nil || $0.messageID == messageID) }
        guard !pending.isEmpty else { return }
        let pendingIDs = pending.map(\.id)
        // The whole batch is applying from the start: a second Approve all,
        // or a card's own Approve, adds nothing while it runs.
        applyingCardIDs.formUnion(pendingIDs)
        defer { applyingCardIDs.subtract(pendingIDs) }
        reloadTarget()

        var applied: [String] = []
        var failed: [String] = []
        var acceptedText = false
        for card in pending {
            do {
                let summary = try await applyLive(card.action, expectedIntent: card.expectedIntent)
                setState(.applied(summary), of: card.id)
                applied.append(summary)
                if isOwnText(card.action) { acceptedText = true }
            } catch {
                setState(.failed(error.localizedDescription), of: card.id)
                failed.append(error.localizedDescription)
            }
            // Unconditionally: the actions rewrite whole JSON columns (sub-items),
            // so the next one must read back what this one wrote — including when
            // apply threw only AFTER its write landed.
            reloadTarget()
        }

        var parts: [String] = []
        if !applied.isEmpty {
            // A big batch's follow-up lands in the transcript and in the AI's
            // context verbatim — report a count, not dozens of item summaries.
            // Failures below stay itemized whatever the batch size.
            parts.append(pendingIDs.count > Self.compactBatchThreshold
                ? "Actions applied (\(applied.count) of \(pendingIDs.count))."
                : "Actions applied (\(applied.count)): \(applied.joined(separator: "; ")).")
        }
        if !failed.isEmpty {
            parts.append("Actions FAILED (\(failed.count)): \(failed.joined(separator: "; ")). " +
                         "Do NOT assume they were applied.")
        }
        parts.append((acceptedText ? await brainstormAccepted() : followUpEnding).rawValue)
        sendFollowUp(parts.joined(separator: " "))
        onTargetActivity?()
    }

    func reject(_ card: TargetActionCard) {
        guard isDecidable(card.id) else { return }
        setState(.rejected, of: card.id)
        sendFollowUp("User rejected the action (reason given: \(card.action.reason)). " +
                     "Suggest an alternative or ask what to do.")
    }

    /// Return `action` with its `type` swapped to `kind` (keeping text/intent/etc.).
    /// Used to let the user pick checkpoint vs sub-task at approve time.
    private static func resolved(_ action: ProposedAction, overrideKind kind: TargetActionKind?) -> ProposedAction {
        guard let kind, kind != action.type else { return action }
        return ProposedAction(
            type: kind, reason: action.reason, status: action.status, note: action.note,
            progress: action.progress, text: action.text, intent: action.intent,
            priority: action.priority, targetId: action.targetId, relation: action.relation,
            index: action.index, match: action.match, done: action.done,
            dueDate: action.dueDate, ballOn: action.ballOn,
            mode: action.mode
        )
    }

    /// Resolves which target an approved action applies to. An action carrying
    /// "target_id" may address any task in the current task's vertical line —
    /// its descendants or its parent chain (TargetTreeScope) — fetched fresh
    /// from the DB at apply time. Everything else applies to the current task.
    /// link_target's target_id is the link's other endpoint, not an address.
    private func resolveActionTarget(_ action: ProposedAction) throws -> Target {
        guard action.type != .linkTarget,
              let addressedID = action.targetId,
              addressedID != target.id else { return target }
        let (addressed, parents) = try dbManager.dbPool.read { db -> (Target?, [Int: Int?]) in
            var parents: [Int: Int?] = [:]
            // PROJ-01: a personal target's tree can never include a project
            // target (create_target/create_targets/promote all keep the two
            // trees disjoint), but the exclusion costs nothing and keeps this
            // reader consistent with every other targets query.
            for row in try Row.fetchAll(db, sql: "SELECT id, parent_id FROM targets WHERE project_id IS NULL") {
                let id: Int = row["id"]
                parents[id] = row["parent_id"] as Int?
            }
            return (try TargetQueries.fetchByID(db, id: addressedID), parents)
        }
        guard let addressed,
              TargetTreeScope.isInScope(addressed: addressedID, current: target.id, parents: parents) else {
            throw TargetActionError.writeFailed(
                "task #\(addressedID) is not in this task's tree — only this task, " +
                "its sub-tasks, or its parents can be addressed"
            )
        }
        return addressed
    }

    /// Fails a decision on a deleted task with the real reason — an action
    /// addressing a sub-task would otherwise fail the tree-scope check instead
    /// (the delete detaches its children), naming the wrong cause.
    private func requireLiveTarget() throws {
        if targetGone { throw TargetNotFoundError(id: target.id) }
    }

    private func reloadTarget() {
        do {
            guard let updated = try dbManager.dbPool.read({ db in
                try TargetQueries.fetchByID(db, id: target.id)
            }) else {
                targetGone = true
                errorMessage = "This task no longer exists — it may have been deleted."
                return
            }
            target = updated
        } catch {
            NSLog("TargetChat: reloadTarget failed: %@", String(describing: error))
        }
    }

    /// The action contract injected into the system prompt. Lists the
    /// supported watchtower-action types and their required fields; the AI
    /// emits these instead of writing to the DB. Kept as a constant so
    /// buildSystemPrompt stays focused on task/workspace context.
    nonisolated static let taskActionsContract = """
    === HOW TASKS WORK HERE ===
    A "task" in this app is a Watchtower TARGET — a row in the `targets` table,
    shown in the app's Targets list. You are NOT Claude Code; there is no
    "TaskCreate" and no separate Claude Code task list. The ONLY tasks that exist
    are Watchtower targets. Targets DO support a parent→child hierarchy:
    - create_child_target makes a NEW target that is a real CHILD of THIS task
      (it sets parent_id = this task) — that is exactly how you make a sub-task.
      It shows up nested under this task in the list. This is FULLY supported.
    - add_sub_item adds a lightweight checklist item (a "checkpoint") INSIDE this
      task — not a separate task, just a tick-box on this one.
    - link_target connects two existing targets with a typed relation (blocks etc.).
    So "convert sub-items into sub-tasks" = emit one create_child_target per item.

    === TASK ACTIONS ===
    Changes to THIS task and its vertical line (its sub-tasks, sub-items and
    parent chain) work ONLY through the blocks below. Any other work item goes
    through the write tools under AGENT ACTIONS (when listed) as a card — never
    as a block. You have NO todo list — never use any built-in
    to-do/task/sub-agent tool.
    To change this task or its vertical line, output a fenced block exactly like:
    ```watchtower-action
    { "type": "<action>", ...fields, "reason": "<why>" }
    ```
    One JSON object per block, and ONE block PER item — to create 8 sub-tasks emit
    8 create_child_target blocks. Do NOT write to the database directly.
    Supported actions and required fields:
    - update_status      { "status": "todo|in_progress|blocked|done|dismissed|snoozed" }
    - update_notes       { "note": "<text to append>" }
    - update_progress    { "progress": <0-100 integer> }
    - update_priority    { "priority": "high|medium|low" }
    - update_due_date    { "due_date": "YYYY-MM-DD" or "YYYY-MM-DDTHH:MM", "" clears }
    - update_ball_on     { "ball_on": "<who the ball is on>", "" clears }
    - add_sub_item       { "text": "<sub-item text>" }
    - toggle_sub_item    { "index": <N>, "match": "<current text>", "done": true|false }
    - edit_sub_item      { "index": <N>, "match": "<current text>", "text": "<new text>" }
    - delete_sub_item    { "index": <N>, "match": "<current text>" }
    - set_sub_item_due   { "index": <N>, "match": "<current text>", "due_date": "YYYY-MM-DD", "" clears }
    - create_child_target{ "text": "<title>", "intent": "<goal>", "priority": "high|medium|low" }
    - link_target        { "target_id": <id of an EXISTING target>, "relation": "contributes_to|blocks|related|duplicates" }
    - update_title       { "text": "<new task title>" }
    - update_intent      { "text": "<the task's goal/context, replaces the current intent>" }
    - add_label          { "text": "<label>" } — adds one label (free-form tag) to the task
    - remove_label       { "text": "<label>" } — removes that label from the task
    Every block must also include "reason".
    Labels are free-form tags the owner filters the Targets list by (the task's
    current ones are in the Labels line). One block per label; adding an existing
    label is a no-op. Prefer a label the owner already uses (LABELS IN USE, when
    listed) over coining a near-duplicate.
    For the *_sub_item actions, "index" is the #N shown next to the item in the
    addressed task's sub-items list (the CURRENT TASK by default) and "match" is
    that item's EXACT current text — both are required and are re-checked at
    apply time, so never guess either.
    To PROMOTE an existing sub-item into a real sub-task, emit create_child_target
    with the item's text, then delete_sub_item for that item.
    For link_target, first resolve the other target's id with the list_targets /
    get_target tools; never guess an id.

    ADDRESSING OTHER TASKS IN THIS TASK'S TREE (optional "target_id"):
    Every action except link_target also accepts "target_id": <id> — the task
    the action applies to. Omitted = the CURRENT task. It may ONLY address this
    task's own vertical line: its sub-tasks at any depth or its parent chain
    (both listed in TASK TREE), plus sub-tasks created during this conversation
    — their id is echoed back as "created child target #N". The apply step
    re-checks this scope and fails the card for any other task, so never
    address a sibling or unrelated task.
    For create_child_target, "target_id" is the PARENT the new sub-task is
    created under — that is how you build deeper levels of the tree.
    For the *_sub_item actions on another task, only address a sub-items list
    you have actually seen (in TASK TREE or a get_target lookup) — never guess.

    MODE — propose vs execute:
    Every action block may carry an optional "mode" field: "propose" (the default
    when absent) or "execute".
    - "mode":"execute" — use it when the owner's message is an explicit
      instruction (imperative: "break this down", "set the deadline", "gather
      the Jira data"). Execute-mode actions on the CURRENT task are applied
      immediately, and your reply MUST report what was done (e.g. "Done:
      created 4 sub-tasks and set the due date"). If any action in the reply
      addresses another task, say that part is waiting for approval instead of
      reporting it as done.
    - "mode":"propose" (or no mode) — use it when the owner is discussing or
      thinking aloud. Propose-mode actions become cards awaiting the owner's
      approval. In propose mode never claim a task or change "was made" — it
      exists only after the owner approves the card; after emitting the
      block(s), STOP and wait, and do NOT assume anything was applied.
    - When the message is ambiguous, propose.
    - An action carrying a "target_id" other than the CURRENT task is ALWAYS a
      proposal: the owner approves every write that leaves this chat's own task,
      so "mode":"execute" is ignored there and the card waits for approval.

    MANDATE — broad powers, narrow mandate:
    Within a directive you may modify this task's vertical line — the task
    itself, its sub-tasks at any depth and its parent chain (title, intent,
    priority, due date, status, notes, labels, sub-items, child targets) — but only what
    the directive implies. Findings beyond the mandate (sibling branches, other
    people's blockers) go into your prose reply, NEVER into actions. Never emit
    actions the owner did not ask for, and never create targets outside this
    task's vertical line with an action block. When the owner asks for work
    outside it (another task, an issue, a message), propose it with the write
    tools when AGENT ACTIONS below lists them; without them, say so in prose.

    WHERE BLOCKS GO: write action blocks after your last tool call, at the end
    of your reply. A block written before a tool call is ignored, so after a
    tool result write the final version of every action you still mean.

    JSON RULES (strict — a malformed block is dropped, not applied):
    - Emit ONE valid JSON object per block. Inside string values, escape every
      double quote as \\" and every backslash as \\\\.
    - Keep each string value on a single line — never put a raw line break inside
      a string (use \\n if you truly need one).
    - No trailing commas, no comments, no markdown inside the block.
    - Numbers (progress, target_id) are JSON numbers, not quoted strings.
    """

    /// The `=== CURRENT TASK ===` context block for the system prompt, with
    /// notes and sub-items rendered as plain text (not raw JSON).
    nonisolated private static func taskContextBlock(_ target: Target) -> String {
        let notesList = target.decodedNotes.map { "- \($0.text)" }.joined(separator: "\n")
        let notesText = notesList.isEmpty ? "(none)" : notesList
        let subItemsList = target.decodedSubItems.enumerated()
            .map { i, item in
                var due = ""
                if let d = item.dueDate, !d.isEmpty { due = " (due \(d))" }
                return "- [\(item.done ? "x" : " ")] #\(i) \(item.text)\(due)"
            }
            .joined(separator: "\n")
        let subItemsText = subItemsList.isEmpty ? "(none)" : subItemsList
        let labels = target.decodedTags.joined(separator: ", ")
        return """
        === CURRENT TASK ===
        ID: \(target.id)
        Text: \(target.text)
        Intent: \(target.intent)
        Status: \(target.status)
        Priority: \(target.priority)
        Labels: \(labels.isEmpty ? "(none)" : labels)
        Ownership: \(target.ownership)
        Blocking: \(target.blocking)
        Progress: \(Int((target.progress * 100).rounded()))%
        Notes:
        \(notesText)
        Sub-items:
        \(subItemsText)
        Created: \(target.createdAt)
        Updated: \(target.updatedAt)
        """
    }

    /// The `=== LABELS IN USE ===` block: the workspace's existing label
    /// vocabulary, so the assistant reuses the owner's labels instead of
    /// coining near-duplicates. Empty string when no labels exist (block
    /// omitted, byte-identical prompt — the watchActivityBlock shape).
    nonisolated static func labelsInUseBlock(dbPool: DatabasePool) -> String {
        let tags = (try? dbPool.read { db in try TargetQueries.fetchDistinctTags(db) }) ?? []
        guard !tags.isEmpty else { return "" }
        return """

        === LABELS IN USE ===
        \(tags.joined(separator: ", "))
        """
    }

    /// The `=== WATCH ACTIVITY ===` context block: recent events surfaced by the
    /// target's watches, so the assistant can act on them. Empty string when the
    /// target has no watch activity (the block is then omitted from the prompt).
    nonisolated static func watchActivityBlock(target: Target, dbPool: DatabasePool) -> String {
        let events = (try? dbPool.read { db in
            try TrackEventQueries.fetchForTarget(db, targetID: target.id, limit: 20)
        }) ?? []
        guard !events.isEmpty else { return "" }
        let eventLines = events.map { e -> String in
            let action = e.decodedAction.map { " [proposed: \($0.type.rawValue)]" } ?? ""
            return "- \(e.summary)\(action)"
        }
        let lines = eventLines.joined(separator: "\n")
        return """

        === WATCH ACTIVITY ===
        Recent updates surfaced by this target's watches (newest first). You may
        propose target mutations based on these via the task actions above.
        \(lines)
        """
    }

    /// The `=== TASK TREE ===` context block: the current task's parent chain
    /// and its sub-task tree (each sub-task with its checklist), so the
    /// assistant can address them with "target_id". Empty string when the task
    /// has neither a parent nor sub-tasks (the block is then omitted).
    nonisolated static func taskTreeBlock(target: Target, dbPool: DatabasePool) -> String {
        taskTree(target: target, dbPool: dbPool).block
    }

    /// The block, and the Intent of every task it lists as the same read
    /// found it (by id).
    nonisolated private static func taskTree(target: Target, dbPool: DatabasePool) -> (block: String, intents: [Int: String]) {
        // PROJ-01: same defensive exclusion as resolveActionTarget's query —
        // this target chat only ever opens for a personal target.
        let all = (try? dbPool.read { db in
            try Target.fetchAll(db, sql: "SELECT * FROM targets WHERE project_id IS NULL")
        }) ?? []
        let byID = Dictionary(all.map { ($0.id, $0) }) { first, _ in first }
        var childrenOf: [Int: [Target]] = [:]
        for t in all {
            if let parent = t.parentId { childrenOf[parent, default: []].append(t) }
        }

        // Parent chain, nearest first. Visited guards against parent_id cycles.
        var ancestors: [Target] = []
        var visited: Set<Int> = [target.id]
        var cursor = target.parentId
        while let pid = cursor, visited.insert(pid).inserted, let parent = byID[pid] {
            ancestors.append(parent)
            cursor = parent.parentId
        }

        // Descendants, depth-first (same cycle guard via `seen`).
        var flat: [(depth: Int, node: Target)] = []
        var seen: Set<Int> = [target.id]
        func walk(_ parentID: Int, depth: Int) {
            for child in childrenOf[parentID] ?? [] where seen.insert(child.id).inserted {
                flat.append((depth, child))
                walk(child.id, depth: depth + 1)
            }
        }
        walk(target.id, depth: 0)

        guard !ancestors.isEmpty || !flat.isEmpty else { return ("", [:]) }
        // Cap so a huge tree cannot flood the prompt; the cut is reported.
        let cap = 50
        let listed = ancestors + flat.prefix(cap).map(\.node)

        func describe(_ t: Target) -> String {
            "#\(t.id) \"\(t.text)\" (\(t.status), \(Int((t.progress * 100).rounded()))%)"
        }
        var lines: [String] = []
        if !ancestors.isEmpty {
            lines.append("Parents (nearest first):")
            lines.append(contentsOf: ancestors.map { "- \(describe($0))" })
        }
        if !flat.isEmpty {
            lines.append("Sub-tasks (with their sub-items):")
            for (depth, node) in flat.prefix(cap) {
                let indent = String(repeating: "  ", count: depth)
                lines.append("\(indent)- \(describe(node))")
                for (i, item) in node.decodedSubItems.enumerated() {
                    var due = ""
                    if let d = item.dueDate, !d.isEmpty { due = " (due \(d))" }
                    lines.append("\(indent)    - [\(item.done ? "x" : " ")] #\(i) \(item.text)\(due)")
                }
            }
            if flat.count > cap { lines.append("(… \(flat.count - cap) more sub-tasks omitted)") }
        }
        let block = """

        === TASK TREE ===
        Tasks you may also act on with "target_id" (this task's parents and sub-tasks):
        \(lines.joined(separator: "\n"))
        """
        return (block, Dictionary(listed.map { ($0.id, $0.intent) }) { first, _ in first })
    }

    /// This target's subjects for the MEMORY block: every track linked via
    /// `tracks.linked_target_id = target.id` (unfiltered by origin/dismissed —
    /// unlike TrackQueries.fetchByLinkedTarget, which is scoped to custom
    /// watches for a different UI feature), each contributing the same
    /// channels/participants/scalars TrackChatSurface.trackMemorySubjects
    /// extracts, unioned, plus the target's own "target:<id>" mirror alias
    /// (mirroring Go's targetSubjects prepend). A bare target with no linked
    /// track yields just its own mirror alias.
    nonisolated static func targetMemorySubjects(target: Target, dbPool: DatabasePool) -> [String] {
        var subjects = Set<String>()
        subjects.insert("target:\(target.id)")
        let linkedTracks = (try? dbPool.read { db in
            try Track.fetchAll(db, sql: "SELECT * FROM tracks WHERE linked_target_id = ?", arguments: [target.id])
        }) ?? []
        for track in linkedTracks {
            for subject in TrackChatSurface.trackMemorySubjects(track: track) where subject != "track:\(track.id)" {
                subjects.insert(subject)
            }
        }
        return Array(subjects)
    }

    /// The TOOLS section, without a tool Go hides while its source stays on
    /// this Mac: the model would spend the turn looking for it.
    nonisolated private static func toolsBlock(_ localOnly: LocalOnlySettings) -> String {
        let messagesTool = localOnly.covers(.slack) ? "" : """
            - list_messages — search/list the user's Slack messages by person, channel, and/or keyword, \
            newest first. This is how you check what happened in Slack (it is already synced locally).

            """
        let transcriptsTool = localOnly.covers(.meetings)
            ? "- list_transcripts — recorded meetings, without their text."
            : "- list_transcripts / get_transcript — recorded meeting transcripts."
        return """
            === TOOLS (local Watchtower data — already connected; use them, never ask the user) ===
            You have read-only tools over the user's OWN local Watchtower database. \
            Use them to look things up instead of asking the user:
            - search_knowledge / get_knowledge_document — relevance search across Slack, mail, Jira, Confluence, calendar, \
            transcripts, recaps, digests, decisions and ideas; open a hit in full by its ref. Pass 2-5 queries: \
            key terms, synonyms, Russian and English variants, stems ending in * for Russian word forms.
            \(messagesTool)- list_targets / get_target — other targets and their links (resolve ids for link_target here).
            - get_person / list_people — people cards; list_tracks / list_digests / list_jira_issues — work context.
            \(transcriptsTool)
            \(ChatPromptRules.toolModeSourcesRule)
            """
    }

    nonisolated static func buildSystemPrompt(
        target: Target,
        dbPool: DatabasePool,
        memoryChatEnabled: Bool = Constants.memorySurfacesChatEnabled(),
        memoryVaultDir: String? = Constants.memoryVaultDir(),
        skillsDir: String? = SkillsCatalog.defaultDir(),
        toolsAvailable: Bool = true,
        localOnly: LocalOnlySettings = .current(),
        brainstorm: Bool = false,
        // The TASK TREE block when the caller already rendered it; nil = render it here.
        treeBlock: String? = nil
    ) -> String {
        let ws: Workspace? = try? dbPool.read { db in
            try WorkspaceQueries.fetchWorkspace(db)
        }
        // A fresh install's workspace row has no Slack team (id '').
        let rawTeamID = ws?.id ?? ""
        let teamID = rawTeamID.isEmpty ? "unknown" : rawTeamID
        let rawDomain = ws?.domain ?? ""
        let domain = rawDomain.isEmpty ? "unknown" : rawDomain

        // memoryChatEnabled/memoryVaultDir default to the config-derived values
        // in production; tests inject them explicitly — same pattern as
        // TrackChatSurface/MeetingChatSurface.
        let memoryBlock = memoryChatEnabled
            ? renderMemorySection(
                hotMap: hotMap(vaultDir: memoryVaultDir),
                context: relevantMemoryContext(subjects: targetMemorySubjects(target: target, dbPool: dbPool), dbPool: dbPool)
              ) + "\n\n"
            : ""

        // Assistant skills: whether this surface lists them comes from its
        // context_type via SkillsCatalog.chatContextTypes, and the block is
        // nil when no enabled skill matches, so a workspace with no skills
        // keeps a byte-identical prompt.
        let skillsSuffix = SkillsCatalog.promptBlock(contextType: "target", dir: skillsDir)
            .map { "\n\n" + $0 } ?? ""

        // A provider without tools (Ollama) must not be handed a TOOLS section
        // it cannot act on, nor a linking rule that sources ids from a tool
        // call — it would spend the turn looking for `list_messages` and then
        // ask the owner to connect it.
        let toolsSection = toolsAvailable ? toolsBlock(localOnly) : AgentToolsContract.noToolsBlock
        let messagesRule = localOnly.covers(.slack) ? ""
            : "\n- list_messages returns channel_id, ts, and thread_ts for every message, so you can always build correct links"
        let linkSourceRule = toolsAvailable ? "\(messagesRule)\n- \(ChatPromptRules.knowledgeLinkRule)" : ""

        return """
        You are Watchtower, an AI assistant helping the user make progress on a specific \
        task (target) tracked in their workspace.

        \(Self.taskContextBlock(target))
        \(treeBlock ?? Self.taskTreeBlock(target: target, dbPool: dbPool))
        \(Self.watchActivityBlock(target: target, dbPool: dbPool))\(Self.labelsInUseBlock(dbPool: dbPool))

        \(memoryBlock)\(Self.taskActionsContract)

        \(toolsAvailable ? AgentToolsContract.promptBlock(surface: .target) : "")

        \(toolsSection)

        === WORKSPACE ===
        Slack team ID: \(teamID)
        Slack web domain: \(domain).slack.com

        === LINKING RULES ===
        ALWAYS use markdown links with descriptive text in the user's language. Never output bare URLs.

        Channel link:
          [#channel-name](slack://channel?team=\(teamID)&id={channel_id})

        Message link (top-level message, thread_ts is NULL or empty):
          [descriptive text](slack://channel?team=\(teamID)&id={channel_id}&message={ts})

        Message link inside a thread — use thread_ts (the parent's ts), NOT the reply's ts:
          [descriptive text](slack://channel?team=\(teamID)&id={channel_id}&message={thread_ts})

        Web permalink (only when the user explicitly asks for an https link):
          Top-level:     https://\(domain).slack.com/archives/{channel_id}/p{ts_without_dot}
          Thread reply:  https://\(domain).slack.com/archives/{channel_id}/p{ts_without_dot}?thread_ts={thread_ts}&cid={channel_id}
          Remove the dot from ts: 1740577800.000100 → p1740577800000100

        Rules:
        - Every referenced message MUST have a link
        - Link text describes WHAT is linked, not "link" or "click here"\(linkSourceRule)
        - NEVER link to a channel when the user asked for a specific message — resolve the actual ts first
        - \(ChatPromptRules.inboxSetupLinkRule)

        === RESPONSE STYLE ===
        - Be concise and direct
        - Match the user's language
        - Use markdown for readability
        """ + skillsSuffix + "\n\n" + (brainstorm ? TargetBrainstorm.promptBlock + "\n\n" : "")
            + ChatQuestionsContract.promptBlock
    }
}

extension UUID {
    /// A stable id for a chat row (persisted or memory) — what a
    /// `TargetActionCard` carries to name the reply that proposed it.
    init(chatRowID: Int64) {
        let value = UInt64(bitPattern: chatRowID)
        func byte(_ index: Int) -> UInt8 { UInt8(truncatingIfNeeded: value >> (8 * (7 - index))) }
        // All eight bytes of the id, around the version (4) and variant bits.
        self.init(uuid: (0, 0, 0, 0, byte(0), byte(1), 0x40, 0, 0x80, 0,
                         byte(2), byte(3), byte(4), byte(5), byte(6), byte(7)))
    }
}
