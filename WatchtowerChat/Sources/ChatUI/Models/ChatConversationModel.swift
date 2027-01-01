import ChatWire
import Foundation
import Observation

/// What one `loadEarlier` came to.
public enum ChatEarlierOutcome: Equatable, Sendable {
    /// Messages went before the loaded ones.
    case loaded
    /// Nothing is loaded, so there is no message to page back from; an empty page is `replaced`.
    case nothing
    /// The client cannot reach the chat: the same page may be asked for again once it is back.
    case offline
    /// Refused, failed or never answered.
    case failed
    /// The page leads nowhere: the loaded messages changed under it (a snapshot, another branch), or it has nothing new.
    case replaced
}

/// One conversation on screen (unified chat spec §6.1): its feed store fed by the client's subscription, whether the
/// chat can be reached, and the turn operations of the message rows. Written against `ChatClient` only: the Mac's
/// `SocketChatClient` and the phone's relay client both drive it. The composer (`ChatComposerModel`) sends through it.
@MainActor
@Observable
public final class ChatConversationModel {
    public static let goneLine = "This chat was deleted. Your draft is kept."
    public static let staleLine = "Catching up…"
    public static let busyLine = "An answer is already running in this chat. Your text is kept."
    public static let couldNotSend = "Couldn't send that. Try again."
    public static let reconnectingLine = "Reconnecting…"
    public static let unreachableSendLine = "Couldn't reach Watchtower to send that. Your text is kept."
    /// The refusal a send gets when the chat stayed unreachable past the patience (the engine may have taken it), and
    /// a page when the client cannot send for it.
    static let unreachableCode = "unreachable"
    /// How long a send whose answer was lost waits for the chat to come back before it gives up (D11's window).
    public static let reconnectPatience: Duration = .seconds(10)

    public let client: any ChatClient
    public private(set) var conversationID: Int64?
    /// A shell may swap in an empty store (the phone's Tune chat when the chat goes off): the older pages go with the
    /// old one, and the old store stops signalling the queue.
    public var store: ChatFeedStore {
        didSet {
            oldValue.willReplace = nil
            oldValue.onApply = nil
            dropEarlier()
            watchSnapshots()
            watchTurn()
        }
    }
    /// Set by the client's reachability stream; tests and the shell may set it too. Back to `.connected`, a send
    /// whose answer was lost goes again with the same key, and the composer's queue looks again.
    public var reachability: ChatReachability = .connected {
        didSet {
            if reachability == .connected, oldValue != .connected { towerNews += 1 }
            if reachability == .connected { resumeWaiters(.reconnected) }
            if reachability != oldValue { onQueueSignal?(.reachabilityChanged) }
        }
    }
    public var isGone: Bool { store.isGone }
    /// The feed is the client's copy from before the opening (the phone's): it judges no focus.
    public var showsKeptCopy: Bool { store.isKeptCopy }
    /// Starts Watchtower's background service (the Mac's `ensureDaemonRunning` chain); called only when the owner
    /// presses the state line's Retry or Start (D11: never silently after an owner stop).
    public var onStartDaemon: (() -> Void)?
    /// A new conversation was created by the first send: the shell selects it.
    public var onConversationCreated: ((Int64) -> Void)?
    /// The last refusal or failure of a row operation, shown under the feed.
    public internal(set) var notice: String?
    /// Older messages loaded with `loadEarlier`, before the feed's page.
    public private(set) var earlier: [ChatFeed.Message] = []
    public private(set) var isLoadingEarlier = false
    /// A message to show first (a search hit): `followFocus` pages back until it is loaded, and the feed scrolls to it.
    public var focusMessageID: Int64? {
        didSet {
            // The same message chosen again keeps its wait, with a full patience.
            if focusMessageID != oldValue {
                isFocusWaiting = false
                pagesHeldAt = nil
            }
            startFocusDeadline()
        }
    }
    /// How long after it was set a focus may still wait for a feed that can judge it, or for the reconnect (the phone:
    /// `RelayChatClient.recordPatience`). Nil: the first snapshot judges (the Mac).
    @ObservationIgnored public var focusPatience: TimeInterval? {
        didSet {
            if focusPatience != oldValue { startFocusDeadline() }
        }
    }
    @ObservationIgnored private var focusTimer: Task<Void, Never>?
    @ObservationIgnored private var isFocusOverdue = false
    /// The focus waits for a feed or the reconnect; false while its page is on its way.
    @ObservationIgnored private var isFocusWaiting = false
    @ObservationIgnored private var isFollowingFocus = false
    /// Counts what lets a waiting focus page again: a feed the tower sent, a reconnect.
    @ObservationIgnored private var towerNews = 0
    /// The `towerNews` at which paging led the focus into a wait: until more comes it asks for no page, whatever our
    /// own paging did to the first message.
    @ObservationIgnored private var pagesHeldAt: Int?
    /// Empty pages that took the older ones away.
    @ObservationIgnored private var rollbacks = 0
    /// The page on its way: a second caller waits for the same answer.
    @ObservationIgnored private var earlierLoad: Task<ChatEarlierOutcome, Never>?
    /// The reader waits for the page on its way: its failure is a notice.
    @ObservationIgnored private var tellsEarlierFailure = false
    private var ownTurnID: String?
    /// The newest reply as the last turn left it: the next turn's lease does not set it running again.
    private var stoppedReply: ChatFeed.Message?
    /// The last lease seen, and whether it is held now.
    @ObservationIgnored private var leaseTurnID: String?
    @ObservationIgnored private var holdsLease = false
    @ObservationIgnored private var runningReplyID: Int64?
    /// `runningReply` became another reply, or none: a lease that comes or goes changes it with no message changed.
    @ObservationIgnored public var onRunningReplyChanged: (() -> Void)?
    /// The loaded messages changed, whatever view shows them.
    @ObservationIgnored public var onMessagesChanged: (() -> Void)? {
        didSet { toldMessages = messages }
    }
    @ObservationIgnored private var toldMessages: [ChatFeed.Message] = []
    /// An older page loaded, and its `hasMore`: from then on the pages, not the feed, say whether more exists.
    private var earlierPageLoaded = false
    private var earlierHasMore = false
    private var lastRead: Int64 = 0

