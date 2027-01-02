import ChatWire
import Foundation
import Observation
import WatchtowerChatText

/// One embedded chat's turns: `watchtower ai query` per turn through
/// `AIServiceProtocol`, the streamed text in an isolated `LiveTurn` (only the
/// live row re-renders), rows in an `EmbeddedChatStore`. Owned by
/// `EmbeddedChatCenter`, never by a view, so a turn keeps streaming and
/// persisting when its screen goes away.
///
/// Turn order (spec §4): the owner row and the reply's `partial` placeholder
/// are written before the process starts; text is flushed at most once per
/// `flushInterval`; the turn ends exactly once — `complete` (then
/// `spec.postTurn`), `partial` (Stop, quit) or `error` (with the real text).
/// A store write that fails during a turn fails the turn (a failed write of
/// a notice after a saved reply only raises the banner).
///
/// Every store write is queued (`writes`), in the order it was asked for,
/// and awaits the writer off the main thread (board #670): a turn's rows
/// are written before its process starts (`isStarting` meanwhile — the
/// composer takes no second send and nothing can stop it yet), and an ended
/// turn stays live, no longer stoppable, until its final state landed
/// (`isFinishing`).
///
/// Follow-up prompts (an approved action's outcome) wait while a turn is
/// busy and run after it completes. Those waiting behind a stopped turn ride
/// the next owner turn or follow-up; after a failed turn (its own carried
/// follow-ups included), Retry or the next owner turn.
/// They are never dropped while the engine lives.
///
/// A composer message sent while a turn is busy waits (`waiting`) and goes as
/// its own turn after a complete reply, one per turn; anything else ends the
/// wait and puts every one of them back into the composer.
@MainActor
@Observable
package final class EmbeddedChatEngine {
    package static let flushInterval: TimeInterval = 1
    package static let emptyReplyMessage = "The assistant returned no text."

    package enum TurnOutcome: Equatable {
        case completed(messageID: Int64, result: ChatPostTurnResult)
        case stopped(messageID: Int64)
        case failed(messageID: Int64, message: String)
        /// The turn never started: its rows could not be written (the text
        /// went back to the composer).
        case notStarted(message: String)
    }

    /// Replaced by `EmbeddedChatCenter.engine(for:)` whenever a surface asks
    /// again, so the prompt and postTurn closures always see that surface's
    /// current state (its key never changes).
    @ObservationIgnored package private(set) var spec: ChatSurfaceSpec
    /// Finished rows plus the running reply's placeholder (the view swaps
    /// that one for `LiveAssistantRow`). Never touched by a delta.
    package private(set) var messages: [ChatThreadItem] = []
    package private(set) var liveTurn: LiveTurn?
    /// The provider the running turn actually ran on, once the engine's `.routing` event names it (a quota fallback
    /// may differ from the proposal); nil before that and between turns.
    package private(set) var routedProvider: String?
    /// The owner text of a turn waiting for a free slot; nil when none (or
    /// when the waiting turn is a follow-up with no owner text).
    package private(set) var queuedText: String?
    package private(set) var isQueued = false
    /// The composer's messages sent while a turn ran, oldest first: one goes after each complete reply.
    package private(set) var waiting: [EmbeddedWaitingMessage] = []
    /// The queued turn waits for the surface's hold to end (`park`), not for a slot in the gate.
    private var parked = false
    /// Survives navigation along with the engine.
    package var draft = ""
    /// The draft as the text field binds it: a change through here is the reader's typing.
    package var typedDraft: String {
        get { draft }
        set {
            if newValue != draft { edits += 1 }
            draft = newValue
        }
    }
    /// How many times the reader changed the text by hand, for the feed (`ChatReaderSignals`).
    package private(set) var edits = 0
    /// The reader's presses that send, for the feed: each counts once, as it is made, also when its turn waits. A turn
    /// that starts by itself is none, a waiting one included: the reader may be reading above the end by then.
    package private(set) var ownSends = 0
    /// The number of the newest owner message this engine took, counted at the press: one that waits is older than
    /// one sent after it, whenever they start. Words back in the field get a new number when they are sent again.
    @ObservationIgnored package private(set) var lastOwnerMessage = 0
    /// The quoted passages waiting for the next owner message (#3014 C1): they join it through
    /// `ChatQuoteReply.compose` and go once that turn started, so a refused send keeps them.
    package private(set) var quotes: [ChatQuoteDraft] = []
    /// The owner message the composer edits (`spec.branches`, #3014 D7b): the next Send replaces it (`--edit`) with
    /// the draft. Cleared once that turn started, or by Cancel.
    package private(set) var editing: Int64?
    /// A failure not tied to a row (history load, a send that could not be
    /// saved, a deleted context). Cleared by the next turn that completes.
    package private(set) var bannerError: String?
    /// What `postTurn` made of each completed reply, for the view's slots.
    package private(set) var postTurnResults: [Int64: ChatPostTurnResult] = [:]
    /// The latest turn failed on the provider's side: Retry may rerun it.
    package private(set) var canRetry = false
    /// Another process runs a turn in this conversation now (the Inbox Tune
    /// chat's turn lock, probed by its panel): no Retry is offered, so a
    /// reply that still streams elsewhere is never called stopped early.
    package private(set) var turnHeldElsewhere = false
    package private(set) var reviewedMessageID: Int64?
    package private(set) var reviewedActions: [AgentAction] = []

    /// Read existing receipts only. This never acquires a stream slot or sends a prompt.
    package func reviewActions(messageID: Int64) {
        guard let message = messages.first(where: { $0.id == messageID })?.message else { return }
        do {
            reviewedActions = try store.actions(turnID: message.turnID)
            reviewedMessageID = messageID
        } catch { report(error, prefix: "Couldn't load existing actions") }
    }

    /// The conversation's approval cards, for a surface whose feed draws them (`ChatSurfaceSpec.feedDrawsActionCards`):
    /// read again at each tool step's start and each turn's end (the rows are written by the turn's subprocess, which
    /// the feed's observation cannot see) and on the feed's own poll; stopped at `shutdown`. Nil for any other chat.
    package private(set) var actionFeed: AgentActionFeed?

    /// Starts `feed` on this chat's conversation; a memory chat has none, so it holds no feed.
    package func attach(actionFeed feed: AgentActionFeed) {
        guard let conversationID = spec.key.conversationID else { return }
        actionFeed?.stop()
        actionFeed = feed
        feed.start(conversationID: conversationID)
    }

    @ObservationIgnored package var onTurnFinished: ((TurnOutcome) -> Void)?
    /// The draft's files, when the surface takes them (`ChatSurfaceSpec.attachments`;
    /// the app sets it once, right after making the engine).
    @ObservationIgnored package var attachmentTray: (any EmbeddedAttachmentTray)?
    /// A turn will not come: a queued turn was withdrawn before it started
    /// (Stop, the quit, a shutdown), or the center let the engine go. No
    /// `onTurnFinished` follows for it; a waiter for the next outcome ends here.
    @ObservationIgnored package var onTurnDropped: (() -> Void)?
    /// A message was queued with no turn running here: no turn's end sends it, so each surface that watches the
    /// conversation's lock looks now and keeps looking.
    @ObservationIgnored package var onWaitingWhileIdle: (() -> Void)?
    /// A new owner message is on disk (text, conversation id, message id), for
    /// a database chat whose spec carries the owner's instructions; remember
    /// in place hangs here. Never awaited: it cannot delay the turn.
    @ObservationIgnored package var onOwnerMessageStored: ((String, Int64, Int64) -> Void)?
    /// Each tool step's start and end of the running turn, as it streams
    /// (the connect assistant watches the browser's tool results here).
    @ObservationIgnored package var onToolEvent: ((StreamEvent) -> Void)?
    /// The owner's Stop ended a turn, with its turn id (a random UUID, also
    /// the reply row's `turn_id`) — never the quit (`finishAsPartial`) or a
    /// shutdown, which store the same `partial` row. Opt-in: only a surface
    /// that must tell the two apart after a restart sets it (the "Not
    /// clear?" chat, ask #1849).
    @ObservationIgnored package var onOwnerStop: ((String) -> Void)?
    /// False: no waiting message may start a turn now, because the surface shows neither the composer nor the queue;
    /// they come back to the composer instead. Asked as the message leaves the queue, and again when its turn starts
    /// after a wait for a slot or a hold. Nil: they always may. A press and the feed's Retry never ask.
    @ObservationIgnored package var sendsWaiting: (() -> Bool)?
    /// Words came back to `draft` (a message that did not go, or Edit on a waiting one): a surface whose field is not
    /// `draft` moves them into its own, in the same step. Not on a quit or a shutdown: the mirror has them then.
    @ObservationIgnored package var onDraftReturned: (() -> Void)?
    /// The latest failed turn's classified failure (its code survives here,
    /// `TurnOutcome.failed` carries only the text). Set before that turn's
    /// `onTurnFinished`.
    @ObservationIgnored package private(set) var lastFailure: EmbeddedChatErrorClassifier.Failure?

    package var isStreaming: Bool { liveTurn != nil }
    /// The turn ended and its final state is being written — for a reply
    /// that streamed to its end, `postTurn` acts on it first (board #670: an
    /// action surface's writes await the writer). Nothing can stop it any
    /// more — Stop is disabled — and it ends by itself once its writes
    /// landed (`finished()`).
    package var isFinishing: Bool { finishing != nil }
    /// `postTurn` is acting on a reply that streamed to its end: the
    /// composer says its changes are being applied.
    package private(set) var isApplyingChanges = false
    /// The turn's end being written (and its `postTurn`).
    private var finishing: Task<Void, Never>?
    /// A turn's rows are being written; its process starts once they landed.
    package private(set) var isStarting = false
    /// The owner's message shown at once while its turn starts (a database
    /// chat's run writes the row; mobile Inbox spec §8: the bubble never
    /// waits for the write). Nil once the row is on disk or the start failed.
    package private(set) var pendingOwnerText: String?
    /// The last turn to start was a hidden one (no owner text) and it could
    /// not start: nothing was sent and no row holds it. Cleared when the
    /// next turn starts. Only reports; no chat's behaviour reads it.
    package private(set) var hiddenTurnNotStarted = false
    package var isBusy: Bool { isStreaming || isQueued || isStarting }
    /// Busy, or holding follow-ups or the owner's messages for a later turn —
    /// the center keeps such an engine even when no view has shown it for a while.
    package var hasPendingWork: Bool { isBusy || !queuedFollowUps.isEmpty || !waiting.isEmpty }
    /// Files attached for the next owner turn (or attaching): the tray holds them in memory only, so the idle sweep
    /// keeps the engine (#3001).
    package var holdsFiles: Bool {
        guard let tray = attachmentTray else { return false }
        return tray.isBusy || !tray.sendableIDs.isEmpty
    }

    /// Words, quotes or files the composer holds and nobody sent. No work, but whoever lets idle chats go keeps the engine.
    package var hasUnsentInput: Bool { holdsFiles || !quotes.isEmpty || !draft.allSatisfy(\.isWhitespace) }

    @ObservationIgnored private let store: EmbeddedChatStore
    @ObservationIgnored private let aiService: any AIServiceProtocol
    @ObservationIgnored private let gate: EmbeddedStreamGate
    @ObservationIgnored private let draftMirror: EmbeddedDraftMirror?
    /// The configured provider, read when each turn starts (the owner may
    /// switch it in Settings while a cached engine lives on); a turn's own
    /// `--provider` (`ChatRunOptions.provider`) wins over it.
    @ObservationIgnored private let currentProvider: @MainActor () -> String?
    /// What stays on this Mac, read when each turn starts.
    @ObservationIgnored private let localOnly: @MainActor () -> LocalOnlySettings
    @ObservationIgnored private let inactivityTimeout: TimeInterval
    @ObservationIgnored private let clock: () -> Date
    /// The history could not be read: sending would replay a wrong one, so
    /// a send first retries the load.
    @ObservationIgnored private var loadFailed = false
    @ObservationIgnored private var streamTask: Task<Void, Never>?
    @ObservationIgnored private var watchdog: Task<Void, Never>?
    @ObservationIgnored private var running: RunningTurn?
    @ObservationIgnored private var pending: TurnRequest?
    /// The turn being started (`isStarting`).
    @ObservationIgnored private var starting: TurnRequest?
    @ObservationIgnored private var lastRequest: TurnRequest?
    /// The reply row of the latest turn this engine started itself: the Tune
    /// panel tells its own held lock (its child exiting after a Stop) from
    /// another process's. Never a reply this engine only offers to Retry.
    @ObservationIgnored package private(set) var ownReplyID: Int64?
    /// The reply the current Retry reruns (this engine's own failed turn,
    /// or a stored reply it offers): a newer reply drops that Retry, and a
    /// composed Retry names it to the CLI (`--expect-reply`).
    @ObservationIgnored private var retryReplyID: Int64?
    /// What the latest failed turn had already applied; a Retry hands it to
    /// the surface. Lives here, not on a surface controller, because the
    /// engine (and its Retry) outlives the screen that made it.
    @ObservationIgnored private var appliedBeforeFailure: [ChatAppliedChange] = []
    @ObservationIgnored private var queuedFollowUps: [String] = []
    /// The latest turn ended in an error: new follow-ups wait for Retry or
    /// the next owner turn instead of running on the session that failed.
    @ObservationIgnored private var lastTurnFailed = false
    /// Set by `shutdown(quietly: true)`: a deleted context's "not found"
    /// writes have no screen to go to.
    @ObservationIgnored private var isQuiet = false
    /// Every store write, one after another in the order asked for.
    @ObservationIgnored private let writes = SerialWrites()
    /// The rows of the turn being started (`isStarting`).
    @ObservationIgnored private var startTask: Task<Void, Never>?
    /// A quit or a shutdown arrived while the turn's rows were written: the
    /// turn ends as stopped once they landed, and is never sent.
    @ObservationIgnored private var stopBeforeStart = false
    /// The owner's Stop was among those (`onOwnerStop` once the row is known).
    @ObservationIgnored private var ownerStopBeforeStart = false
    /// The app is quitting: a turn that ends from here on (its end awaits
    /// the writer, board #670) starts no follow-up turn.
    @ObservationIgnored private var isQuitting = false
    /// The owner text of the turn a quit kept from starting: it leads the texts that come back after the restart.
    @ObservationIgnored private var leftAtQuit: String?
    /// The center let go of the engine: a chat opened again has its own, which writes the mirror from then on.
    @ObservationIgnored private var isShutDown = false
    /// What the draft mirror holds for this chat, as this engine last wrote it.
    @ObservationIgnored private var mirrored: String?
    /// The draft as it was when an edit began: Cancel puts it back, and so does a started edit.
    @ObservationIgnored private var draftBeforeEdit = ""
    /// The quote batch as it was when an edit began, set aside with `draftBeforeEdit`: the edit never carries the
    /// follow-up's quotes, and they come back with its text.
    @ObservationIgnored private var quotesBeforeEdit: [ChatQuoteDraft] = []
    /// Every reply of a branching chat, on any branch, from the last read (nil for a flat chat): Retry follows the
    /// CLI's `--expect-reply` rule, which compares against the newest reply of the whole chat.
    @ObservationIgnored private var chatReplies: [ChatMessageRecord]?

    private struct TurnRequest {
        let slot = UUID()
        /// The owner row to write; nil for follow-ups, hidden prompts and retries.
        let ownerText: String?
        /// The owner's (or a hidden) prompt; nil for a follow-ups-only turn.
        let basePrompt: String?
        /// Follow-up prompts sent ahead of `basePrompt`, given back to the
        /// queue if the turn never starts or does not complete.
        let carriedFollowUps: [String]
        let previousOwnerMessageAt: Date?
        /// A Retry's `ChatTurnInput.alreadyApplied`; empty for every other turn.
        var alreadyApplied: [ChatAppliedChange] = []
        /// A composing surface's Retry: the reply it reruns, which must still
        /// be the newest when the turn starts (it may wait for a slot); the
        /// child checks it again under the turn lock (`--expect-reply`).
        var retriesReplyID: Int64?
        /// The draft's files an owner turn carries (`--attachment`), taken
        /// from the tray at Send; its chips go once the turn started.
        var attachmentIDs: [Int64] = []
        /// The retried owner message holds files (#3014 A1): a Retry with no
        /// text still runs, and the process copies the owner's text and files
        /// server side (no `--attachment` on the Retry's argv).
        var retriesFiles = false
        /// What the owner typed, quotes left out: what a refused send or a cancel gives back to the draft (the
        /// quotes stay in the batch). Nil: the whole `ownerText`. A queued send's draft mirror is the opposite: it
        /// saves the composed text, quotes included, because the batch is memory only and a restart loses it.
        var typedText: String?
        /// The quotes this turn folded into its text; they leave the batch once it started.
        var quoteIDs: [UUID] = []
        /// The waiting message this turn sends: its quotes and files stay out of the composer, and come back to it if
        /// the turn never starts.
        var waited: EmbeddedWaitingMessage?
        /// `ChatTurnInput.ownerMessage`.
        var ownerMessage: Int?
        /// The owner message this turn replaces with `ownerText` (`--edit`, #3014 D4b); nil for a plain send.
        var editsMessageID: Int64?
        /// The reply this turn replaces with a new one under the same owner (`--regenerate`); no owner row.
        var regeneratesReplyID: Int64?
        /// The app wrote `ownerText` (`send(appWritten:)`): it never goes to the draft or the draft's mirror.
        var isAppWritten = false

        /// The owner's words to keep while nothing has stored them.
        var unsentText: String? { isAppWritten ? nil : ownerText }

        /// An edit or a regenerate: the CLI checks its target is on the active path.
        var isForm: Bool { editsMessageID != nil || regeneratesReplyID != nil }

        /// Something to send: text, or files a Retry resends.
        var hasContent: Bool { !promptText.isEmpty || retriesFiles }

        var promptText: String {
            let carried = carriedFollowUps.joined(separator: "\n")
            guard let basePrompt else { return carried }
            return carried.isEmpty ? basePrompt : "\(carried)\n\n\(basePrompt)"
        }
    }

    private struct RunningTurn {
        let request: TurnRequest
        let turn: LiveTurn
        var lastFlush: Date
        var lastEvent: Date
        /// The banner shown when the turn began: a completed turn clears it.
        let bannerAtBegin: String?
        var stopRequested = false
        /// The turn's process sent a `save_error`: its banner stays past the
        /// turn's end even when the sentence equals `bannerAtBegin` (the same
        /// failure on two turns in a row).
        var raisedSaveError = false
        var failure: EmbeddedChatErrorClassifier.Failure?
        /// The reply's text when its latest tool step started: what follows
        /// it is `ChatPostTurnInput.finalText`.
        var textAtLastStep = ""
        /// The turn's process ran with a tool mode, so its tool calls may
        /// have recorded actions (`StreamCursor.hadToolMode`); it lives and
        /// ends with the turn.
        var hadToolMode = false
        /// The watchdog last found the child waiting on the owner's card:
        /// once the card is answered the turn gets a fresh interval. Any
        /// stream event clears it.
        var waitedOnCard = false
    }

    package init(
        spec: ChatSurfaceSpec,
        store: EmbeddedChatStore,
        aiService: any AIServiceProtocol,
        gate: EmbeddedStreamGate,
        draftMirror: EmbeddedDraftMirror? = nil,
        provider: String? = nil,
        // Overrides `provider`: the configured provider as of each turn.
        currentProvider: (@MainActor () -> String?)? = nil,
        localOnly: @escaping @MainActor () -> LocalOnlySettings = { .current() },
        // A turn that streams nothing this long ends as an error, so a hung
        // `ai query` cannot hold one of the app-wide slots for good.
        inactivityTimeout: TimeInterval = 600,
        clock: @escaping () -> Date = Date.init
    ) {
        self.spec = spec
        self.store = store
        self.aiService = aiService
        self.gate = gate
        self.draftMirror = draftMirror
        self.currentProvider = currentProvider ?? { provider }
        self.localOnly = localOnly
        self.inactivityTimeout = inactivityTimeout
        self.clock = clock
        loadHistory()
        if let restored = draftMirror?.restore(for: spec.key) {
            // Back in the composer: from here on it is an ordinary draft.
            draft = restored
            mirrored = restored
            syncMirror()
        }
    }

    // MARK: - Commands

    /// Sends the composer's text as an owner turn. Returns false (and keeps
    /// the text) when the text is empty or the history could not be read;
    /// true once the turn was handed on — it may still be queued, or fail to
    /// save, in which case the text comes back to the draft. While a turn is
    /// busy the message waits for it (`waiting`); an edit, and a text the app
    /// wrote (`queues` false), are refused. `pressed`: false for a turn the
    /// app starts by itself (`ownSends`).
    @discardableResult
    package func sendDraft(pressed: Bool = true, queues: Bool = true) -> Bool {
        let text = draft
        draft = ""
        guard send(text, withQuotes: true, edits: editing, pressed: pressed, queues: queues) else {
            draft = text
            return false
        }
        return true
    }

    /// Adds a quoted passage of a reply ("Quote"): it goes with the next message. A blank passage is no quote.
    package func addQuote(_ passage: String) {
        let trimmed = passage.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        quotes.append(ChatQuoteDraft(quote: trimmed, comment: ""))
    }

    /// The turn handed on and not started yet: its quotes and files are still in the batch and the tray, but they are
    /// no later message's.
    private var unstarted: TurnRequest? { pending ?? starting }

    private func isTakenQuote(_ id: UUID) -> Bool { unstarted?.quoteIDs.contains(id) ?? false }

    /// The turn took its quotes; one added while it started stays for the next message.
    private func dropSentQuotes(_ request: TurnRequest) {
        quotes.removeAll { request.quoteIDs.contains($0.id) }
    }

    /// The quotes the composer shows and edits: the batch minus those a turn not started yet already carries
    /// (they are read-only until that turn starts or the owner cancels it).
    package var visibleQuotes: [ChatQuoteDraft] {
        guard isQueued || isStarting, let taken = unstarted?.quoteIDs else { return quotes }
        return quotes.filter { !taken.contains($0.id) }
    }

    /// The attached files the next message would take: those of the tray minus a turn's that has not started yet.
    package var unclaimedFileIDs: [Int64] {
        let files = attachmentTray?.sendableIDs ?? []
        guard isQueued || isStarting, let taken = unstarted?.attachmentIDs else { return files }
        return files.filter { !taken.contains($0) }
    }

    package func removeQuote(id: UUID) {
        guard !isTakenQuote(id) else { return }
        quotes.removeAll { $0.id == id }
    }

    package func editQuoteComment(id: UUID, comment: String) {
        guard !isTakenQuote(id) else { return }
        guard let index = quotes.firstIndex(where: { $0.id == id }) else { return }
        quotes[index].comment = comment
    }

    /// An owner turn. Ignored while a turn is busy, unless it `queues` (`sendDraft` only). Blank text goes only with
    /// files, on a surface that sends a message of files only
    /// (`ChatSurfaceSpec.filesNeedText` false, #3014 B1): its owner row is
    /// stored with empty text, as the main chat stores one. `edits`: the owner message the draft replaces (the
    /// composer's edit, `sendDraft` only — a question card's answer is a new message even mid-edit).
    /// `pressed`: false for a turn the app starts by itself (`ownSends`). `appWritten`: the text is the app's, not the
    /// owner's: it does not come back to the draft if the turn never starts. Not for a send that `queues` or takes
    /// quotes: those paths do not carry it, and the one caller uses neither.
    @discardableResult
    package func send(
        _ text: String,
        withQuotes: Bool = false,
        edits: Int64? = nil,
        pressed: Bool = true,
        queues: Bool = false,
        appWritten: Bool = false
    ) -> Bool {
        var trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        let typed = trimmed
        let taken = withQuotes ? visibleQuotes : []
        // The quotes lead the typed words, as in the main chat; quotes alone make a message.
        if !taken.isEmpty, let composed = ChatQuoteReply.compose(quotes: taken, typed: trimmed) { trimmed = composed }
        // An edit of a message with files may drop its words: the CLI sends that message's files again, so they are
        // never added to `--attachment` (#3014 D7b).
        let editKeeps = edits != nil && edits == editing && editKeepsFiles
        let files = unclaimedFileIDs
        let filesOnly = !spec.filesNeedText && (!files.isEmpty || editKeeps)
        // A file still attaching or being removed would be missed or sent
        // discarded: the send waits for the tray.
        // A turn run elsewhere holds the conversation too: what the owner types waits for it, anything else goes and
        // the lock decides.
        let waits = isBusy || !waiting.isEmpty || (queues && edits == nil && turnHeldElsewhere)
        guard !trimmed.isEmpty || filesOnly, !waits || (queues && edits == nil && !isQuitting),
              attachmentTray?.isBusy != true, !spec.holdsTurns(), historyLoaded() else { return false }
        if waits {
            lastOwnerMessage += 1
            enqueue(EmbeddedWaitingMessage(typed: typed, text: trimmed, quotes: taken, attachmentIDs: files,
                                           number: lastOwnerMessage))
            return true
        }
        guard spec.willSend(trimmed) else { return false }
        lastOwnerMessage += 1
        var request = TurnRequest(ownerText: trimmed, basePrompt: trimmed, carriedFollowUps: takeFollowUps(),
                                  previousOwnerMessageAt: previousOwnerMessageAt)
        request.ownerMessage = lastOwnerMessage
        request.attachmentIDs = files
        request.editsMessageID = edits
        request.isAppWritten = appWritten
        // A Retry of a blank edit reruns its new message, whose files the CLI copied: it has content.
        request.retriesFiles = editKeeps && trimmed.isEmpty
        if !taken.isEmpty {
            request.typedText = typed
            request.quoteIDs = taken.map(\.id)
        }
        start(request, pressed: pressed)
        return true
    }

    private var previousOwnerMessageAt: Date? { messages.last { $0.message.isUser }?.message.createdDate }

    /// A turn the owner did not type (an approved action's outcome): the
    /// optional notice is shown first as a system row; while a turn is busy
    /// the prompt waits for it to complete, and while messages wait it goes with the first of them.
    package func sendFollowUp(prompt: String, notice: String? = nil) {
        if let notice { queueRow(role: "system", text: notice) }
        queuedFollowUps.append(prompt)
        // After a failed turn the follow-ups wait for Retry or the next owner turn.
        guard !isBusy, waiting.isEmpty, !lastTurnFailed, historyLoaded() else { return }
        startFollowUps()
    }

    /// A turn with no visible owner row (onboarding's opening prompt). Ignored while a turn is busy or messages wait.
    package func sendHidden(_ prompt: String) {
        guard !isBusy, waiting.isEmpty, historyLoaded() else { return }
        start(TurnRequest(ownerText: nil, basePrompt: prompt, carriedFollowUps: [], previousOwnerMessageAt: nil))
    }

    /// A scripted row with no AI call (a questionnaire bubble, a greeting).
    package func appendLocal(role: String, text: String) {
        queueRow(role: role, text: text)
    }

    /// Stops the running turn (its text stays, as `partial`) or withdraws a
    /// queued one (its text goes back to the composer). A turn whose rows are
    /// being written, or whose end is, cannot be stopped (the composer's
    /// Stop is disabled meanwhile). Messages waiting behind it come back to
    /// the composer with its end, or now when it is ending already.
    package func stop() {
        if isQueued {
            cancelQueued()
            return
        }
        if isStarting {
            // Its rows are being written: the turn ends as stopped once they
            // landed (the owner's message stays with a `partial` reply).
            stopBeforeStart = true
            ownerStopBeforeStart = true
            return
        }
        guard let current = running else {
            returnToComposer()
            return
        }
        onOwnerStop?(current.turn.turnID)
        running?.stopRequested = true
        endRunningTurn()
    }

    package func cancelQueued() {
        guard let request = withdrawQueued() else { return }
        returnToComposer(request)
    }

    // MARK: - Unsent texts across a restart

    /// The one writer of this chat's draft mirror: the texts nothing has stored yet, in the order they go (the turn
    /// not started, then what waits), or a clear when there are none. Called after each change is whole, never between
    /// a message leaving `waiting` and its turn, so no write misses it.
    private func syncMirror() {
        guard !isShutDown else { return }
        writeMirror([unstarted?.unsentText ?? leftAtQuit] + waiting.map(\.text))
    }

    private func writeMirror(_ texts: [String?]) {
        let text = Self.joined(savable(texts.compactMap { $0 }))
        guard let draftMirror, text != mirrored ?? "" else { return }
        mirrored = text.isEmpty ? nil : text
        if text.isEmpty { draftMirror.clear(for: spec.key) } else { draftMirror.save(text, for: spec.key) }
    }

    /// The texts one mirror write can carry; the queue in memory keeps them all.
    private func savable(_ texts: [String]) -> [String] {
        let saved = EmbeddedDraftLimit.leading(texts)
        if draftMirror != nil, saved.count < texts.count {
            // Ids only: a context id may be a folder path or a branch name (`files-outside-db.md`).
            let chat = spec.key.conversationID.map(String.init) ?? "-"
            NSLog("EmbeddedChatEngine[%@, conversation %@]: %d unsent message(s) are too long to save: a restart would lose them",
                  spec.key.contextType, chat, texts.count - saved.count)
        }
        return saved
    }

    /// The center lets go of the engine, and the composer with it: what was not sent stays in the mirror for the
    /// chat's next engine. A turn whose rows are being written is left out (`keepRefused` adds it if it is refused).
    /// A deleted context keeps nothing.
    private func leaveMirror() {
        guard !isShutDown else { return }
        writeMirror(isQuiet ? [] : [pending?.unsentText ?? leftAtQuit] + waiting.map(\.text))
        isShutDown = true
    }

    /// The turn that was starting as the center let go was refused: its text goes ahead of what the mirror holds now.
    private func keepRefused(_ request: TurnRequest) {
        guard isShutDown, !isQuiet, let draftMirror, let text = request.unsentText, !text.isEmpty else { return }
        let texts = savable([text, draftMirror.restore(for: spec.key) ?? ""])
        guard !texts.isEmpty else { return }
        draftMirror.save(Self.joined(texts), for: spec.key)
    }

    // MARK: - Waiting messages

    /// The owner's press while a turn is busy: the message takes its quotes and files out of the composer.
    private func enqueue(_ message: EmbeddedWaitingMessage) {
        ownSends += 1
        quotes.removeAll { quote in message.quotes.contains { $0.id == quote.id } }
        if !message.attachmentIDs.isEmpty { attachmentTray?.setAside(message.attachmentIDs) }
        waiting.append(message)
        syncMirror()
        if !isBusy { onWaitingWhileIdle?() }
    }

    /// Drops a waiting message, its files included.
    package func removeWaiting(id: UUID) {
        guard let index = waiting.firstIndex(where: { $0.id == id }) else { return }
        let message = waiting.remove(at: index)
        if !message.attachmentIDs.isEmpty { attachmentTray?.discardAside(message.attachmentIDs) }
        syncMirror()
    }

    /// Takes a waiting message back into the composer, ahead of what is typed there.
    package func editWaiting(id: UUID) {
        guard let index = waiting.firstIndex(where: { $0.id == id }) else { return }
        putBack([waiting.remove(at: index)], behind: unstarted)
        syncMirror()
        tellReturned()
    }

    /// Sends the first waiting message, with the follow-ups collected meanwhile. The surface's own check runs now, as
    /// `send` runs it at a press; refused, every waiting message comes back to the composer.
    private func sendNextWaiting() {
        guard !isBusy, !isQuitting, !turnHeldElsewhere, let head = waiting.first else { return }
        guard sendsWaiting?() ?? true, historyLoaded(), spec.willSend(head.text) else {
            returnToComposer()
            return
        }
        waiting.removeFirst()
        var request = TurnRequest(ownerText: head.text, basePrompt: head.text, carriedFollowUps: takeFollowUps(),
                                  previousOwnerMessageAt: previousOwnerMessageAt)
        request.attachmentIDs = head.attachmentIDs
        request.waited = head
        request.ownerMessage = head.number
        start(request)
    }

    /// The surface hides its composer: what waits goes back to the draft, unsent. A running turn goes on.
    package func returnWaiting() {
        guard !waiting.isEmpty else { return }
        returnToComposer()
    }

    /// A waiting message that lost the conversation's turn lock stays first: the surface that watches the lock sends it
    /// at its next look. Not once Stop or a quit came while it started, nor on a surface that watches no lock.
    private func staysWaiting(_ request: TurnRequest, after error: Error) -> EmbeddedWaitingMessage? {
        guard spec.compose != nil, !stopBeforeStart, !isQuitting, EmbeddedChatErrorClassifier.isBusy(error) else { return nil }
        return request.waited
    }

    /// What will not go now comes back to the composer, oldest first and ahead of what is typed there: the words of
    /// `request` (a turn that never started; its quotes and files never left, unless it had waited), then every
    /// waiting message. While quitting they stay where they are.
    private func returnToComposer(_ request: TurnRequest? = nil) {
        var messages = isQuitting ? [] : waiting
        if !isQuitting { waiting = [] }
        if let waited = request?.waited {
            messages.insert(waited, at: 0)
        } else if let request, let text = request.typedText ?? request.unsentText {
            if let edited = request.editsMessageID, edited == editing {
                draft = Self.joined([text, draft])
            } else {
                messages.insert(EmbeddedWaitingMessage(typed: text, text: text), at: 0)
            }
        }
        putBack(messages, behind: request ?? unstarted)
        syncMirror()
        tellReturned()
    }

    private func tellReturned() {
        if !isQuitting, !isShutDown { onDraftReturned?() }
    }

    /// `messages` go ahead of the composer's words, quotes and files, behind the quotes and files of `unsent` (still in
    /// the batch and the tray). During an edit the words and quotes join the draft it set aside, never the edit's own.
    private func putBack(_ messages: [EmbeddedWaitingMessage], behind unsent: TurnRequest?) {
        guard !messages.isEmpty else { return }
        let words = messages.map(\.typed)
        let returned = messages.flatMap(\.quotes)
        if editing == nil {
            draft = Self.joined(words + [draft])
            quotes = quotes.filter { unsent?.quoteIDs.contains($0.id) == true } + returned
                + quotes.filter { unsent?.quoteIDs.contains($0.id) != true }
        } else {
            draftBeforeEdit = Self.joined(words + [draftBeforeEdit])
            quotesBeforeEdit = returned + quotesBeforeEdit
        }
        let files = messages.flatMap(\.attachmentIDs)
        if !files.isEmpty { attachmentTray?.takeBack(files, behind: unsent?.attachmentIDs ?? []) }
    }

    /// The conversation goes on under another key: everything unsent in the composer as one text, quotes first, taken
    /// out of it. An open edit is dropped as Cancel drops it. Files stay behind.
    package func takeUnsentWords() -> String {
        cancelEditing()
        let typed = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        let words = quotes.isEmpty ? typed : ChatQuoteReply.compose(quotes: quotes, typed: typed) ?? typed
        draft = ""
        quotes = []
        return words
    }

    /// Words another engine held (`takeUnsentWords`), ahead of what is typed here.
    package func takeIn(_ words: String) {
        putBack([EmbeddedWaitingMessage(typed: words, text: words)], behind: unstarted)
        tellReturned()
    }

    private static func joined(_ words: [String]) -> String {
        words.filter { !$0.isEmpty }.joined(separator: "\n")
    }

    // MARK: - Branches (#3014 D7b)

    /// Starts editing an owner message of a branching chat: its words (quotes left out, as
    /// `ChatComposerModel.beginEditing`) go into the composer, and the draft typed so far waits for Cancel or the
    /// edit's start. Ignored while a turn is busy or messages wait, on a flat chat, or for a row that is no owner message.
    package func beginEditing(messageID: Int64) {
        guard spec.branches, !isBusy, waiting.isEmpty,
              let message = messages.first(where: { $0.id == messageID })?.message, message.isUser else { return }
        if editing == nil {
            draftBeforeEdit = draft
            quotesBeforeEdit = quotes
            quotes = []
        }
        editing = messageID
        draft = ChatOwnerText.displayParts(message.text).body
    }

    /// The message being edited holds files, which its new version keeps: a blank edit is a message too (the
    /// composer's Send and `send`'s guard read it). False when no edit is open, on a surface whose files need words.
    package var editKeepsFiles: Bool {
        guard let editing, !spec.filesNeedText else { return false }
        return messages.first { $0.id == editing }?.attachments.isEmpty == false
    }

    /// Leaves the edit (Cancel, Esc): the draft typed before it comes back. An edit still queued behind another turn
    /// is withdrawn with it, its words dropped as Cancel drops an edit not sent; one whose rows are being written
    /// goes on (Stop handles it).
    package func cancelEditing() {
        guard let edit = editing else { return }
        if pending?.editsMessageID == edit, withdrawQueued() != nil { syncMirror() }
        editing = nil
        draft = draftBeforeEdit
        draftBeforeEdit = ""
        restoreQuotesBeforeEdit()
    }

    /// The quotes set aside when the edit began come back with its text: ahead of any picked during the edit and not
    /// sent with it, or (`behind`, the edit's words became a new message) after them.
    private func restoreQuotesBeforeEdit(behind: Bool = false) {
        let kept = quotes.filter { quote in !quotesBeforeEdit.contains { $0.id == quote.id } }
        quotes = behind ? kept + quotesBeforeEdit : quotesBeforeEdit + kept
        quotesBeforeEdit = []
    }

    /// A new answer to the owner message above `replyID`, as its sibling (`--regenerate`): no owner row, the owner's
    /// files go again server side. Ignored while a turn is busy here or elsewhere or messages wait, on a flat chat, for a row that
    /// is no reply, or for a reply with no owner message above it. Offered on a failed or stopped reply too: on an
    /// older version it is the only rerun (Retry is the chat's newest reply's alone). Never for a reply the quota
    /// stopped (`quota_exhausted`, provider-fallback's no-replay contract: a resend could run its actions again on
    /// the reserve provider). The CLI refuses a reply off the active path (`stale_retry`, nothing written).
    package func regenerate(replyID: Int64) {
        guard spec.branches, !isBusy, waiting.isEmpty, !turnHeldElsewhere, !spec.holdsTurns(), historyLoaded(),
              let index = messages.firstIndex(where: { $0.id == replyID }),
              messages[index].message.isAssistant, !spec.isNote(messages[index].message),
              messages[index].message.errorCode != ChatErrorCode.quotaExhausted.rawValue else { return }
        // A reply with no owner message before it has nothing to answer again.
        guard let owner = messages[..<index].last(where: { $0.message.isUser })?.message else { return }
        // The surface's own check before a turn, as `send` runs it (the Watchman chat refreshes its tool access).
        guard spec.willSend(owner.text) else { return }
        var request = TurnRequest(ownerText: nil, basePrompt: owner.text, carriedFollowUps: [],
                                  previousOwnerMessageAt: nil)
        request.regeneratesReplyID = replyID
        // A Retry after a failed regenerate of a message of files only resends those files, as send's and Retry's.
        request.retriesFiles = holdsFiles(owner)
        start(request, pressed: true)
    }

    /// Shows another version (`chat.select_branch`) and reads the chat again. The daemon applies the select that
    /// commits last (this Mac's or the phone's); a turn running meanwhile keeps its own branch, so the switcher is
    /// off while one is busy here. A refusal (a version or the chat deleted meanwhile) is shown on the banner.
    package func selectBranch(messageID: Int64) async {
        // A waiting message was written under the version shown.
        guard spec.branches, !isBusy, waiting.isEmpty else { return }
        do {
            try await store.selectBranch(messageID: messageID)
        } catch {
            report(error, prefix: "Couldn't show that version")
            return
        }
        refresh()
    }

    /// Reruns the failed latest turn under a new reply row, with every
    /// follow-up waiting since; the owner row is never written twice.
    /// Ignored while messages wait: they go first.
    package func retry() {
        guard canRetry, !isBusy, waiting.isEmpty, !turnHeldElsewhere, !spec.holdsTurns(), let last = lastRequest,
              spec.mayContinue() else { return }
        var request = TurnRequest(ownerText: nil, basePrompt: last.basePrompt, carriedFollowUps: takeFollowUps(),
                                  previousOwnerMessageAt: last.previousOwnerMessageAt,
                                  alreadyApplied: appliedBeforeFailure,
                                  retriesReplyID: spec.compose == nil ? nil : retryReplyID)
        request.retriesFiles = last.retriesFiles || !last.attachmentIDs.isEmpty
        guard request.hasContent else { return }
        start(request, pressed: true)
    }

    /// A reopened chat whose latest reply ended `partial` or in an `error`
    /// before this engine ran a turn (spec 2026-11-24 "The first message"):
    /// Retry is offered for it when its error code is retryable (the
    /// engine's own rule: a `quota_exhausted` partial never replays,
    /// provider-fallback's no-replay contract), rerunning the nearest owner
    /// row before it, or `hiddenPrompt` when there is none (a hidden first
    /// turn). Nothing changes once a turn ran here, while one is busy, or
    /// when the latest reply completed.
    ///
    /// A `partial` with no code is offered Retry: the stored row cannot tell
    /// an app quit (`finishAsPartial`) from the owner's Stop — both are
    /// finished `partial` with no code.
    package func offerRetryOfStoredReply(hiddenPrompt: String) {
        guard !isBusy, !turnHeldElsewhere, lastRequest == nil, !canRetry, let last = messages.last?.message,
              last.isAssistant, isLastWrittenReply(last.id),
              last.status == "partial" || last.status == "error",
              ChatErrorPresentation.isRetryable(last.errorCode) else { return }
        let owner = messages.dropLast().last { $0.message.isUser }?.message
        lastRequest = TurnRequest(ownerText: nil, basePrompt: owner?.text ?? hiddenPrompt, carriedFollowUps: [],
                                  previousOwnerMessageAt: nil)
        lastRequest?.retriesFiles = holdsFiles(owner)
        retryReplyID = last.id
        canRetry = true
    }

    /// The chat's first turn, hidden (no owner row), started only when the
    /// history was read and holds no row and no turn is busy: a chat whose
    /// history could not be read never gets a first turn on top of replies
    /// it did not see. True when the turn was handed on.
    @discardableResult
    package func startFirstTurnIfEmpty(hidden prompt: String) -> Bool {
        guard !isBusy, waiting.isEmpty, historyLoaded(), messages.isEmpty else { return false }
        start(TurnRequest(ownerText: nil, basePrompt: prompt, carriedFollowUps: [], previousOwnerMessageAt: nil))
        return true
    }

    /// Returns once the turn being started has its rows written and its
    /// process started (or could not start): `isStreaming` then says which.
    package func started() async {
        await startTask?.value
    }

    /// Returns once a turn being started or finishing has ended, and every
    /// write queued so far landed: what a surface awaits before deleting the
    /// conversation under it, the quit, and tests.
    package func finished() async {
        await startTask?.value
        await finishing?.value
        await writes.idle()
    }

    /// Re-reads the rows (another surface or process wrote to the
    /// conversation). Skipped while this engine's own turn streams. A
    /// composing surface's Retry follows the newest stored reply
    /// (`retryFromNewestReply`).
    package func refresh() {
        guard !isStreaming else { return }
        refreshRows()
        retryFromNewestReply()
    }

    /// A composing surface (`spec.compose`) gets turns from another process
    /// too (the phone's, through the hub), so its Retry follows the newest
    /// stored reply (spec 2026-11-28, "The turn lock"):
    /// - a newer reply than this engine's latest turn's drops that turn's
    ///   Retry, which would resend the old text over the newer turn;
    /// - once no other process holds the turn, a newest reply that ended in
    ///   a retryable error offers Retry of the owner message before it.
    /// A completed, stopped or non-retryable reply offers none. Every other
    /// surface is untouched: rows others write (a target's brief run) leave
    /// its own Retry alone.
    package func retryFromNewestReply() {
        guard spec.compose != nil, !isBusy,
              let newest = newestReply?.message else { return }
        // A newer reply, or one written later with an earlier created_at
        // (the Retry's reply is no longer the last written), drops it.
        let retriedIsLastWritten = retryReplyID.map(isLastWrittenReply) ?? true
        let owner = messages.last { $0.message.isUser && $0.id < newest.id }?.message
        // A reply the CLI reruns only from the chat's last row (a check-in's) loses its Retry to any row after it,
        // a note too.
        let offLeaf = owner.map(spec.retryNeedsLeaf) == true && messages.last?.id != newest.id
        if newest.id != retryReplyID || !retriedIsLastWritten || offLeaf, lastRequest != nil || canRetry {
            lastRequest = nil
            canRetry = false
            appliedBeforeFailure = []
        }
        guard !turnHeldElsewhere, !canRetry, lastRequest == nil, !offLeaf, newest.status == "error",
              ChatErrorPresentation.isRetryable(newest.errorCode), isLastWrittenReply(newest.id),
              let owner else { return }
        lastRequest = TurnRequest(ownerText: nil, basePrompt: owner.text, carriedFollowUps: [],
                                  previousOwnerMessageAt: nil)
        lastRequest?.retriesFiles = holdsFiles(owner)
        retryReplyID = newest.id
        canRetry = true
    }

    /// A stored owner message of files only (no text) whose files a Retry
    /// resends; read only for an empty text, so a text message costs no read.
    /// A failed read offers a Retry that cannot send, as before.
    private func holdsFiles(_ owner: ChatMessageRecord?) -> Bool {
        guard let owner, owner.text.isEmpty, !spec.filesNeedText else { return false }
        do { return try store.hasFiles(messageID: owner.id) } catch {
            log("reading the retried message's files: \(error)")
            return false
        }
    }

    /// On a composing surface, the CLI's `--expect-reply` rule: a stored
    /// reply is retried only when it is both the newest in the chat's order
    /// (created_at, then id) and the last written (the highest reply id). A
    /// clock that went back otherwise offers a Retry the CLI can only
    /// refuse. A branching chat checks both against every reply of the chat, on any branch: a failed reply on an
    /// older version shown gets no Retry (Regenerate covers it). Every other surface keeps its rule.
    private func isLastWrittenReply(_ id: Int64) -> Bool {
        guard spec.compose != nil else { return true }
        let replies = (chatReplies ?? messages.map(\.message)).filter { $0.isAssistant && !spec.isNote($0) }
        guard id == replies.map(\.id).max() else { return false }
        guard chatReplies != nil else { return true }
        return id == replies.max { ($0.createdAt, $0.id) < ($1.createdAt, $1.id) }?.id
    }

    /// The turns of every row of the chat, on any branch: a proposal whose turn is none of them has no row yet and
    /// hangs under the newest reply (`AgentActionFeed.unattached`); one whose reply is on another version shown
    /// nowhere stays with that version (#3014 D7b), never an approval under this one. A flat chat's rows are all shown.
    package var chatTurnIDs: Set<String> {
        Set(messages.map(\.message.turnID)).union((chatReplies ?? []).map(\.turnID))
    }

    /// The newest reply in the chat's order; a note (`spec.isNote`) is none.
    package var newestReply: ChatThreadItem? {
        messages.last { $0.message.isAssistant && !spec.isNote($0.message) }
    }

    /// A Retry refused as stale (a newer reply landed while it waited, seen
    /// here or by the composed child under the turn lock, which then wrote
    /// nothing): it goes, and the chat is read again — the newest
    /// reply may offer its own Retry. The surface hears a turn that did not
    /// start, so it looks at the chat again too; a branching chat also shows
    /// the sentence on the banner, since the newer reply may be on a version not shown.
    private func dropStaleRetry() {
        log("dropping a Retry: \(EmbeddedChatErrorClassifier.staleRetryReason)")
        lastRequest = nil
        canRetry = false
        appliedBeforeFailure = []
        refreshRows()
        retryFromNewestReply()
        // A branching chat says why its Retry went: the newer reply may sit on a version not shown.
        if spec.branches { bannerError = EmbeddedChatErrorClassifier.staleRetrySentence }
        onTurnFinished?(.notStarted(message: EmbeddedChatErrorClassifier.staleRetrySentence))
    }

    /// Why a turn that never started was refused (its text is already back in the composer).
    private func refused(_ request: TurnRequest, error: Error) {
        if EmbeddedChatErrorClassifier.isStaleRetry(error), request.isForm {
            formOffThePath(request)
            return
        }
        if EmbeddedChatErrorClassifier.isStaleRetry(error) {
            dropStaleRetry()
            return
        }
        if EmbeddedChatErrorClassifier.isAttachmentMissing(error) {
            // A file of the draft was swept or discarded elsewhere:
            // nothing was written, the text is back, the turn's chips go
            // (one attached meanwhile stays) and the tray's line asks to
            // attach them again (#3001).
            log("send refused: \(EmbeddedChatErrorClassifier.attachmentMissingReason)")
            attachmentTray?.filesExpired(request.attachmentIDs)
            bannerError = nil
            onTurnFinished?(.notStarted(message: (error as? ChatSessionError)?.message ?? ""))
            return
        }
        if EmbeddedChatErrorClassifier.isBusy(error) {
            // Another device's turn holds the conversation (the Tune
            // chat's turn lock): nothing was written, the text is back.
            let failure = EmbeddedChatErrorClassifier.classify(error)
            log("send refused: \(EmbeddedChatErrorClassifier.busyReason)")
            bannerError = failure.message
            onTurnFinished?(.notStarted(message: failure.message))
            return
        }
        // Any other refusal before `started` reads as before: its sentence.
        let shown = (error as? ChatSessionError).map { ChatWriteError(sentence: $0.message) } ?? error
        report(shown, prefix: "Couldn't send")
        onTurnFinished?(.notStarted(message: "Couldn't send: \(shown.localizedDescription)"))
    }

    /// An edit or a regenerate refused because its message left the active path (another device picked a branch, a
    /// newer edit): nothing was written and the edit's text is already back in the composer. The edit ends — its
    /// message is no longer shown — so the text goes as a new message unless the owner edits again; the draft typed
    /// before the edit follows it. The chat is read again.
    private func formOffThePath(_ request: TurnRequest) {
        let sentence = request.editsMessageID != nil ? Self.editOffThePath : Self.regenerateOffThePath
        log("\(request.editsMessageID != nil ? "edit" : "regenerate") refused: off the active path")
        if request.editsMessageID != nil, editing == request.editsMessageID {
            editing = nil
            if !draftBeforeEdit.isEmpty { draft = draft.isEmpty ? draftBeforeEdit : "\(draft)\n\(draftBeforeEdit)" }
            draftBeforeEdit = ""
            restoreQuotesBeforeEdit(behind: true)
        }
        bannerError = sentence
        refreshRows()
        onTurnFinished?(.notStarted(message: sentence))
    }

    /// A started edit: the draft typed before it comes back, after anything typed meanwhile.
    private func endEdit() {
        editing = nil
        if !draftBeforeEdit.isEmpty { draft = draft.isEmpty ? draftBeforeEdit : "\(draftBeforeEdit)\n\(draft)" }
        draftBeforeEdit = ""
        restoreQuotesBeforeEdit()
    }

    package static let editOffThePath = "That message is no longer in the chat shown, so the edit was not sent."
    package static let regenerateOffThePath = "That reply is no longer in the chat shown, so it was not regenerated."

    /// The panel's probe of the turn lock: whether another process runs a
    /// turn in this conversation now. Every look that finds none sends the
    /// first waiting message, also with no change since the last look: that
    /// message may have lost the lock then. `drains` false: the look only
    /// says whose turn it is (the lock is held by this Mac's own child, or
    /// the look follows a refused turn and would spin).
    package func setTurnHeldElsewhere(_ held: Bool, drains: Bool = true) {
        if held != turnHeldElsewhere { turnHeldElsewhere = held }
        if drains { sendNextWaiting() }
    }

    /// App quit, step 1: a queued turn never starts during termination. Its
    /// owner text stays in the draft mirror and comes back after a restart.
    /// Messages still waiting stay in `waiting`, and in the mirror behind it: no turn takes them any more.
    package func abandonQueuedForQuit() {
        isQuitting = true
        if let text = withdrawQueued()?.unsentText { leftAtQuit = text }
    }

    /// App quit, step 2: a running reply keeps what streamed, as `partial`.
    /// One whose rows are being written ends as stopped once they landed.
    package func finishAsPartial() {
        if isStarting { stopBeforeStart = true }
        guard running != nil else { return }
        running?.stopRequested = true
        endRunningTurn()
    }

    /// The center lets go of the engine. `quietly`: its context was deleted,
    /// so "not found" write errors have nowhere to be shown.
    package func shutdown(quietly: Bool) {
        defer { onTurnDropped?() }
        actionFeed?.stop()
        isQuiet = quietly
        leaveMirror()
        cancelQueued()
        returnToComposer()
        finishAsPartial()
        if !queuedFollowUps.isEmpty {
            log("dropping \(queuedFollowUps.count) follow-up(s) on shutdown")
            queuedFollowUps.removeAll()
        }
    }

    /// The chat's context is gone (a deleted task): decisions waiting for a
    /// later turn will never be sent, so they stop holding the engine.
    package func discardFollowUps(reason: String) {
        guard !queuedFollowUps.isEmpty else { return }
        log("dropping \(queuedFollowUps.count) follow-up(s): \(reason)")
        queuedFollowUps.removeAll()
    }

    /// The footer line for a provider without the chat gate (#2595 Task 9), read
    /// for the provider the next turn runs on (the surface's pick, else the configured one).
    package var builtinsNeedClaudeLine: String? {
        spec.builtinsNeedClaudeLine(provider: nextTurnProvider)
    }

    /// The provider the next turn runs on: the surface's pinned pick, else the
    /// route's, else the surface's proposal, else the configured one ("" when none is known).
    package var nextTurnProvider: String {
        spec.pinnedProvider() ?? routedProvider ?? spec.proposedProvider() ?? currentProvider() ?? ""
    }

    /// The surface asked for its engine again (see `spec`).
    package func update(spec newSpec: ChatSurfaceSpec) {
        guard newSpec.key == spec.key else { return }
        spec = newSpec
    }

    /// The conversation's context id changed under the engine (a workbench
    /// merge re-keyed it): it carries `newSpec` and its key from here on —
    /// only `EmbeddedChatCenter.adopt` calls it, for the same conversation.
    package func rekey(spec newSpec: ChatSurfaceSpec) {
        guard newSpec.key.contextType == spec.key.contextType,
              newSpec.key.conversationID == spec.key.conversationID else { return }
        // The merge moved the old key's row, and a write under the old key would land on the new row: it only stops.
        // The new key is cleared whatever this engine last wrote: that row may be one this engine's clear missed. A
        // save that follows replaces the clear before it is sent (`DatabaseDraftMirror`), so the row is never gone.
        draftMirror?.forget(spec.key, movedTo: newSpec.key)
        spec = newSpec
        draftMirror?.clear(for: spec.key)
        mirrored = nil
        syncMirror()
    }

    // MARK: - Turn lifecycle

    /// `pressed`: the reader's own press, not a turn the app starts.
    private func start(_ request: TurnRequest, pressed: Bool = false) {
        if pressed { ownSends += 1 }
        // The surface holds its turns (a pick being stored): the turn waits as queued, out of the gate, and
        // `turnsReleased` starts it.
        if spec.holdsTurns() {
            park(request)
            return
        }
        if gate.tryAcquire(request.slot) {
            begin(request)
            return
        }
        pending = request
        isQueued = true
        queuedText = request.ownerText
        syncMirror()
        let gate = self.gate
        gate.enqueue(request.slot) { [weak self] in
            // An engine gone without `shutdown` must not keep the slot.
            guard let self else { return gate.release(request.slot) }
            self.dequeued(request)
        }
    }

    private func dequeued(_ request: TurnRequest) {
        guard let pending, pending.slot == request.slot else {
            gate.release(request.slot)
            return
        }
        // The hold began while the turn waited for its slot: the slot goes back, the turn stays queued.
        if spec.holdsTurns() {
            gate.release(request.slot)
            parked = true
            return
        }
        if refusesNow(request) {
            cancelQueued()
            gate.release(request.slot)
            if !lastTurnFailed { startFollowUps() }
            return
        }
        self.pending = nil
        isQueued = false
        queuedText = nil
        begin(request)
    }

    /// The surface no longer wants a waiting message that left the queue when it did (`sendsWaiting`).
    private func refusesNow(_ request: TurnRequest) -> Bool {
        request.waited != nil && !(sendsWaiting?() ?? true)
    }

    /// Queues `request` outside the gate until the surface stops holding turns.
    private func park(_ request: TurnRequest) {
        pending = request
        isQueued = true
        parked = true
        queuedText = request.ownerText
        syncMirror()
    }

    /// Takes the queued turn back out of the gate; its follow-ups return to
    /// the queue. The caller decides where the owner text goes.
    private func withdrawQueued() -> TurnRequest? {
        guard let request = pending else { return nil }
        defer { onTurnDropped?() }
        gate.cancel(request.slot)
        pending = nil
        parked = false
        isQueued = false
        queuedText = nil
        queuedFollowUps.insert(contentsOf: request.carriedFollowUps, at: 0)
        return request
    }

    private func begin(_ request: TurnRequest) {
        if spec.compose != nil, let expected = request.retriesReplyID {
            refreshRows()
            if newestReply?.id != expected {
                // A newer reply landed while the Retry waited for a slot (a
                // fast path: the child checks it again under the turn lock).
                gate.release(request.slot)
                queuedFollowUps.insert(contentsOf: request.carriedFollowUps, at: 0)
                returnToComposer(request)
                dropStaleRetry()
                return
            }
        }
        let turnID = UUID().uuidString
        let options = spec.runOptions()
        isStarting = true
        starting = request
        hiddenTurnNotStarted = false
        pendingOwnerText = request.ownerText
        stopBeforeStart = false
        ownerStopBeforeStart = false
        syncMirror()
        startTask = Task { [self] in
            await writeRowsAndStart(request, turnID: turnID, options: options)
            startTask = nil
        }
    }

    /// Writes the turn's rows, then starts its process. A database chat's
    /// process writes them itself (`ai query --persist`): it starts first,
    /// and the turn begins at its `started`.
    private func writeRowsAndStart(_ request: TurnRequest, turnID: String, options: ChatRunOptions) async {
        let store = self.store
        await readCatalogForLocalTurns()
        let provider = options.provider ?? currentProvider()
        let ids: (ownerID: Int64?, assistantID: Int64)
        var cursor: StreamCursor?
        do {
            if let refusal = options.refusal { throw ChatWriteError(sentence: refusal) }
            if let conversationID = store.persistedConversationID {
                let persist = ChatQueryPersist(conversationID: conversationID, turnID: turnID,
                                               ownerText: request.ownerText, compose: spec.compose,
                                               expectReply: request.retriesReplyID,
                                               composeArgs: spec.composeArgs,
                                               attachmentIDs: request.attachmentIDs,
                                               edit: request.editsMessageID,
                                               regenerate: request.regeneratesReplyID)
                let opened = makeStream(request, turnID: turnID, options: options, persist: persist)
                ids = try await opened.started()
                cursor = opened
            } else {
                let notice = try localTurnsNotice(provider)
                ids = try await writes.runThrowing {
                    if let notice { try await store.append(role: "system", text: notice) }
                    return try await store.beginTurn(ownerText: request.ownerText, turnID: turnID, provider: provider)
                }
            }
        } catch {
            isStarting = false
            starting = nil
            pendingOwnerText = nil
            // Nothing was sent: the owner's text goes back to the composer
            // (ahead of anything typed meanwhile), the messages waiting behind
            // it too, its follow-ups back to the queue.
            gate.release(request.slot)
            let kept = staysWaiting(request, after: error)
            if isQuitting { leftAtQuit = request.unsentText }
            if let kept {
                waiting.insert(kept, at: 0)
                syncMirror()
            } else {
                returnToComposer(request)
                keepRefused(request)
            }
            queuedFollowUps.insert(contentsOf: request.carriedFollowUps, at: 0)
            hiddenTurnNotStarted = request.ownerText == nil && request.regeneratesReplyID == nil
            if kept != nil {
                log("a waiting message stays: \(EmbeddedChatErrorClassifier.busyReason)")
                onTurnFinished?(.notStarted(message: EmbeddedChatErrorClassifier.busySentence))
                return
            }
            refused(request, error: error)
            return
        }
        isStarting = false
        starting = nil
        pendingOwnerText = nil  // the stored row replaces it in this same pass
        turnHeldElsewhere = false  // this turn has the lock
        syncMirror()
        // An owner turn takes its files and ends the tray's last line (a
        // refused file, expired files), files or not.
        if request.ownerText != nil { attachmentTray?.turnStarted(request.attachmentIDs); dropSentQuotes(request) }
        if request.editsMessageID != nil, editing == request.editsMessageID { endEdit() }
        if let text = request.ownerText, let ownerID = ids.ownerID, spec.showsRememberMarks,
           case .database(let conversationID) = spec.persistence {
            onOwnerMessageStored?(text, conversationID, ownerID)
        }
        canRetry = false
        lastRequest = request
        ownReplyID = ids.assistantID
        retryReplyID = ids.assistantID
        // Still applied if this turn fails before its postTurn runs.
        appliedBeforeFailure = request.alreadyApplied
        let now = clock()
        let turn = LiveTurn(messageID: ids.assistantID, turnID: turnID, startedAt: now)
        liveTurn = turn
        routedProvider = nil
        running = RunningTurn(request: request, turn: turn, lastFlush: now,
                              lastEvent: now, bannerAtBegin: bannerError)
        refreshRows()
        if stopBeforeStart {
            // A quit or a shutdown came first: nothing more is sent, and the
            // follow-ups it carried are kept (its process is stopped now).
            if ownerStopBeforeStart { onOwnerStop?(turnID) }
            queuedFollowUps.insert(contentsOf: request.carriedFollowUps, at: 0)
            running?.stopRequested = true
            endRunningTurn()
            return
        }
        startStream(request, turn: turn, options: options, cursor: cursor)
    }

    /// The turn's `ai query` run. Every turn is a fresh provider run (no
    /// session is resumed, #604 G11): the system prompt goes again and the
    /// earlier turns are replayed from the stored rows, as the main chat's
    /// Go replay does.
    private func makeStream(
        _ request: TurnRequest, turnID: String, options: ChatRunOptions, persist: ChatQueryPersist?
    ) -> StreamCursor {
        let provider = options.provider ?? currentProvider()
        if let connectArgs = spec.toolAccess.connectArgs {
            let (prompt, aiService) = turnPrompt(request, turnID: turnID, provider: provider, toolMode: nil)
            // A connect run is a memory chat: it never persists, and its
            // socket and token go in the child's environment only.
            return StreamCursor(aiService.stream(prompt: prompt, systemPrompt: spec.systemPrompt(), dbPath: store.dbPath,
                                                 model: options.model, provider: options.provider,
                                                 connectArgs: connectArgs, extraEnvironment: spec.extraEnvironment()))
        }
        // The turn's provider, as `ai query` resolves it: the run's pick,
        // else the configured one now ("" when neither is known: no chat gate).
        let toolMode = spec.turnToolMode(turnID: turnID, options: options,
                                         provider: provider ?? "")
        let (prompt, aiService) = turnPrompt(request, turnID: turnID, provider: provider, toolMode: toolMode)
        let systemPrompt = Self.systemPrompt(spec.systemPrompt(hasToolMode: toolMode != nil), toolMode: toolMode)
        if let persist {
            return StreamCursor(aiService.stream(
                prompt: prompt, systemPrompt: systemPrompt, dbPath: store.dbPath,
                model: options.model, provider: options.provider, toolMode: toolMode,
                readFolder: options.readFolder, ownerInstructions: spec.ownerInstructions,
                purpose: options.purpose, readFolderAskID: options.readFolderAskID,
                readFolderRoundID: options.readFolderRoundID, persist: persist), hadToolMode: toolMode != nil)
        }
        return StreamCursor(aiService.stream(
            prompt: prompt,
            systemPrompt: systemPrompt,
            sessionID: nil,
            dbPath: store.dbPath,
            model: options.model,  // nil = the provider's resolved strong-tier model
            provider: options.provider,
            toolMode: toolMode,
            readFolder: options.readFolder,
            ownerInstructions: spec.ownerInstructions,
            purpose: options.purpose,
            readFolderAskID: options.readFolderAskID,
            readFolderRoundID: options.readFolderRoundID
        ), hadToolMode: toolMode != nil)
    }

    /// The turn's prompt and the service that sends it. While a source is kept
    /// on this Mac, a turn on a local server gets the whole prompt and, for the
    /// CLI to send unless it finds the model on this Mac, one without the local
    /// model's turns: the server can serve a cloud model.
    private func turnPrompt(
        _ request: TurnRequest, turnID: String, provider: String?, toolMode: ChatToolMode?
    ) -> (prompt: String, service: any AIServiceProtocol) {
        func prompt(leavingOut: Bool) -> String {
            let replay = spec.historyInPrompt
                ? replayBlock(before: turnID, prompt: request.promptText, leavingOut: leavingOut, toolMode: toolMode) : nil
            return (replay ?? "") + spec.turnPrompt(ChatTurnInput(
                text: request.promptText, previousOwnerMessageAt: request.previousOwnerMessageAt, turnID: turnID,
                alreadyApplied: request.alreadyApplied, leavesOutLocalText: leavingOut,
                ownerMessage: request.ownerMessage, followUps: request.carriedFollowUps))
        }
        guard !localOnly().ticked.isEmpty else { return (prompt(leavingOut: false), aiService) }
        let elsewhere = prompt(leavingOut: true)
        guard catalog.isLocalServer(provider ?? "") else { return (elsewhere, aiService) }
        let whole = prompt(leavingOut: false)
        return (whole, whole == elsewhere ? aiService : aiService.withPrompt(elsewhere: elsewhere))
    }

    /// The reply of a turn whose tool calls recorded `actions` and that
    /// wrote no prose, one line per outcome: what ran (a tool the owner
    /// pre-approved), what failed, what waits for the owner in Needs
    /// approval (`cardsInChat`: on the cards below the reply), what is being
    /// applied and what was rejected.
    static func actionsOnlyText(_ actions: [AgentAction], cardsInChat: Bool = false) -> String {
        func named(_ list: [AgentAction], detail: (AgentAction) -> String) -> String {
            let parts = list.map { action in
                let name = builtinToolName(action) ?? action.tool
                let more = detail(action).trimmingCharacters(in: .whitespacesAndNewlines)
                return more.isEmpty ? name : "\(name) (\(more))"
            }
            return parts.joined(separator: ", ")
        }
        let applied = actions.filter { $0.status == "applied" }
        let failed = actions.filter { $0.status == "failed" }
        let pending = actions.filter(\.isPending)
        let running = actions.filter { $0.status == "approved" || $0.status == "executing" }
        let rejected = actions.filter { $0.status == "rejected" }
        var lines: [String] = []
        if !applied.isEmpty { lines.append("Done: \(named(applied) { $0.reason }).") }
        if !failed.isEmpty { lines.append("Failed: \(named(failed) { failureWords($0) }).") }
        if !pending.isEmpty {
            let place = cardsInChat ? "below" : "in Inbox › Needs approval"
            lines.append("Proposed \(pending.count) change(s) — approve or reject them \(place).")
        }
        if !running.isEmpty { lines.append("Applying \(running.count) change(s).") }
        if !rejected.isEmpty { lines.append("Rejected: \(named(rejected) { _ in "" }).") }
        return lines.joined(separator: "\n")
    }

    /// What a failed row says in the reply: its error, or for a chat's
    /// built-in call (Bash, Edit…) only its fixed lifecycle word — its
    /// error is the command's raw output, which belongs on its card.
    private static func failureWords(_ action: AgentAction) -> String {
        guard action.tool == BuiltinCallProposal.tool else { return action.error }
        let state = BuiltinCallProposal.state(of: action, proposal: nil)
        switch state {
        case .expired, .stopped, .interrupted: return BuiltinCallProposal.statusLabel(state).lowercased()
        default: return "failed"
        }
    }

    /// The Claude Code tool a built-in call row records (`Bash`, `Edit`…);
    /// nil for any other row or one whose args do not name it.
    private static func builtinToolName(_ action: AgentAction) -> String? {
        guard action.tool == BuiltinCallProposal.tool,
              let object = try? JSONSerialization.jsonObject(with: Data(action.argsJSON.utf8)) as? [String: Any],
              let tool = object["tool"] as? String, !tool.isEmpty else { return nil }
        return tool
    }

    /// Failure text of a turn whose recorded tool calls could not be read.
    static func actionsUnreadableMessage(_ error: Error) -> String {
        "Couldn't read what this reply's tools did: \(error.localizedDescription)"
    }

    /// Whether the replay's omitted-count hint names the chat-history reads:
    /// only when this turn mounts them (it has a tool mode on a surface
    /// whose set holds them) and Go's `boundConversation` reads the
    /// conversation (its context type is not one whose history stays out of
    /// tools); otherwise the bare count (CHAT inventory, 2026-11-16).
    static func namesHistoryReads(_ spec: ChatSurfaceSpec, toolMode: ChatToolMode?) -> Bool {
        guard toolMode != nil, spec.toolAccess.readsChatHistory else { return false }
        return !EmbeddedChatReplay.historyUnreadableContextTypes.contains(spec.key.contextType)
    }

    /// A turn with the `main` tool mode — a chat that took the main chat's
    /// tool set (the former draft-only chats, spec 2026-12-03 §1) — is
    /// taught how its write tools work: the main chat's AGENT ACTIONS block
    /// (`chat.ActionsContract("main")`, which the Go main chat appends) after
    /// the surface's own prompt. A turn without it (no tool mode, or a
    /// surface whose prompt carries its own block) sends the prompt as is.
    static func systemPrompt(_ surfacePrompt: String, toolMode: ChatToolMode?) -> String {
        guard toolMode?.surface == AgentSurface.main.rawValue, !surfacePrompt.isEmpty else { return surfacePrompt }
        return surfacePrompt + "\n\n" + AgentToolsContract.promptBlock(surface: .main)
    }

    private func startStream(_ request: TurnRequest, turn: LiveTurn, options: ChatRunOptions, cursor: StreamCursor?) {
        let cursor = cursor ?? makeStream(request, turnID: turn.turnID, options: options, persist: nil)
        running?.hadToolMode = cursor.hadToolMode
        streamTask = Task { [weak self] in
            await self?.consume(cursor, turn: turn)
        }
        startWatchdog(for: turn)
    }

    private func consume(_ cursor: StreamCursor, turn: LiveTurn) async {
        var reducer = EmbeddedStreamReducer()
        do {
            while let event = try await cursor.next() {
                guard isCurrent(turn) else { return }
                running?.lastEvent = clock()
                running?.waitedOnCard = false
                if case .failure(let failure) = event {
                    fail(EmbeddedChatErrorClassifier.classify(failure))
                    continue
                }
                if case .saveError(let sentence) = event {
                    // The turn's process could not write its reply: shown as
                    // the main chat shows its session's save_error, and kept
                    // past the turn's end (raised while it ran).
                    log("save_error: \(sentence)")
                    bannerError = sentence
                    running?.raisedSaveError = true
                    continue
                }
                if case let .routing(provider, model, _) = event {
                    routedProvider = provider
                    let store = store
                    await writes.run { [self] in
                        do {
                            try await store.saveActual(messageID: turn.messageID, provider: provider, model: model)
                        } catch {
                            failForStore(error, prefix: "Couldn't save the actual provider")
                        }
                    }
                    continue
                }
                if recordStepOrUsage(event, turn: turn) {
                    // A tool call's start is the cutoff, not its end: a
                    // provider may close an open step after the final text
                    // (a skipped result line), which must not drop it.
                    if case .toolStart = event { running?.textAtLastStep = turn.fullText }
                    continue
                }
                switch reducer.apply(event) {
                case .text(let text):
                    turn.replaceText(text, now: clock())
                    flushIfDue(turn)
                case .sessionID:
                    break  // never resumed, so never kept
                case .failed(let message):
                    fail(EmbeddedChatErrorClassifier.classify(message: message))
                case .none:
                    break
                }
            }
        } catch {
            if isCurrent(turn), !Task.isCancelled { fail(EmbeddedChatErrorClassifier.classify(error)) }
        }
        guard isCurrent(turn) else { return }
        endRunningTurn()
    }

    /// A tool step is shown on the live row and written as it starts and as
    /// it ends, in order with the turn's other writes (CHAT-02); the usage is
    /// kept on the turn and written with the reply's final state. False for
    /// any other event. A failed step write raises the banner and leaves the
    /// turn running, as the main chat leaves it (bookkeeping never ends the
    /// owner's answer), also when it fails after the turn ended.
    private func recordStepOrUsage(_ event: StreamEvent, turn: LiveTurn) -> Bool {
        let now = clock()
        let store = store
        let messageID = turn.messageID
        switch event {
        case .toolStart, .toolEnd:
            onToolEvent?(event)
            // A built-in call the gate holds is proposed as the step starts.
            actionFeed?.refresh()
        default:
            break
        }
        switch event {
        case .toolStart(let start):
            let seq = turn.startStep(start, at: now)
            persistStep { try await store.stepStarted(messageID: messageID, seq: seq, start: start, at: now) }
        case .toolEnd(let end):
            turn.finishStep(end, at: now)
            persistStep { try await store.stepFinished(messageID: messageID, end: end, at: now) }
        case .usage(let usage):
            turn.setUsage(usage)
        default:
            return false
        }
        return true
    }

    private func persistStep(_ write: @escaping @MainActor () async throws -> Void) {
        writes.start { [self] in
            do {
                try await write()
            } catch {
                report(error, prefix: "Couldn't save a step of the reply")
            }
        }
    }

    /// Records the turn's failure; the first one wins.
    private func fail(_ failure: EmbeddedChatErrorClassifier.Failure) {
        guard running != nil, running?.failure == nil else { return }
        running?.failure = failure
    }

    /// A store write failed mid-turn: the turn ends as an error now.
    private func failForStore(_ error: Error, prefix: String) {
        fail(.init(code: .internalError, message: "\(prefix): \(error.localizedDescription)", retryable: false))
        log("\(prefix): \(error)")
        endRunningTurn()
    }

    private func isCurrent(_ turn: LiveTurn) -> Bool {
        running?.turn === turn
    }

    private func startWatchdog(for turn: LiveTurn) {
        let interval = min(inactivityTimeout, 30)
        watchdog = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(interval))  // a cancelled sleep ends the loop below
                guard let self, !Task.isCancelled, self.isCurrent(turn) else { return }
                self.checkInactivity()
            }
        }
    }

    /// Ends a turn that has streamed nothing for `inactivityTimeout`. Run by
    /// the watchdog; tests call it directly. A turn whose child waits on the
    /// owner's card (a built-in or connector call, its own 15-minute
    /// window) is not idle: the wait restarts the count when it ends.
    package func checkInactivity() {
        guard let current = running, clock().timeIntervalSince(current.lastEvent) >= inactivityTimeout else { return }
        if current.hadToolMode, waitsOnTheOwner(turnID: current.turn.turnID) {
            running?.lastEvent = clock()
            running?.waitedOnCard = true
            return
        }
        if current.waitedOnCard {
            // The card was answered since the last look, maybe just now: the
            // child gets a whole interval from here to go on.
            running?.lastEvent = clock()
            running?.waitedOnCard = false
            return
        }
        fail(.init(code: nil, message: "The assistant stopped responding (no output for "
                   + "\(Int(inactivityTimeout / 60)) min)."))
        endRunningTurn()
    }

    /// Whether the turn has a session-applied card still waiting for the
    /// owner (the child is blocked on it); a failed read is no.
    private func waitsOnTheOwner(turnID: String) -> Bool {
        do {
            return try store.actions(turnID: turnID).contains { $0.isPending && $0.isSessionApplied }
        } catch {
            log("reading the turn's cards: \(error)")
            return false
        }
    }

    private func flushIfDue(_ turn: LiveTurn) {
        guard let current = running, clock().timeIntervalSince(current.lastFlush) >= Self.flushInterval else { return }
        running?.lastFlush = clock()
        let (store, text) = (store, turn.fullText)
        writes.start { [self] in
            do {
                try await store.saveProgress(messageID: turn.messageID, text: text)
            } catch {
                // Only the turn it was for, if it still runs.
                if isCurrent(turn) { failForStore(error, prefix: "Couldn't save the reply") }
            }
        }
    }

    private var catalog: AIModelCatalog { spec.catalog ?? .shared }

    /// While a source is ticked and the catalog has no rows yet, every earlier
    /// answer counts as a local one: a read in flight (the launch read) is
    /// waited for, so a cloud chat keeps its history. Starts no read.
    private func readCatalogForLocalTurns() async {
        guard !catalog.isLoaded, !localOnly().ticked.isEmpty else { return }
        await catalog.readInFlight()
    }

    /// The line a turn on `provider` owes the owner about turns left out. Only
    /// for a chat the Mac keeps itself: `ai query --persist` writes its own.
    /// So does a turn on a local server, once the CLI has checked its model. An
    /// unknown provider, and any while the catalog is not read, is a cloud one.
    private func localTurnsNotice(_ provider: String?) throws -> String? {
        guard spec.historyInPrompt, !localOnly().ticked.isEmpty, !catalog.isLocalServer(provider ?? ""),
              EmbeddedChatReplay.owesLocalTurnsNotice(try store.loadMessages(), isLocal: catalog.mayBeLocalAnswer) else { return nil }
        return EmbeddedChatReplay.localTurnsNotice
    }

    /// The earlier turns of this chat as a replay block; nil on the first
    /// turn. A failed read sends the turn without them, logged. `leavingOut`:
    /// without the turns the local model answered, which may quote a source
    /// kept on this Mac.
    private func replayBlock(before turnID: String, prompt: String, leavingOut: Bool, toolMode: ChatToolMode?) -> String? {
        do {
            let messages = try store.loadMessages()
            return EmbeddedChatReplay.block(
                messages: leavingOut
                    ? EmbeddedChatReplay.withoutLocalTurns(messages, isLocal: catalog.mayBeLocalAnswer) : messages,
                before: turnID, prompt: prompt,
                historyTools: Self.namesHistoryReads(spec, toolMode: toolMode)
            )
        } catch {
            log("reading the history to replay: \(error)")
            return nil
        }
    }

    /// Ends the running turn exactly once: cancels its stream and watchdog,
    /// writes its final state, frees its slot, then starts what waits.
    ///
    /// The final state awaits the writer (board #670), and a reply that
    /// streamed to its end runs the surface's `postTurn` first, which may
    /// await database writes too: until they landed, the turn is still live
    /// (`isStreaming`, `isFinishing`, its slot held) but no longer running,
    /// so Stop, a quit or a late stream event cannot end it a second time.
    private func endRunningTurn() {
        guard let current = running else { return }
        running = nil
        streamTask?.cancel()
        streamTask = nil
        watchdog?.cancel()
        watchdog = nil
        // A completed turn clears a banner older than itself; one raised while
        // it ran or ended (a notice or reload that failed) stays visible.
        let earlierBanner = bannerError
        bannerError = nil
        // Its own task: the stream's task that got here is cancelled.
        finishing = Task { [self] in
            let outcome: TurnOutcome
            switch await endNow(current) {
            case .ended(let ended):
                outcome = ended
            case .completed(let reply):
                isApplyingChanges = true
                outcome = await finalizeCompleted(current, reply: reply)
                isApplyingChanges = false
            }
            finishing = nil
            settle(current, outcome: outcome, earlierBanner: earlierBanner)
        }
    }

    /// The turn's end once its final state is written: the slot freed and
    /// what waits started.
    private func settle(_ current: RunningTurn, outcome: TurnOutcome, earlierBanner: String?) {
        liveTurn = nil
        routedProvider = nil
        gate.release(current.request.slot)
        refreshRows()
        switch outcome {
        case .completed:
            lastTurnFailed = false
            if bannerError == nil, current.raisedSaveError || earlierBanner != current.bannerAtBegin {
                bannerError = earlierBanner
            }
            sendNextWaiting()  // takes the follow-ups along
            startFollowUps()
        case .stopped:
            // Its prompt (follow-ups included) reached the provider already.
            lastTurnFailed = false
            if bannerError == nil { bannerError = earlierBanner }
            returnToComposer()
        case .failed:
            lastTurnFailed = true
            if bannerError == nil { bannerError = earlierBanner }
            // Not delivered: the follow-ups wait for Retry or the next owner turn.
            queuedFollowUps.insert(contentsOf: current.request.carriedFollowUps, at: 0)
            returnToComposer()
        case .notStarted:
            break  // never produced by a turn that ran
        }
        actionFeed?.refresh()
        onTurnFinished?(outcome)
    }

    /// How a turn ends: now (stopped, failed, or a reply that could not be
    /// saved), or through `postTurn` with the reply on disk.
    private enum TurnEnd {
        case ended(TurnOutcome)
        case completed(reply: String)
    }

    private func endNow(_ current: RunningTurn) async -> TurnEnd {
        let turn = current.turn
        let text = turn.fullText
        // A typed started-quota error is terminal even while its process is
        // draining stdout. A later Stop must not erase its no-replay semantics.
        if let failure = current.failure, !current.stopRequested || failure.code == .quotaExhausted {
            return .ended(await failTurn(turn, text: text, failure: failure))
        }
        if current.stopRequested {
            turn.finish(.interrupted, at: clock())
            await persistFinal(turn, text: text, status: "partial", failure: nil)
            return .ended(.stopped(messageID: turn.messageID))
        }
        // The reply must be on disk before postTurn acts on it.
        let store = store
        do {
            try await writes.runThrowing { try await store.saveProgress(messageID: turn.messageID, text: text) }
        } catch {
            report(error, prefix: "Couldn't save the reply")
            return .ended(await failTurn(turn, text: text, failure: .init(
                code: .internalError, message: "Couldn't save the reply: \(error.localizedDescription)", retryable: false),
                persist: false))
        }
        return .completed(reply: text)
    }

    private func finalizeCompleted(_ current: RunningTurn, reply text: String) async -> TurnOutcome {
        let turn = current.turn
        var result = await spec.postTurn(ChatPostTurnInput(
            reply: text, finalText: ChatPostTurnInput.textAfter(current.textAtLastStep, in: text),
            turnID: turn.turnID, messageID: turn.messageID, alreadyApplied: current.request.alreadyApplied))
        // An action surface may answer with tool proposals only and show a
        // placeholder; a reply that still has nothing to show is an error.
        // A turn whose tool calls recorded proposals is not empty: failing it
        // would offer a Retry that proposes them again under a new turn id.
        // Only a turn that ran with a tool mode can have recorded any; a
        // lookup that fails stores `tools_unverified`, which no Retry ever
        // reruns, live or after a reopen: a pre-approved tool may have run.
        if result.displayText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            guard current.hadToolMode else {
                return await failTurn(turn, text: text, failure: .init(code: nil, message: Self.emptyReplyMessage))
            }
            let actions: [AgentAction]
            do {
                actions = try store.actions(turnID: turn.turnID)
            } catch {
                log("reading the turn's actions: \(error)")
                return await failTurn(turn, text: text, failure: .init(
                    code: .toolsUnverified, message: Self.actionsUnreadableMessage(error), retryable: false))
            }
            guard !actions.isEmpty else {
                return await failTurn(turn, text: text, failure: .init(code: nil, message: Self.emptyReplyMessage))
            }
            result.displayText = Self.actionsOnlyText(actions, cardsInChat: spec.actionCardsInChat)
        }
        guard await persistFinal(turn, text: result.displayText, status: "complete", failure: nil) else {
            // The reply is not on disk: not a successful turn. What postTurn
            // already applied is named, so the owner knows it happened and a
            // Retry (which the surface tells not to repeat it) can follow.
            // A retried turn still owns what its earlier attempt applied,
            // whether or not this reply proposed it again.
            let carried = current.request.alreadyApplied.filter { old in !result.applied.contains { $0.key == old.key } }
            appliedBeforeFailure = carried + result.applied
            var message = bannerError ?? "Couldn't save the reply"
            if !appliedBeforeFailure.isEmpty {
                message += ". Already applied: " + appliedBeforeFailure.map(\.summary).joined(separator: "; ")
                    + " — Retry won't apply them again."
            }
            let marked = EmbeddedChatErrorClassifier.Failure(code: .internalError, message: message, retryable: true)
            if await !markFailedBestEffort(turn, text: text, failure: marked) {
                // The row stays `partial` on disk; Retry is only in memory.
                message += " The reply couldn't be marked failed either — retry now; Retry is gone once this chat is left for long."
            }
            bannerError = message
            return await failTurn(turn, text: text, failure: .init(code: .internalError, message: message, retryable: true),
                                  persist: false)
        }
        turn.finish(.complete, at: clock())
        for notice in result.notices {
            await writes.run { [self] in await appendRow(role: "system", text: notice, reloading: false) }
        }
        postTurnResults[turn.messageID] = result
        return .completed(messageID: turn.messageID, result: result)
    }

    /// One more try to record the error row (the save just failed — a
    /// transient lock may have cleared), so its card and Retry show.
    private func markFailedBestEffort(
        _ turn: LiveTurn,
        text: String,
        failure: EmbeddedChatErrorClassifier.Failure
    ) async -> Bool {
        let store = store
        do {
            try await writes.runThrowing {
                try await store.finalize(messageID: turn.messageID, text: text, status: "error",
                                         errorCode: (failure.code ?? .internalError).rawValue,
                                         errorMessage: failure.message)
            }
            return true
        } catch {
            log("the failed reply could not be marked either: \(error)")
            return false
        }
    }

    private func failTurn(
        _ turn: LiveTurn,
        text: String,
        failure: EmbeddedChatErrorClassifier.Failure,
        persist: Bool = true
    ) async -> TurnOutcome {
        let sessionError = ChatSessionError(turnID: turn.turnID, code: failure.code ?? .internalError,
                                            message: failure.message, retryable: failure.retryable)
        turn.finish(.failed(sessionError), at: clock())
        lastFailure = failure
        if persist {
            let status = failure.code == .quotaExhausted && !text.isEmpty ? "partial" : "error"
            await persistFinal(turn, text: text, status: status, failure: failure)
        }
        canRetry = failure.retryable
        return .failed(messageID: turn.messageID, message: failure.message)
    }

    @discardableResult
    private func persistFinal(
        _ turn: LiveTurn,
        text: String,
        status: String,
        failure: EmbeddedChatErrorClassifier.Failure?
    ) async -> Bool {
        let store = store
        let errorCode = failure.map { ($0.code ?? .internalError).rawValue }
        do {
            let usage = turn.usage
            try await writes.runThrowing {
                if let usage { try await store.saveUsage(messageID: turn.messageID, usage: usage) }
                try await store.finalize(messageID: turn.messageID, text: text, status: status,
                                         errorCode: errorCode, errorMessage: failure?.message)
            }
            return true
        } catch {
            report(error, prefix: "Couldn't save the reply")
            return false
        }
    }

    private func takeFollowUps() -> [String] {
        defer { queuedFollowUps.removeAll() }
        return queuedFollowUps
    }

    /// The surface stopped holding turns (`ChatSurfaceSpec.holdsTurns`): the turn it held, if any, starts now.
    /// Nothing else does: follow-ups waiting for Retry or the next owner turn keep waiting.
    package func turnsReleased() {
        guard parked, !spec.holdsTurns(), let request = pending else { return }
        if refusesNow(request) {
            cancelQueued()
            if !lastTurnFailed { startFollowUps() }
            return
        }
        parked = false
        pending = nil
        isQueued = false
        queuedText = nil
        start(request)
    }

    /// Queued follow-ups go out together as one turn — unless the surface
    /// says its context is gone (then they are dropped, with a log line).
    private func startFollowUps() {
        guard !queuedFollowUps.isEmpty, !isBusy, waiting.isEmpty, !isQuitting else { return }
        guard spec.mayContinue() else {
            log("dropping \(queuedFollowUps.count) follow-up(s): the chat's context is gone")
            queuedFollowUps.removeAll()
            return
        }
        let prompts = takeFollowUps()
        start(TurnRequest(ownerText: nil, basePrompt: nil, carriedFollowUps: prompts, previousOwnerMessageAt: nil))
    }

    // MARK: - Rows

    private func loadHistory() {
        do {
            try reload()
            loadFailed = false
        } catch {
            loadFailed = true
            report(error, prefix: "Couldn't load this chat")
        }
    }

    /// True when the history is known; retries a
    /// failed load first.
    private func historyLoaded() -> Bool {
        if loadFailed { loadHistory() }
        return !loadFailed
    }

    /// Queues a row behind the writes asked for before it.
    private func queueRow(role: String, text: String) {
        writes.start { [self] in await appendRow(role: role, text: text) }
    }

    /// Run inside `writes` only, so rows land in the order asked for.
    private func appendRow(role: String, text: String, reloading: Bool = true) async {
        do {
            try await store.append(role: role, text: text)
            if reloading { try reload() }
        } catch {
            report(error, prefix: "Couldn't save the message")
        }
    }

    private func refreshRows() {
        do { try reload() } catch { report(error, prefix: "Couldn't load this chat") }
    }

    private func reload() throws {
        if spec.branches, let read = try store.loadBranchThread() {
            messages = read.thread
            chatReplies = read.replies
            return
        }
        let rows = try store.loadMessages()
        // The messages still show when their steps cannot be read.
        let steps: [Int64: [ChatTurnStep]]
        do {
            steps = try store.steps(messageIDs: rows.filter { !$0.isUser }.map(\.id))
        } catch {
            log("reading the replies' steps: \(error)")
            steps = [:]
        }
        messages = rows.map {
            ChatThreadItem(message: $0, steps: steps[$0.id] ?? [], siblingIndex: 1, siblingCount: 1)
        }
    }

    /// Every failure is logged; the owner sees it unless the chat's context
    /// was deleted (`shutdown(quietly:)` swallows only "not found").
    private func report(_ error: Error, prefix: String) {
        log("\(prefix): \(error)")
        if error is ChatContextGoneError {
            if !isQuiet { bannerError = ChatContextGoneError().localizedDescription }
            return
        }
        bannerError = "\(prefix): \(error.localizedDescription)"
    }

    private func log(_ message: String) {
        NSLog("EmbeddedChatEngine[%@]: %@", spec.key.description, message)
    }
}

