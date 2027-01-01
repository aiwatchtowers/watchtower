import ChatUI
import ChatWire
import Foundation
import Observation
import os
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync

/// The Tune sheet's `ChatClient` (inbox redesign spec, "Phone Tune over the hub"): `ChatUI`'s conversation and
/// composer over the four Tune kinds. Each turn runs on the Mac as its own Tune panel runs it; the chat comes back as
/// the `tune_feed` record.
/// - new (`ensureConversation`): `tune_start` for the sheet's folder, `new` false (the newest Tune chat), one client
///   key per sheet so a repeat answers the same chat;
/// - send: `tune_turn`; a refusal (`conversation_busy`, `write_failed`, …) keeps the text in the composer with the
///   hub's sentence; a lost echo goes again under the same client key (the hub answers it `already`);
/// - stop: `tune_cancel`, only for this phone's own running turn (`TuneFeed.ownTurnID`);
/// - the feed: the `tune_feed` record, asked for with `tune_feed_request open` and again every 60 s while shown;
/// - every other operation answers `unsupported` without sending (no pages, pickers, routing or row actions; no
///   edit, regenerate or branches outside a Watchman goal chat whose record says `branches`).
/// A session's Watchman chat runs on the same client: it opens with `watchman_chat_start` for the session and its target
/// (one chat per target on the Mac), then the turns, Stop and the feed are the Tune kinds'. It also takes files, as the
/// main chat does: the draft's pills upload before the turn and go as its `attachment_ids`; a turn refused
/// `attachment_missing` drops the files it carried (the text comes back), any other refusal keeps them.
/// On a tower whose record carries `branches: true` (#3014 D8b) the Watchman chat also edits an owner message and
/// regenerates (or retries) a reply as a `tune_turn` with its `mode` and `message_id`, and switches branches with
/// `tune_branch_select`; the gate is that flag alone, never the siblings (an older tower sends `{1,1}` and no flag).
/// A Mac turn or select on the same chat races these: the one the tower commits first wins, a later edit or
/// regenerate off the branch now shown is refused `conflict` with the tower's sentence (shown, never swallowed), and
/// two selects are last writer wins.
/// A send is kept in `chat_outgoing` until its turn is applied (CHAT-01's phone half, as the main chat's): a kill
/// gives the text back on the next launch, and a refusal after a relaunch comes back as the Tune chat's draft.
@MainActor
@Observable
final class TuneChatClient: ChatClient {
    static let repeatInterval: Duration = RelayChatClient.repeatInterval

    /// The session whose Watchman chat this is, and its target.
    struct WatchmanChat: Equatable {
        let sessionID: Int64
        let targetID: Int64
    }