    @ObservationIgnored private var feedTask: Task<Void, Never>?
    @ObservationIgnored private var reachabilityTask: Task<Void, Never>?
    /// A send waiting for a lost answer: it is shown as "Reconnecting…".
    public private(set) var isReconnecting = false
    /// Presses that sent a turn into this chat from this screen (`ChatReaderSignals.ownSends`). A queued message that
    /// goes by itself is none: the reader pressed nothing then and may be reading above the end.
    public private(set) var ownSends = 0
    /// The routing every turn from here (or a new conversation) asks for; nil keeps the conversation's own (a new one
    /// is automatic). Set by a pick (`ChatRoutingModel`: the pill, the title's menu) and by a kept draft.
    public var routing: ChatRouting?
    @ObservationIgnored private var reconnectWaiters: [UUID: CheckedContinuation<ReconnectOutcome, Never>] = [:]
    @ObservationIgnored let clock: any ChatUIClock
    @ObservationIgnored private var running = false
    /// What the composer's queue hears (`ChatComposerModel` sets it): every feed change, the owner's Stop, and the
    /// chat's reachability.
    @ObservationIgnored var onQueueSignal: ((QueueSignal) -> Void)?

    /// What the composer's queue (#2065 follow-up: send while the assistant answers) re-checks on.
    enum QueueSignal: Equatable {
        /// The feed changed: the queue reads the turn's state as it is now (level, not edge), so a turn whose start
        /// and end arrive in one snapshot, or end before the queued send's echo, is never missed.
        case feedChanged
        /// The owner pressed Stop (or Esc) here: the queue goes back to the field, no line.
        case ownerStopped
        /// The chat went out of reach or came back: the queue waits while it is away and looks again once back.
        case reachabilityChanged
    }

    /// `clock` times how long a send waits for a lost connection to come back (tests inject one).
    public init(client: any ChatClient, conversationID: Int64?, clock: any ChatUIClock = ContinuousChatUIClock()) {
        self.client = client
        self.clock = clock
        self.conversationID = conversationID
        store = ChatFeedStore()
        watchSnapshots()
        watchTurn()
    }

    // MARK: - Derived state

    public var feed: ChatFeed? { store.feed }