/// One turn's stream, read in two parts: a persisted turn's `started` first
/// (before the turn begins), then the rest. Like the stream, it stops its
/// process when the task reading it is cancelled or it is let go.
@MainActor
private final class StreamCursor {
    private var iterator: AsyncThrowingStream<StreamEvent, Error>.AsyncIterator
    /// The process runs with a tool mode (see `RunningTurn.hadToolMode`).
    let hadToolMode: Bool

    init(_ stream: AsyncThrowingStream<StreamEvent, Error>, hadToolMode: Bool = false) {
        iterator = stream.makeAsyncIterator()
        self.hadToolMode = hadToolMode
    }

    func next() async throws -> StreamEvent? {
        // A copy shares the stream's storage; one reader at a time.
        var reading = iterator
        defer { iterator = reading }
        return try await reading.next()
    }

    /// Reads up to the process's `started`: the turn's rows are on disk.
    /// Anything else first — a failure, the end, or a run that saves nothing
    /// — means nothing was written. A failure event is thrown as it came
    /// (`ChatSessionError`), so its reason (`conversation_busy`) reaches
    /// the classifier.
    func started() async throws -> (ownerID: Int64?, assistantID: Int64) {
        while let event = try await next() {
            switch event {
            case let .started(ownerID, assistantID):
                return (ownerID, assistantID)
            case .routing:
                continue
            case let .failure(failure):
                throw failure
            case let .error(message):
                throw ChatWriteError(sentence: message)
            default:
                throw ChatWriteError(sentence: "The chat's process did not save the message.")
            }
        }
        throw ChatWriteError(sentence: "The chat's process ended before it saved the message.")
    }

}