    let folderID: Int64
    let watchman: WatchmanChat?
    @ObservationIgnored private weak var center: ChatsCenter?
    @ObservationIgnored private let actions: ChatSender
    @ObservationIgnored private let sender: ChatSendCoordinator
    @ObservationIgnored private let deviceID: String?
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void
    /// One key per sheet: a second `tune_start` (a send racing the sheet's own start) answers the same chat.
    @ObservationIgnored private let startKey = UUID().uuidString
    /// The chat the last start answered with (`sheetConversation`).
    @ObservationIgnored private var started: Int64?
    /// The model pick the composer carries for the next turn (`InboxTuneSession`), and its settling: a Retry or a
    /// Regenerate takes the pick as a send does, and the hub's confirmation of the turn that carried it lets the
    /// composer go (a refusal keeps it).
    @ObservationIgnored var pendingPick: () -> ChatRouting? = { nil }
    @ObservationIgnored var pickSettled: (ChatRouting) -> Void = { _ in }
    @ObservationIgnored private var current: ChatReachability = .offline(reason: "")
    @ObservationIgnored private var host = TowerHost.mac
    @ObservationIgnored private var reachabilityWatches: [UUID: AsyncStream<ChatReachability>.Continuation] = [:]
    @ObservationIgnored private var feedWatches: [UUID: FeedWatch] = [:]
    @ObservationIgnored private var ended: Set<UUID> = []
    /// The newest `tune_feed_request` per conversation (its outbox id): refused `not_found`, the chat is gone.
    @ObservationIgnored private var feedRequests: [Int64: String] = [:]
    @ObservationIgnored private let repeats = FeedRepeats()
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "TuneChatClient")

    private struct FeedWatch {
        let conversation: Int64
        let continuation: AsyncStream<ChatFeedUpdate>.Continuation
        var shown: ChatFeed?
        var gone = false
        /// The record held when the feed went: it never brings the feed back, only a newer one does.
        var goneOn: ChatFeed?
    }

    init(
        center: ChatsCenter,
        folderID: Int64,
        watchman: WatchmanChat? = nil,
        deviceID: String?,
        sleep: @escaping @Sendable (Duration) async throws -> Void
    ) {
        self.center = center
        self.folderID = folderID
        self.watchman = watchman
        self.deviceID = deviceID
        self.sleep = sleep
        actions = center.sender
        sender = center.sending
    }

    /// The center's snapshot now (empty once the center is gone).
    private var snapshot: ChatsSnapshot { center?.snapshot ?? ChatsSnapshot() }

    /// The provisional bubble's stage: a Tune send waits in the same outbox (`ChatsCenter.stage(clientKey:)`).
    func sendStage(clientKey: String) -> ChatSendStage { center?.stage(clientKey: clientKey) ?? .sending }

    /// "Waiting for your Mac…" under a stalled send's bubble.
    var waitingForHostLine: String? { ChatText.waitingForHub(host) }
    /// The relay's echo takes a round trip: the bubble shows at once.
    var provisionalDrawDelay: Duration { .zero }

    /// A pick the hub confirmed, shown until the first record that arrives after the answer (the hub stored the pick
    /// before the turn started, so that record is the chat's truth, whatever its routing): the pill never flashes back
    /// to the old model between the answer and that record. A newer confirmed pick replaces an earlier hold.
    private struct HeldPick {
        let pick: ChatRouting
        /// The record the answer came over; any other record ends the hold.
        let over: TuneFeed?
    }

    @ObservationIgnored private var heldPicks: [Int64: HeldPick] = [:]

    /// The pick to show over `tune`'s routing, if any; a record that is not the one the hold began over lets it go.
    private func shownPick(_ tune: TuneFeed) -> ChatRouting? {
        let id = tune.feed.conversation.id
        guard let held = heldPicks[id] else { return nil }
        guard tune == held.over else {
            heldPicks[id] = nil
            return nil
        }
        return held.pick
    }

    /// The hub stored `routing` for `conversation` (it answered the turn, or refused it busy: the pick is written before
    /// the turn spawns): show it, and let the composer's carried pick go.
    private func confirmed(_ routing: ChatRouting, conversation: Int64) {
        heldPicks[conversation] = HeldPick(pick: routing, over: tuneFeed(conversation))
        snapshotChanged()
        pickSettled(routing)
    }

    /// The record of `conversation` the hub published last.
    func tuneFeed(_ conversation: Int64) -> TuneFeed? { snapshot.tuneFeeds[conversation] }

    static let stoppedKind = "tune_stopped"
    static let stoppedLine = "Stopped"

    /// The record as `ChatUI` reads it.
    /// - The running turn is the conversation's lease: with its id only when it is this phone's own (so Stop shows
    ///   only then), with none for the Mac's or another phone's turn.
    /// - The embedded writer stores a reply `partial` from its first row to a Stop: the newest reply while the turn
    ///   lock is held is live (`pending`, streaming); any other `partial` reply was stopped and says so (a part
    ///   drawn from its fallback, "Stopped"), so it never reads as finished nor shows blank.
    /// - Branches (a Watchman goal chat, `branches`): the live reply is the one the record names
    ///   (`runningMessageID`), so a stopped reply at the end of the shown branch keeps its Stopped mark while another
    ///   branch streams; none named yet, none is live. Without `branches` every message reads as the only one of its
    ///   branch, so no switcher shows from the siblings alone.
    static func chatFeed(_ tune: TuneFeed, deviceID: String?, routing held: ChatRouting? = nil) -> ChatFeed {
        let feed = tune.feed
        let live: Int64?
        if tune.branches {
            live = tune.running ? tune.runningMessageID : nil
        } else {
            // Live only when it answers the newest owner message: in the window where the lock is held for a new turn
            // whose rows are not written yet, the older reply is still the stopped one it was.
            let newest = feed.messages.last
            live = tune.running && newest?.role == "assistant" ? newest?.id : nil
        }
        let messages = feed.messages.map { message -> ChatFeed.Message in
            let message = tune.branches ? message : restated(message, siblings: ChatFeed.Siblings())
            guard message.role == "assistant", message.status == ChatMessageStatus.partial else { return message }
            if message.id == live { return restated(message, status: ChatMessageStatus.pending, parts: message.parts) }
            let stopped = ChatPart(kind: stoppedKind, payload: nil, fallback: ChatPartFallback(text: stoppedLine))
            return restated(message, status: message.status, parts: message.resolvedParts + [stopped])
        }
        let c = feed.conversation
        let own = tune.ownTurnID(deviceID: deviceID)
        let conversation = ChatFeed.Conversation(
            id: c.id, title: c.title, project: c.project, routing: held ?? tune.routing ?? c.routing, actualProvider: c.actualProvider,
            actualModel: c.actualModel, routingReason: c.routingReason, liveSlackSince: c.liveSlackSince,
            lease: tune.running ? ChatFeed.Lease(owner: own == nil ? "desktop" : "hub", turnID: own ?? "") : nil
        )
        // `more`: the record holds earlier messages than its window; the phone pages none, so the sheet says where they are.
        return ChatFeed(conversation: conversation, messages: messages, hasMore: tune.more, artifacts: feed.artifacts,
                        actions: feed.actions)
    }

    private static func restated(
        _ m: ChatFeed.Message, status: String? = nil, parts: [ChatPart]? = nil, siblings: ChatFeed.Siblings? = nil
    ) -> ChatFeed.Message {
        ChatFeed.Message(
            id: m.id, role: m.role, text: m.text, textCut: m.textCut, status: status ?? m.status, errorCode: m.errorCode,
            errorMessage: m.errorMessage, createdAt: m.createdAt, siblings: siblings ?? m.siblings, attachments: m.attachments,
            steps: m.steps, parts: parts ?? m.parts, editedArtifacts: m.editedArtifacts,
            readOnly: m.readOnly, pickDropped: m.pickDropped
        )
    }

    /// What the Watchman goal chat's pill offers, from the record's `models`; nil without them (an older tower, or any
    /// other chat): no pill. The rows carry no routing table, so no fallback pair or capability line is drawn.
    func routingCatalog(_ conversation: Int64) -> ChatRoutingCatalog? {
        guard watchman != nil, let models = tuneFeed(conversation)?.models else { return nil }
        var order: [String] = []
        var rows: [String: (name: String, models: [String], caps: ChatProviderCaps)] = [:]
        for model in models {
            var row = rows[model.provider] ?? (model.displayName, [], ChatProviderCaps())
            if rows[model.provider] == nil { order.append(model.provider) }
            if !model.model.isEmpty, !row.models.contains(model.model) { row.models.append(model.model) }
            row.caps.images = row.caps.images || model.images
            row.caps.pdfs = row.caps.pdfs || model.pdf
            rows[model.provider] = row
        }
        return ChatRoutingCatalog(
            providers: order.compactMap { id in
                rows[id].map { ChatRoutingCatalog.Provider(id: id, displayName: $0.name, models: $0.models, caps: $0.caps) }
            },
            status: nil, statusError: nil, capabilitiesKnown: false
        )
    }

    /// The Watchman goal chat's edit, regenerate and branch switcher are on: the tower's record says `branches`.
    func branches(_ conversation: Int64) -> Bool {
        watchman != nil && tuneFeed(conversation)?.branches == true
    }

    /// The Mac takes a message while a turn runs: its record of the Watchman chat has `taken`. An older Mac's has none,
    /// and the composer queues as before; the Inbox Tune chat always does.
    func takesTurnsWhileRunning(_ conversation: Int64) -> Bool {
        watchman != nil && tuneFeed(conversation)?.taken != nil
    }

    /// The sheet's chat: the one `tune_start` (or `watchman_chat_start`) answered, else the one the sheet watches. A
    /// branch select names a message only (the shared switcher's); it goes into this chat, and the tower checks the
    /// message is in it (a message gone answers with the tower's own line).
    private var sheetConversation: Int64? {
        started ?? feedWatches.values.map(\.conversation).min()
    }

    // MARK: - Reachability

    /// The Chats tab's gate, as the main chat's client reads it.
    func setGate(_ gate: ChatsGateModel, host: TowerHost = .mac) {
        self.host = host
        let next = RelayChatClient.reachability(for: gate)
        guard next != current else { return }
        current = next
        reachabilityWatches.values.forEach { $0.yield(next) }
        guard next == .connected else { return }
        Set(feedWatches.values.map(\.conversation)).forEach(requestFeed)
        center?.taken.step()
    }

    nonisolated var reachability: AsyncStream<ChatReachability> {
        let (stream, continuation) = AsyncStream.makeStream(of: ChatReachability.self)
        let id = UUID()
        continuation.onTermination = { [weak self] _ in Task { @MainActor in self?.endReachability(id) } }
        Task { @MainActor [weak self] in self?.startReachability(id, continuation) }
        return stream
    }

    private func startReachability(_ id: UUID, _ continuation: AsyncStream<ChatReachability>.Continuation) {
        guard ended.remove(id) == nil else { return }
        reachabilityWatches[id] = continuation
        continuation.yield(current)
    }

    private func endReachability(_ id: UUID) {
        if reachabilityWatches.removeValue(forKey: id) == nil { ended.insert(id) }
    }

    private var isConnected: Bool { current == .connected }

    // MARK: - The feed

    nonisolated func feed(_ conversation: Int64) -> AsyncStream<ChatFeedUpdate> {
        let (stream, continuation) = AsyncStream.makeStream(of: ChatFeedUpdate.self)
        let id = UUID()
        continuation.onTermination = { [weak self] _ in Task { @MainActor in self?.endFeed(id) } }
        Task { @MainActor [weak self] in self?.startFeed(id, conversation, continuation) }
        return stream
    }

    /// The Tune sheet has no list.
    nonisolated func list() -> AsyncStream<ChatListUpdate> {
        AsyncStream { $0.finish() }
    }

    private func startFeed(_ id: UUID, _ conversation: Int64, _ continuation: AsyncStream<ChatFeedUpdate>.Continuation) {
        guard ended.remove(id) == nil else { return }
        var watch = FeedWatch(conversation: conversation, continuation: continuation)
        if let tune = tuneFeed(conversation) {
            let first = Self.chatFeed(tune, deviceID: deviceID, routing: shownPick(tune))
            continuation.yield(.snapshot(first))
            watch.shown = first
        }
        feedWatches[id] = watch
        requestFeed(conversation)
        repeats.start(conversation, every: Self.repeatInterval, sleep: sleep) { [weak self] in self?.requestFeed(conversation) }
    }

    /// The conversations whose feed is asked for again every 60 s (tests).
    var repeating: Set<Int64> { repeats.running }

    private func endFeed(_ id: UUID) {
        guard let watch = feedWatches.removeValue(forKey: id) else {
            ended.insert(id)
            return
        }
        guard !feedWatches.values.contains(where: { $0.conversation == watch.conversation }) else { return }
        repeats.stop(watch.conversation)
    }

    /// `tune_feed_request open`: the hub publishes the record while the sheet watches it. Nothing while the hub is away.
    private func requestFeed(_ conversation: Int64) {
        guard isConnected else { return }
        Task {
            do {
                feedRequests[conversation] = try await actions(TuneFeedRequestParams(conversationID: conversation, purpose: .open))
            } catch {
                Self.logger.warning("tune feed request not queued: \(String(describing: type(of: error)), privacy: .public)")
            }
        }
    }

    /// The center's snapshot moved: each watched feed yields its record when it changed; a feed request refused
    /// `not_found` (deleted, or no longer a Tune chat) ends its feed as gone.
    func snapshotChanged() {
        let snapshot = self.snapshot
        let gone = Set(feedRequests.compactMap { conversation, action in
            snapshot.failures[action]?.reason == .notFound ? conversation : nil
        })
        gone.forEach { feedRequests[$0] = nil }
        for (id, var watch) in feedWatches {
            if gone.contains(watch.conversation), !watch.gone {
                // A chat the hub no longer has is not asked for again.
                repeats.stop(watch.conversation)
                watch.gone = true
                watch.goneOn = snapshot.tuneFeeds[watch.conversation].map { Self.chatFeed($0, deviceID: deviceID) } ?? watch.shown
                watch.shown = nil
                watch.continuation.yield(.gone)
            } else if let tune = snapshot.tuneFeeds[watch.conversation] {
                // A gone chat is compared without the pill's overlay: a late answer must not bring it back.
                let plain = Self.chatFeed(tune, deviceID: deviceID)
                let feed = Self.chatFeed(tune, deviceID: deviceID, routing: shownPick(tune))
                guard feed != watch.shown, !(watch.gone && plain == watch.goneOn) else { continue }
                if watch.gone {
                    let conversation = watch.conversation
                    repeats.start(conversation, every: Self.repeatInterval, sleep: sleep) { [weak self] in self?.requestFeed(conversation) }
                }
                watch.gone = false
                watch.shown = feed
                watch.continuation.yield(.snapshot(feed))
            }
            feedWatches[id] = watch
        }
    }

    // MARK: - Operations

    /// A turn answered here (not lost) is over: a wait its lost first try left open ends with it.
    func send(_ op: ChatOperation) async throws -> ChatEcho {
        let echo = try await perform(op)
        if case let .turn(request) = op { turnGivenUp(clientKey: request.clientKey) }
        return echo
    }

    func turnGivenUp(clientKey: String) { sender.resendEnded(clientKey: clientKey) }

    private func perform(_ op: ChatOperation) async throws -> ChatEcho {
        switch op {
        case .new:
            guard isConnected else { return offlineRefusal }
            return await start()
        case let .turn(request) where request.mode == .send:
            guard isConnected else { return offlineRefusal }
            return try await turn(request)
        case let .turn(request) where [.edit, .regenerate, .retry].contains(request.mode) && branches(request.conversationID):
            guard isConnected else { return offlineRefusal }
            return try await turn(request)
        case let .branchSelect(messageID):
            // Not kept for a relaunch: a select is idempotent (the tower sets the leaf the message reaches), so an
            // unanswered one shows "could not send" and the next tap repeats it safely; a relaunch drops it.
            guard let conversation = sheetConversation, branches(conversation) else { return unsupported }
            guard isConnected else { return offlineRefusal }
            return await answer(of: TuneBranchSelectParams(conversationID: conversation, messageID: messageID)) { _ in ChatEchoResult.none }
        case let .attach(conversationID, .sealedUpload(upload)) where watchman != nil:
            guard isConnected else { return offlineRefusal }
            return await sender.attach(upload, conversationID: conversationID)
        case let .cancel(conversationID, turnID):
            return await cancel(turnID, conversation: conversationID)
        default:
            return unsupported
        }
    }

    /// Stop on a message whose turn has not started is its Take back that also ends the reply being prepared; one that
    /// started meanwhile is stopped by the same request and stays in the chat.
    private func cancel(_ turnID: String, conversation: Int64) async -> ChatEcho {
        let waits = tuneFeed(conversation)?.taken?.contains {
            $0.turnID == turnID && $0.error.isEmpty && $0.isOwn(deviceID: deviceID)
        } ?? false
        if waits {
            guard isConnected else { return offlineRefusal }
            switch await center?.taken.takeBack(turnID, conversation: conversation, stops: true) {
            case .returned, .inChat, .stopped: return .applied(.none)
            case let .refused(failure): return .refused(code: failure.reason?.rawValue ?? "unreachable", message: failure.message)
            case .unanswered, nil: return .refused(code: "unreachable", message: ChatSendCoordinator.couldNotSend)
            }
        }
        guard tuneFeed(conversation)?.ownTurnID(deviceID: deviceID) == turnID else { return unsupported }
        guard isConnected else { return offlineRefusal }
        return await answer(of: TuneCancelParams(conversationID: conversation, turnID: turnID)) { _ in ChatEchoResult.none }
    }

    private var unsupported: ChatEcho { .refused(code: "unsupported", message: ChatText.onlyOnTower(host)) }

    private var offlineRefusal: ChatEcho {
        if case let .offline(reason) = current, !reason.isEmpty { return .refused(code: "unreachable", message: reason) }
        return .refused(code: "unreachable", message: ChatSendCoordinator.couldNotSend)
    }

    /// `tune_start`: the newest Tune chat, or a new one in the sheet's folder. A Watchman chat: the target's, made on
    /// the first start (`watchman_chat_start`).
    private func start() async -> ChatEcho {
        let read: ([String: JSONValue]?) -> ChatEchoResult? = { result in
            guard case let .integer(id)? = result?["conversation_id"] else { return nil }
            return .conversation(id: id)
        }
        let echo: ChatEcho
        if let watchman {
            let entity = SliceKind.terminalSession.recordName(id: String(watchman.sessionID))
            echo = await answer(of: WatchmanChatStartParams(targetID: watchman.targetID), entity: entity, result: read)
        } else {
            echo = await answer(of: TuneStartParams(folderID: folderID, new: false, clientKey: startKey), result: read)
        }
        if case let .applied(.conversation(id)) = echo {
            started = id
            if let watchman { center?.taken.started(id, session: watchman.sessionID, goal: watchman.targetID) }
        }
        return echo
    }

    /// `tune_turn`, kept in `chat_outgoing` until applied. The applied answer carries no turn id for the model to
    /// keep: Stop comes from the record alone (`chatFeed`), so a stale id never offers Stop on someone else's turn.
    /// Its `owner_message_id` goes on as the started turn's message (empty turn id, no reply id): the provisional
    /// bubble then waits for that row, never an older one with the same text.
    /// An edit or a regenerate (a retry is the tower's regenerate) goes the same way with its `mode` and `message_id`;
    /// a regenerate carries no text and no files.
    private func turn(_ request: ChatTurnRequest) async throws -> ChatEcho {
        let mode = request.mode == .retry ? ChatTurnMode.regenerate : request.mode
        // A reply stopped at the provider's quota is never regenerated (provider-fallback.md); the tower refuses it too.
        if mode == .regenerate, let id = request.messageID,
           tuneFeed(request.conversationID)?.feed.messages.first(where: { $0.id == id })?.errorCode == InboxTuneSession.quotaExhausted {
            return .refused(code: "invalid_params", message: Self.quotaStoppedLine)
        }
        // One turn at a time: a fixed answer while a send of this chat is still on its way waits (the hold says so).
        guard !sender.isSending(request.conversationID) else {
            return .refused(code: "conversation_busy", message: ChatText.waitingForHub(host))
        }
        // A fixed answer (a card's) carries no draft: nothing of the kept draft is settled by it; nor is it by a queued
        // message, whose text left the field when it was queued.
        let draft = request.draft.map { ChatDraft(text: $0.text, quotes: $0.quoteDrafts) }
        // Only the Watchman chat takes files: the composer's own send carries the staged pills (a queued message only
        // the files frozen with it), as the main chat's `RelayChatClient.turn` picks them.
        let takesFiles = watchman != nil && mode != .regenerate
        let frozenKey = takesFiles ? request.draft?.frozenFilesKey : nil
        let files: [ComposerAttachment] = if let frozenKey {
            center?.drafts.frozenFiles(frozenKey) ?? []
        } else if takesFiles, request.draft != nil {
            center?.drafts.draft(request.conversationID).attachments ?? []
        } else {
            []
        }
        if let over = ComposerAttachment.overCap(files) { return over }
        // A Retry, a Regenerate and a fixed answer (a question card's: a send with no draft) take the composer's pick as
        // their own; a send, an edit and a queued message carry what they were given when they were made (a pick made
        // after a message was queued is not that message's).
        let takesPick = mode == .regenerate || (mode == .send && request.draft == nil)
        let routing = watchman == nil ? nil : request.routing ?? (takesPick ? pendingPick() : nil)
        let send = ChatSendCoordinator.Request(
            conversationID: request.conversationID, mode: mode, messageID: mode == .send ? nil : request.messageID,
            text: mode == .regenerate ? "" : request.text, attachments: files,
            routing: routing, draft: draft,
            attachmentIDs: takesFiles ? request.attachmentIDs : [], restoresDraft: false, tune: true,
            watchman: watchman != nil,
            ownerMessageFloor: ownerMessageFloor(request.conversationID),
            queued: request.draft?.queued ?? false
        )
        switch await sender.sendTurn(send, clientKey: request.clientKey) {
        case let .applied(_, result):
            if let frozenKey { center?.drafts.forgetFrozenFiles(frozenKey) }
            if let routing { confirmed(routing, conversation: request.conversationID) }
            // A regenerate writes no owner message: the one it names is the replaced reply's, already shown.
            guard mode != .regenerate, case let .integer(id)? = result?["owner_message_id"], id > 0 else { return .applied(.none) }
            return .applied(.turn(ChatTurnStarted(userMessageID: id, assistantMessageID: 0, turnID: "")))
        case .refused(.attachmentMissing, _):
            center?.drafts.dropSent(files, frozenKey: frozenKey)
            return .refused(code: "attachment_missing", message: Self.filesExpiredLine)
        case let .refused(reason, message):
            // The hub writes the pick before it spawns the turn: a busy answer (the Mac or the runner has the chat) left
            // it stored, and the owner's text comes back with a pick the hub already holds. Every other refusal is not
            // told apart by its reason (a precheck refuses before the write, a failed spawn after it), so it stays carried.
            if reason == .conversationBusy, let routing { confirmed(routing, conversation: request.conversationID) }
            return RelayChatClient.refusal(reason, message)
        case .lost: throw RelayAnswerLost()
        }
    }

    /// The newest owner message before a send goes: the feed's, or the last one the Mac named while its row is not in
    /// the feed yet (as `ChatComposerModel.startProvisional` floors its own bubble).
    private func ownerMessageFloor(_ conversation: Int64) -> Int64? {
        let shown = tuneFeed(conversation)?.feed.messages.last { $0.role == "user" }?.id
        return [shown, sender.lastOwnerMessages[conversation]].compactMap { $0 }.max()
    }

    static let filesExpiredLine = "Attached files expired — attach them again"
    /// The tower's own refusal of a quota-stopped reply's regenerate (`tuneQuotaStoppedMessage`).
    static let quotaStoppedLine =
        "This reply stopped at the provider's usage limit, so it cannot be regenerated — send a new message instead"

    private func answer<P: ActionParams>(
        of params: P,
        entity: String? = nil,
        result: ([String: JSONValue]?) -> ChatEchoResult?
    ) async -> ChatEcho {
        switch await sender.request(params, entity: entity) {
        case let .applied(values):
            guard let read = result(values) else { return .refused(code: "internal", message: ChatSendCoordinator.couldNotSend) }
            return .applied(read)
        case let .failed(failure):
            return RelayChatClient.refusal(failure.reason, failure.message)
        case .lost:
            return .refused(code: "unreachable", message: ChatSendCoordinator.couldNotSend)
        }
    }
}