    /// The loaded messages, oldest first: the pages loaded earlier, then the feed's page.
    public var messages: [ChatFeed.Message] {
        let page = feed?.messages ?? []
        let ids = Set(page.map(\.id))
        return earlier.filter { !ids.contains($0.id) } + page
    }

    /// More history exists above the loaded messages: the feed's `hasMore` until an older page loaded, then the
    /// last older page's (a later snapshot the loaded pages lead into never brings "Load Earlier" back; one they do
    /// not lead into drops them, `keepEarlier`).
    /// A surface that cannot page (the phone's Tune sheet) keeps its feed context's `hasEarlier` false even when this
    /// is true (`InboxTuneSession.feedContext`).
    public var hasEarlier: Bool { earlierPageLoaded ? earlierHasMore : (feed?.hasMore ?? false) }

    /// What a screen keys its `markRead` task on: the newest complete reply and whether the chat is reachable. A
    /// streaming reply keeps its id when it completes, and a read skipped while unreachable is sent on reconnect, so
    /// the last message's id alone would leave either unread.
    public struct ReadKey: Hashable, Sendable {
        public let messageID: Int64?
        public let connected: Bool
        /// The feed holds the read (`holdsRead`): it runs again once the reader reaches the end.
        public let held: Bool
    }

    public var readKey: ReadKey {
        ReadKey(messageID: newestCompleteReply, connected: reachability == .connected, held: holdsRead)
    }

    /// The feed opened above its end, over replies the reader has not seen, and they have not reached the end since
    /// (decision 455, `ChatFeedContext.onReadHold`): `markRead` waits. An opening at the end never sets it.
    public internal(set) var holdsRead = false

    private var newestCompleteReply: Int64? {
        messages.last { $0.role == "assistant" && $0.status == ChatMessageStatus.complete }?.id
    }

    /// A turn runs in this conversation, whoever started it (G6): the engine's lock is shown as the lease (a client
    /// may give the running reply as `pending` instead).
    public var isTurnRunning: Bool {
        feed?.conversation.lease != nil || messages.last { $0.role == "assistant" }?.status == ChatMessageStatus.pending
    }

    /// A reply with `status` is being written: `pending`, or `partial` while the turn that writes it runs. The engine
    /// writes `partial` from the start, and a stopped reply keeps it. Pure.
    static func isBeingWritten(status: String, isTurnRunning: Bool) -> Bool {
        status == ChatMessageStatus.pending || (status == ChatMessageStatus.partial && isTurnRunning)
    }

    /// The reply being written now: the newest one, after the owner's last message, and not one an earlier turn left
    /// stopped (the next turn's lease arrives before its messages).
    public var runningReply: ChatFeed.Message? {
        guard let newest = messages.last(where: { $0.role != "system" }), newest.role == "assistant", newest != stoppedReply,
              Self.isBeingWritten(status: newest.status, isTurnRunning: feed?.conversation.lease != nil) else { return nil }
        return newest
    }

    /// The running turn's id: the engine's, else the one this client's send got back.
    public var runningTurnID: String? {
        if let lease = feed?.conversation.lease, !lease.turnID.isEmpty { return lease.turnID }
        return isTurnRunning ? ownTurnID : nil
    }

    /// Stop is on for any running turn, this device's or another's (no read-only mode for a remote turn, §6.2).
    public var canStop: Bool { reachability == .connected && runningTurnID != nil }

    public var isStale: Bool { store.isStale }

    /// The line above the composer: why the chat cannot be reached, else that the conversation is gone.
    public var stateLine: ChatStateLine.Content? {
        if let line = ChatStateLine.content(for: reachability) { return line }
        if isReconnecting { return ChatStateLine.Content(text: Self.reconnectingLine) }
        return isGone ? ChatStateLine.Content(text: Self.goneLine) : nil
    }

    /// The reply whose question card can be answered: the latest reply, unanswered, while no turn runs.
    public func isAnswerable(_ messageID: Int64) -> Bool {
        guard !isTurnRunning, let last = messages.last(where: { $0.role == "assistant" }), last.id == messageID else {
            return false
        }
        return ownerReply(after: messageID) == nil
    }

    /// The owner's message right after `messageID`.
    public func ownerReply(after messageID: Int64) -> String? {
        guard let index = messages.firstIndex(where: { $0.id == messageID }) else { return nil }
        return messages[(index + 1)...].first { $0.role == "user" }?.text
    }

    // MARK: - Lifecycle

    /// Subscribes to reachability and, for a saved conversation, its feed. Idempotent.
    public func start() {
        guard !running else { return }
        running = true
        let reachability = client.reachability
        reachabilityTask = Task { [weak self] in
            for await state in reachability {
                guard let self else { return }
                self.reachability = state
            }
        }
        subscribeFeed()
    }

    /// Ends the subscriptions (the screen went away); a send waiting to resend gives up. The composer's queue only
    /// pauses: a shell that leaves the chat calls `ChatComposerModel.leave()`.
    public func stop() {
        running = false
        feedTask?.cancel()
        reachabilityTask?.cancel()
        feedTask = nil
        reachabilityTask = nil
        resumeWaiters(.stopped)
    }

    /// Hears every change of the feed (the subscription's and any other `store.apply`): the composer's queue reads
    /// the turn's state from it.
    private func watchTurn() {
        store.onApply = { [weak self] in
            self?.countTowerFeed()
            self?.followRunningReply()
            self?.tellMessages()
            self?.onQueueSignal?(.feedChanged)
        }
    }

    private func countTowerFeed() {
        if store.lastWasSnapshot, !store.isKeptCopy { towerNews += 1 }
    }

    /// Keeps `stoppedReply`: without a lease in a whole read, or once the lease went, the newest reply is over. A reply
    /// that arrives just before its lease is not, nor one whose own lease comes back (a late heartbeat hides it).
    private func followRunningReply() {
        let newest = messages.last { $0.role == "assistant" }
        if let lease = feed?.conversation.lease {
            if store.lastWasSnapshot || lease.turnID == leaseTurnID { stoppedReply = nil }
            leaseTurnID = lease.turnID
            holdsLease = true
        } else {
            if store.lastWasSnapshot || holdsLease || newest?.id == stoppedReply?.id {
                stoppedReply = newest?.status == ChatMessageStatus.partial ? newest : nil
            }
            holdsLease = false
        }
        let running = runningReply?.id
        guard running != runningReplyID else { return }
        runningReplyID = running
        onRunningReplyChanged?()
    }

    private func tellMessages() {
        guard let onMessagesChanged else { return }
        let messages = messages
        guard messages != toldMessages else { return }
        toldMessages = messages
        onMessagesChanged()
    }

    private func subscribeFeed() {
        guard running, let conversationID else { return }
        feedTask?.cancel()
        let updates = client.feed(conversationID)
        feedTask = Task { [weak self] in
            for await update in updates {
                guard let self else { return }
                self.store.apply(update)
            }
        }
    }

    /// The first send created this conversation: follow it. Public for a client that learns the new chat's id
    /// before its turn is answered (the phone's relay hears `chat_new` first).
    public func adopt(_ id: Int64) {
        guard conversationID != id else { return }
        conversationID = id
        subscribeFeed()
        onConversationCreated?(id)
    }

    /// The state line's button: Retry or Start runs the start chain.
    public func performStateAction() {
        guard ChatStateLine.content(for: reachability)?.action != nil else { return }
        onStartDaemon?()
    }

    // MARK: - Turn operations

    /// Stops the running turn (the composer's Stop) — distinct from `stop()`, which ends the subscriptions.
    public func cancelTurn() async {
        guard let conversationID, let turnID = runningTurnID else { return }
        onQueueSignal?(.ownerStopped)
        report(try? await client.send(.cancel(conversationID: conversationID, turnID: turnID)))
    }

    public func regenerate(_ id: Int64) async {
        await turn(.regenerate, messageID: id)
    }

    public func edit(_ id: Int64, text: String) async {
        await turn(.edit, messageID: id, text: text)
    }

    public func retry(_ id: Int64) async {
        await turn(.retry, messageID: id)
    }

    public func continueStopped(_ id: Int64) async {
        await turn(.continue, messageID: id)
    }

    public func selectBranch(_ id: Int64) async {
        report(try? await client.send(.branchSelect(messageID: id)))
    }

    /// Marks the newest complete reply read (the list's unread dot), unless the feed holds the read (`holdsRead`).
    public func markRead() async {
        guard let conversationID, reachability == .connected, !holdsRead, let newest = newestCompleteReply,
              newest > lastRead else { return }
        // Marked only once the engine applied it, so a lost read is sent again on the next look.
        if case .applied? = try? await client.send(.read(conversationID: conversationID, messageID: newest)) {
            lastRead = max(lastRead, newest)
        }
    }

    /// Loads the page before the oldest loaded message. A call while one is on its way gets that page's outcome.
    /// `quietly`: the feed's reading place asks, not the reader, so a failure leaves the notice as it is. A page that
    /// both wait for is the reader's.
    @discardableResult
    public func loadEarlier(quietly: Bool = false) async -> ChatEarlierOutcome {
        if let earlierLoad {
            if !quietly { tellsEarlierFailure = true }
            return await earlierLoad.value
        }
        guard let conversationID, let oldest = messages.first?.id else { return .nothing }
        tellsEarlierFailure = !quietly
        isLoadingEarlier = true
        let load = Task {
            let outcome = await self.page(before: oldest, in: conversationID)
            // Before anyone who waits for this page goes on: the next one is theirs to ask for.
            earlierLoad = nil
            isLoadingEarlier = false
            return outcome
        }
        earlierLoad = load
        return await load.value
    }

    private func page(before oldest: Int64, in conversationID: Int64) async -> ChatEarlierOutcome {
        let echo = try? await client.send(.page(conversationID: conversationID, beforeMessageID: oldest))
        // A snapshot meanwhile that dropped the pages (a branch switched) leaves this page leading nowhere.
        guard self.conversationID == conversationID, messages.first?.id == oldest else { return .replaced }
        guard case .applied(.page(let page))? = echo else {
            if tellsEarlierFailure { report(echo) }
            // The phone's relay may refuse before `reachability` says why.
            if case .refused(Self.unreachableCode, _)? = echo { return .offline }
            return reachability == .connected ? .failed : .offline
        }
        defer { tellMessages() }
        guard !page.messages.isEmpty else {
            // The message the page was asked before left the active branch (another device switched it): the pages
            // stitched so far belong to the old branch, so they go and the feed's own `hasMore` decides again.
            if !earlier.isEmpty { rollbacks += 1 }
            dropEarlier()
            return .replaced
        }
        let known = Set(messages.map(\.id))
        let older = page.messages.filter { !known.contains($0.id) }
        earlier = older + earlier
        earlierPageLoaded = true
        earlierHasMore = page.hasMore
        return older.isEmpty ? .replaced : .loaded
    }

    /// A snapshot replaces the feed's page. The loaded messages are one stretch of the active branch, so when the new
    /// page's oldest message is among them, the ones before it are its ancestors (`internal/chatengine/feed.go`
    /// pages one root-to-leaf path) and stay — the old page's included, so a page that slid forward under new replies
    /// leaves no gap. Otherwise (a branch switched above the page, the chat emptied) nothing loaded is known to lead
    /// into it: the older pages go and the feed's own `hasMore` decides again. While the first page is on its way the
    /// same holds, so its anchor stays loaded across a slide and goes with a switch (`loadEarlier` re-checks it).
    private func keepEarlier(replacing current: ChatFeed?, with snapshot: ChatFeed) {
        guard earlierPageLoaded || isLoadingEarlier || !earlier.isEmpty else { return }
        let page = current?.messages ?? []
        let ids = Set(page.map(\.id))
        let loaded = earlier.filter { !ids.contains($0.id) } + page
        guard let first = snapshot.messages.first?.id, let at = loaded.firstIndex(where: { $0.id == first }) else {
            dropEarlier()
            return
        }
        earlier = Array(loaded[..<at])
    }

    private func watchSnapshots() {
        store.willReplace = { [weak self] current, snapshot in self?.keepEarlier(replacing: current, with: snapshot) }
    }

    private func dropEarlier() {
        earlier = []
        earlierPageLoaded = false
        earlierHasMore = false
    }

    /// What a screen keys its `followFocus` task on: every change that may bring the focus or let it be judged.
    public struct FocusKey: Hashable, Sendable {
        let focus: Int64?
        let first: Int64?
        let newest: Int64?
        let isKeptCopy: Bool
        let connected: Bool
    }

    public var focusKey: FocusKey {
        FocusKey(focus: focusMessageID, first: messages.first?.id, newest: messages.last?.id, isKeptCopy: showsKeptCopy,
                 connected: reachability == .connected)
    }

    /// Brings the focused message in, or gives it up (spec §5.4 rule 1): pages back only while it is older than the
    /// first loaded message. A copy kept from before the opening, or on the phone a feed whose newest message is older
    /// than it, judges nothing: the focus waits for the next feed. A page refused offline waits for the reconnect; a
    /// failed one gives the focus up. Both waits share one deadline, `focusPatience` after the focus was set; a page on
    /// its way has its client's own limit. Called whenever `focusKey` changes; a call while one runs leaves it to that
    /// one, which goes on with the focus as it is then.
    public func followFocus() async {
        guard conversationID != nil, !isFollowingFocus else { return }
        isFollowingFocus = true
        defer { isFollowingFocus = false }
        var search = FocusSearch(focus: nil, rollbacks: rollbacks)
        while let focus = focusMessageID {
            if focus != search.focus { search = FocusSearch(focus: focus, rollbacks: rollbacks) }
            switch judge(focus) {
            case .found:
                isFocusWaiting = false
                return
            case .waits:
                return waitForFocus()
            case .missing:
                return abandonFocus()
            case .inEarlierPage:
                if pagesHeldAt == towerNews { return waitForFocus() }
                isFocusWaiting = false
                guard await pageBack(&search) else { return }
            }
        }
    }

    /// One focus's search within a `followFocus` run: `rollbacks` as it began.
    private struct FocusSearch {
        let focus: Int64?
        let rollbacks: Int
        var retriedOffline = false
    }

    /// Loads the page before the first message for `search`; false once the focus waits or is given up.
    private func pageBack(_ search: inout FocusSearch) async -> Bool {
        let first = messages.first?.id
        let wasKeptCopy = showsKeptCopy
        let outcome = await loadEarlier()
        // Another hit was chosen meanwhile, and its own call left it to this run.
        guard focusMessageID == search.focus else { return true }
        switch outcome {
        case .offline:
            // Back already: ask again now, the reconnect's call found this one running. Once: a client that still
            // refuses is left to its next reconnect.
            if reachability == .connected, !search.retriedOffline {
                search.retriedOffline = true
                return true
            }
            waitForNewsOrGiveUp()
        case .failed:
            abandonFocus()
        case .loaded, .nothing, .replaced:
            if showsKeptCopy, outcome != .loaded {
                // The copy may be of a branch the tower has left: only the tower's feed tells.
                waitForNews()
            } else if rollbacks - search.rollbacks > 1 {
                // Once more from where the feed begins, not for ever.
                waitForNewsOrGiveUp()
            } else if messages.first?.id != first || wasKeptCopy {
                return true
            } else {
                abandonFocus()
            }
        }
        return false
    }

    private enum FocusJudgement { case found, waits, missing, inEarlierPage }

    private func judge(_ focus: Int64) -> FocusJudgement {
        let loaded = messages
        guard let first = loaded.first?.id, let newest = loaded.last?.id else { return .waits }
        if loaded.contains(where: { $0.id == focus }) { return .found }
        if focus < first, hasEarlier { return .inEarlierPage }
        if showsKeptCopy || (focusPatience != nil && focus > newest) { return .waits }
        return .missing
    }

    /// Waits for the next `focusKey` change, up to the focus's deadline.
    private func waitForFocus() {
        if isFocusOverdue { return abandonFocus() }
        isFocusWaiting = true
    }

    /// Paging leads no further by itself: waits for the tower's feed or the reconnect.
    private func waitForNews() {
        pagesHeldAt = towerNews
        waitForFocus()
    }

    /// Under a feed the tower sent, a search with no patience (the Mac) waits for nothing more.
    private func waitForNewsOrGiveUp() {
        if focusPatience == nil { return abandonFocus() }
        waitForNews()
    }

    /// One deadline per focus. It ends a wait only: a search whose pages are answered goes on past it.
    private func startFocusDeadline() {
        focusTimer?.cancel()
        focusTimer = nil
        isFocusOverdue = false
        guard let focus = focusMessageID, let patience = focusPatience else { return }
        focusTimer = Task { [weak self, clock] in
            do { try await clock.sleep(for: .seconds(patience)) } catch { return }
            guard !Task.isCancelled, let self else { return }
            isFocusOverdue = true
            if isFocusWaiting, !messages.contains(where: { $0.id == focus }) { abandonFocus() }
        }
    }

    /// The focus will not be shown: its message is missing, its page failed, or the reader went on.
    public func abandonFocus() {
        focusMessageID = nil
    }

    /// What the reader did in this chat and in its composer, for the feed.
    public func readerSignals(of composer: ChatComposerModel) -> ChatReaderSignals {
        ChatReaderSignals(ownSends: ownSends) { composer.edits }
    }

    private func turn(_ mode: ChatTurnMode, messageID: Int64, text: String = "") async {
        guard let conversationID else { return }
        let request = ChatTurnRequest(conversationID: conversationID, mode: mode, messageID: messageID, text: text,
                                      routing: routing, clientKey: UUID().uuidString)
        countOwnSend()
        report(await sendTurn(request))
    }

    /// The reader pressed something that sends a turn (the composer counts its own presses through this).
    func countOwnSend() {
        ownSends += 1
    }

    /// Sends a turn. A send whose answer is lost to a dropped connection (`ChatConnectionError`) goes again at once
    /// with the same `clientKey` — the engine answers a repeated key with its first result, never a second turn. Lost
    /// again, it waits for the client's next `.connected` (shown as "Reconnecting…") up to `reconnectPatience`, then
    /// gives up with the text kept. Any other error is the operation's own failure and is reported, not retried. Nil
    /// only when the screen stopped before an answer came.
    func sendTurn(_ request: ChatTurnRequest) async -> ChatEcho? {
        var resendNow = true
        while true {
            do {
                let echo = try await client.send(.turn(request))
                // An echo with no turn id (the Tune chat's) names no turn: Stop stays the feed's.
                if case .applied(.turn(let started)) = echo, !started.turnID.isEmpty { ownTurnID = started.turnID }
                return echo
            } catch is ChatConnectionError {
                if resendNow {
                    resendNow = false
                    continue
                }
                switch await waitForReconnect() {
                case .reconnected: continue
                case .timedOut:
                    client.turnGivenUp(clientKey: request.clientKey)
                    return .refused(code: Self.unreachableCode, message: Self.unreachableSendLine)
                case .stopped:
                    client.turnGivenUp(clientKey: request.clientKey)
                    return nil
                }
            } catch {
                return .refused(code: "internal", message: Self.couldNotSend)
            }
        }
    }

    /// Records a refusal or failure as the notice; an applied answer clears it.
    func report(_ echo: ChatEcho?) {
        switch echo {
        case .applied?: notice = nil
        case let .refused(code, message)?: notice = Self.refusalLine(code: code, message: message)
        case nil: notice = Self.couldNotSend
        }
    }

    static func refusalLine(code: String, message: String) -> String {
        if code == "busy" { return busyLine }
        return message.isEmpty ? couldNotSend : message
    }

    enum ReconnectOutcome {
        case reconnected, timedOut, stopped
    }

    /// Suspends until the client reports `.connected` again, the patience runs out, or the screen stops.
    private func waitForReconnect() async -> ReconnectOutcome {
        guard running else { return .stopped }
        let id = UUID()
        isReconnecting = true
        let timer = Task { [clock] in
            do { try await clock.sleep(for: Self.reconnectPatience) } catch { return }
            self.resume(id, .timedOut)
        }
        let outcome = await withCheckedContinuation { reconnectWaiters[id] = $0 }
        timer.cancel()
        isReconnecting = !reconnectWaiters.isEmpty
        return outcome
    }

    /// A send is waiting for the chat to be reachable again (tests).
    var isWaitingToResend: Bool { !reconnectWaiters.isEmpty }

    private func resume(_ id: UUID, _ outcome: ReconnectOutcome) {
        reconnectWaiters.removeValue(forKey: id)?.resume(returning: outcome)
    }

    private func resumeWaiters(_ outcome: ReconnectOutcome) {
        let waiters = reconnectWaiters
        reconnectWaiters = [:]
        waiters.values.forEach { $0.resume(returning: outcome) }
    }
}
