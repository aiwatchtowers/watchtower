import ChatUI
import ChatWire
import Foundation
import GRDB
import Observation
import os
import UIKit
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync

/// A chat screen pushed on the Chats tab's stack (iPhone chat spec §6.2): one conversation, or a new chat (`new`).
/// `messageID` is a search hit's message, which the conversation screen scrolls to.
struct ChatRoute: Hashable {
    /// 0 is a new chat, as on the hub (`chat_feed_request` id 0 names no conversation).
    let id: Int64
    var messageID: Int64?

    static let new = Self(id: 0)

    var isNew: Bool { id == 0 }
}

/// Sends one chat action through the hub's outbox and returns its action id (the key its echo comes back under).
/// Chat actions carry no entity (spec §4.5), except the start of a session's Watchman chat, which names its session.
struct ChatSender {
    let send: @MainActor (ActionKind, String?, [String: JSONValue]) async throws -> String

    @MainActor
    @discardableResult
    func callAsFunction<P: ActionParams>(_ params: P, entity: String? = nil) async throws -> String {
        try await send(P.actionKind, entity, try params.wireParams())
    }

    @MainActor
    static func through(_ outbox: ActionOutbox) -> Self {
        Self { kind, entity, params in
            try await outbox.enqueue(kind: kind, entityRecordName: entity, params: params)
        }
    }
}

/// A chat action the hub refused (its echo's reason and message).
struct ChatActionFailure: Equatable, Sendable {
    let reason: ActionReason?
    let message: String
}

/// One `chat_feed` record as decoded, with the payload the offline copy keeps.
struct ChatFeedEntry: Equatable, Sendable {
    let feed: ChatFeed
    let payload: Data
    /// The replica's seq of the record: a record put again with the same payload is still one received anew (#3461).
    var seq: Int64 = 0
}

/// One `chat_page` record as decoded, with the payload the offline copy keeps.
struct ChatPageEntry: Equatable, Sendable {
    let page: ChatPage
    let payload: Data
}

extension ChatList {
    /// The projects a new chat may be started in; nil when the hub could not read its chats: its lists are then empty
    /// and say nothing about the projects.
    var readProjects: [Project]? { error == nil ? projects : nil }
}

/// What the Chats tab reads from this hub's replica in one snapshot: the `chat_list` record, the `chat_search`
/// records by the query they answer, the watched and prefetched feeds and the pages, the chat actions the hub
/// refused, and the newest chat action the hub refused for want of the `chat` grant.
struct ChatsSnapshot: Equatable {
    var list: ChatList?
    var searches: [String: ChatSearch] = [:]
    /// The refusal's message while the newest chat action this phone sent was refused with `device_not_allowed`.
    var refusal: String?
    /// When the phone made the refused action (`PendingAction.createdAt`); nil without `refusal`.
    var refusalAt: Date?
    /// `chat_feed` records by conversation.
    var feeds: [Int64: ChatFeedEntry] = [:]
    /// `chat_page` records by conversation, then by the message they come before.
    var pages: [Int64: [Int64: ChatPageEntry]] = [:]
    /// `tune_feed` records by conversation: the watched Inbox Tune chats.
    var tuneFeeds: [Int64: TuneFeed] = [:]
    /// The chat actions the hub refused, by action id.
    var failures: [String: ChatActionFailure] = [:]
    /// The chat actions still waiting in the outbox (no final echo yet), by action id.
    var queued: [String: QueuedChatAction] = [:]

    nonisolated static func read(
        from db: Database, store: ReplicaStore, cache: ReplicaDecodeCache, records: ChatRecordCache
    ) throws -> Self {
        let versions = try store.kindVersions([.chatList, .chatSearch], from: db)
        var snapshot = Self()
        snapshot.list = try cache.value(ChatList.recordName, version: versions[.chatList] ?? 0) {
            guard let payload = try store.payload(forRecordName: ChatList.recordName, from: db) else { return nil }
            return try? ChatList.decode(payload: payload)
        }
        snapshot.searches = try cache.value(SliceKind.chatSearch.rawValue, version: versions[.chatSearch] ?? 0) {
            let decoded = try store.payloads(of: .chatSearch, from: db).compactMap { try? ChatSearch.decode(payload: $0) }
            return Dictionary(decoded.map { ($0.query, $0) }) { _, newer in newer }
        }
        let seqs = try store.recordSeqs(of: .chatFeed, from: db)
            .merging(try store.recordSeqs(of: .chatPage, from: db)) { $1 }
            .merging(try store.recordSeqs(of: .tuneFeed, from: db)) { $1 }
        try records.refresh(seqs) { name in try store.payload(forRecordName: name, from: db) }
        (snapshot.feeds, snapshot.pages, snapshot.tuneFeeds) = records.decoded()
        let pending = try store.pendingActions(from: db)
        snapshot.refusal = Self.refusal(in: pending)
        snapshot.refusalAt = snapshot.refusal == nil ? nil : pending
            .filter { ChatsCenter.chatKinds.contains($0.action.kind) }.map(\.createdAt).max()
        snapshot.failures = Self.failures(in: pending)
        for row in pending where row.state == .pending && ChatsCenter.chatKinds.contains(row.action.kind) {
            snapshot.queued[row.id] = QueuedChatAction(kind: row.action.kind, params: row.action.params, echoStatus: row.echoStatus)
        }
        return snapshot
    }

    /// The newest chat action's refusal for the grant; nil when that action went or waits.
    nonisolated static func refusal(in pending: [PendingAction]) -> String? {
        guard let newest = pending.filter({ ChatsCenter.chatKinds.contains($0.action.kind) }).max(by: { $0.createdAt < $1.createdAt }),
              newest.state == .failed, newest.reason == .deviceNotAllowed
        else { return nil }
        return newest.hubMessage ?? ""
    }

    nonisolated static func failures(in pending: [PendingAction]) -> [String: ChatActionFailure] {
        var failures: [String: ChatActionFailure] = [:]
        for row in pending where row.state == .failed && ChatsCenter.chatKinds.contains(row.action.kind) {
            // No sentence of the hub's: the reason's, else empty for the chat's own line.
            failures[row.id] = ChatActionFailure(reason: row.reason, message: row.hubMessage ?? row.reason?.failureText ?? "")
        }
        return failures
    }
}

/// The decoded chat feeds and pages by record name, each kept while its envelope's seq holds: a streaming feed
/// re-opens only itself, never the twenty prefetched ones beside it. Names gone from the replica leave with it.
final class ChatRecordCache: @unchecked Sendable {
    private enum Entry {
        case feed(Int64, ChatFeedEntry)
        case page(Int64, Int64, ChatPageEntry)
        case tune(Int64, TuneFeed)
        case undecodable
    }

    private let lock = NSLock()
    private var entries: [String: (seq: Int64, entry: Entry)] = [:]
    private let notifications: NotificationCenter
    private var observers: [any NSObjectProtocol] = []

    /// Decoded chat text does not outlive the unlocked foreground (`ReplicaDecodeCache`'s rule): every entry goes
    /// at the lock and in the background, and the next read opens the records again.
    init(notifications: NotificationCenter = .default) {
        self.notifications = notifications
        observers = [
            UIApplication.protectedDataWillBecomeUnavailableNotification, UIApplication.didEnterBackgroundNotification
        ].map { name in
            notifications.addObserver(forName: name, object: nil, queue: nil) { [weak self] _ in self?.dropAll() }
        }
    }

    deinit {
        for observer in observers {
            notifications.removeObserver(observer)
        }
    }

    func dropAll() {
        lock.withLock { entries = [:] }
    }

    /// Opens every name in `seqs` whose seq moved; drops the names no longer there.
    func refresh(_ seqs: [String: Int64], payload: (String) throws -> Data?) throws {
        let known = lock.withLock { entries.mapValues(\.seq) }
        var fresh: [String: (seq: Int64, entry: Entry)] = [:]
        for (name, seq) in seqs where known[name] != seq {
            guard let data = try payload(name) else { continue }
            fresh[name] = (seq, Self.decode(name: name, data: data, seq: seq))
        }
        lock.withLock {
            entries = entries.filter { seqs[$0.key] != nil }.merging(fresh) { $1 }
        }
    }

    func decoded() -> (feeds: [Int64: ChatFeedEntry], pages: [Int64: [Int64: ChatPageEntry]], tunes: [Int64: TuneFeed]) {
        lock.withLock {
            var feeds: [Int64: ChatFeedEntry] = [:]
            var pages: [Int64: [Int64: ChatPageEntry]] = [:]
            var tunes: [Int64: TuneFeed] = [:]
            for (_, value) in entries {
                switch value.entry {
                case let .feed(id, entry): feeds[id] = entry
                case let .page(id, before, entry): pages[id, default: [:]][before] = entry
                case let .tune(id, tune): tunes[id] = tune
                case .undecodable: break
                }
            }
            return (feeds, pages, tunes)
        }
    }

    /// `chat_feed-<conversation>`, `chat_page-<conversation>-<before>` and `tune_feed-<conversation>`.
    private static func decode(name: String, data: Data, seq: Int64) -> Entry {
        let parts = name.split(separator: "-").dropFirst().compactMap { Int64($0) }
        if name.hasPrefix(SliceKind.chatFeed.rawValue + "-"), parts.count == 1, let feed = try? ChatFeed.decode(payload: data) {
            return .feed(parts[0], ChatFeedEntry(feed: feed, payload: data, seq: seq))
        }
        if name.hasPrefix(SliceKind.chatPage.rawValue + "-"), parts.count == 2, let page = try? ChatPage.decode(payload: data) {
            return .page(parts[0], parts[1], ChatPageEntry(page: page, payload: data))
        }
        if name.hasPrefix(SliceKind.tuneFeed.rawValue + "-"), parts.count == 1, let tune = try? TuneFeed.decode(payload: data) {
            return .tune(parts[0], tune)
        }
        return .undecodable
    }
}

/// One hub's chats on the phone (iPhone chat spec §6, unified chat spec §6.3): the replica's chat records under one
/// observation, the sender every chat action goes through, the drafts, the sends with their uploads, the offline copy
/// with its prefetch, and the `ChatClient` the `ChatUI` screens run on (`RelayChatClient`) with the list's model.
/// Owned by the `HubSession`, so a pending delete or a send waiting for its echo survive the tab switch.
@MainActor
@Observable
final class ChatsCenter {
    nonisolated static let chatKinds: Set<ActionKind> = [
        .chatNew, .chatTurn, .chatCancel, .chatFeedRequest, .chatPage, .chatSearch, .chatRead, .chatBranchSelect,
        .chatManage, .chatActionAnswer, .chatEntitySearch, .chatSkillsList,
        // The Inbox Tune kinds go through the same sender, echoes and refusals (`TuneChatClient`).
        .tuneStart, .tuneTurn, .tuneCancel, .tuneFeedRequest,
        // A session's Watchman chat opens with its own kind and then runs on the Tune kinds; its branch switcher
        // sends `tune_branch_select` (#3014).
        .watchmanChatStart, .tuneBranchSelect
    ]

    private(set) var snapshot = ChatsSnapshot()
    /// The sends (by client key) whose queued row carried the hub's `received` echo in this run (`stage(clientKey:)`).
    private var receivedKeys: Set<String> = []
    /// Off in the demo: its hub answers each open at once from memory, and a prefetch would only write feeds nobody asked for.
    @ObservationIgnored var prefetches = true
    /// `createdAt` (the phone's clock, like `ChatsSnapshot.refusalAt`) of the newest chat action applied this run.
    private var appliedChatAt: Date?
    @ObservationIgnored let sender: ChatSender
    let drafts = ChatDraftStore()
    /// Where the reader left this hub's chats; the app gives it (`AppEnvironment.add`).
    var readingPlaces: ChatReadingPlaceStore?
    let sending: ChatSendCoordinator
    /// The Watchman chats' messages the Mac took and has not started: their bubbles, Take back, and the text of one
    /// that could not start.
    let taken: ChatTakenMessages
    /// Hears a new chat saved by its first send: the Chats tab hands it to the navigation (`AppNavigation.adoptNewChat`),
    /// which outlives the screen a fold rebuilds.
    @ObservationIgnored var onNewChatCreated: ((_ conversation: Int64) -> Void)?
    let copy: ChatOfflineCopy
    /// The hub's copy file did not open: the tab runs on an in-memory copy and says so (`copyNotice`).
    let copyUnavailable: Bool
    let prefetch: ChatPrefetcher
    /// Where picked files wait in plaintext until their upload is applied.
    @ObservationIgnored let staging: URL
    /// The Chats list's search field, kept with the hub like the list's model.
    var listQuery = ""
    @ObservationIgnored let decodeCache = ReplicaDecodeCache()
    @ObservationIgnored let recordCache = ChatRecordCache()
    @ObservationIgnored private var filesClosed = false
    @ObservationIgnored private var cancellable: ResilientObservation?
    /// The replica the observation reads (`start`); the client reads a record from it before the first snapshot.
    @ObservationIgnored private var replica: ReplicaStore?
    @ObservationIgnored private var relayClient: RelayChatClient?
    /// The conversation screens' composers on screen (held weakly).
    @ObservationIgnored private var liveComposers: [WeakComposer] = []
    /// The open Tune sheets (held weakly), told of every snapshot and every draft change.
    @ObservationIgnored private var tuneSessions: [WeakTuneSession] = []
    @ObservationIgnored private var chatList: ChatListModel?
    /// The open screens' routing pills (held weakly), so every list update reaches their catalog.
    @ObservationIgnored private var routings: [WeakRouting] = []
    /// The composer each conversation's screen keeps (0 is a new chat), registered when the screen shows
    /// (`register`): a late-returned queued message goes into it while it lives and has not left.
    @ObservationIgnored private var composers: [Int64: WeakComposer] = [:]
    /// Every New chat screen's composer built (held weakly), the ones a fold or a SwiftUI rebuild threw away too: one
    /// of them sending with no conversation yet is a New chat send still on its way (`isNewChatUnfinished`).
    @ObservationIgnored private var newChatComposers: [WeakComposer] = []
    @ObservationIgnored private var reachability: (@MainActor () -> Bool)?
    /// The copy's writes, one after another: an older snapshot never overwrites a newer one.
    @ObservationIgnored private var copyWrites: Task<Void, Never>?
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "ChatsCenter")

    /// `sleep` times the sends' and the requests' patience, the feed's repeat, the prefetch and the list's Undo window;
    /// tests step it by hand.
    /// `copy` is the hub's offline copy (in memory when nil).
    init(
        sender: ChatSender,
        uploads: ChatUploads = .none,
        copy: ChatOfflineCopy? = nil,
        copyUnavailable: Bool = false,
        withdraw: @escaping ChatWithdraw = { _ in .withdrawn },
        staging: URL = ChatAttachmentPrep.stagingDirectory(hubID: "default"),
        now: @escaping @MainActor () -> Date = { Date() },
        sleep: @escaping @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    ) {
        self.sender = sender
        self.sleep = sleep
        let copy = copy ?? ChatOfflineCopy.inMemory()
        self.copy = copy
        self.copyUnavailable = copyUnavailable
        sending = ChatSendCoordinator(sender: sender, uploads: uploads, drafts: drafts, copy: copy, withdraw: withdraw, sleep: sleep)
        taken = ChatTakenMessages(copy: copy, isDurable: !copyUnavailable)
        self.staging = staging
        prefetch = ChatPrefetcher(sender: sender, copy: copy, now: now, sleep: sleep)
        prefetch.onPatience = { [weak self] in self?.stepPrefetch() }
        sending.ownsDraft = { [weak self] conversation, key in self?.hasLiveComposer(conversation, sending: key) ?? false }
        sending.onPendingChange = { [weak self] in
            self?.tuneSessions.forEach { $0.session?.updateHold() }
            self?.taken.step()
        }
        sending.onTuneApplied = { [weak self] send, result in self?.taken.applied(send, result: result) }
        sending.returnsInDraft = { [weak self] in self?.taken.returnsInDraft($0) ?? [] }
        sending.onRestored = { [weak self] in self?.taken.restored($0) }
        taken.center = self
        drafts.onChange = { [weak self] id in
            self?.tuneSessions.forEach { $0.session?.draftChanged(id) }
            self?.taken.draftChanged(id)
        }
        sending.onNewChatCreated = { [weak self] id in
            self?.client.newChatCreated(id)
            self?.onNewChatCreated?(id)
        }
        drafts.load(Self.keptDraftFiles(copy))
        drafts.onFilesChange = { conversation, files in Self.keepDraftFiles(files, conversation: conversation, in: copy) }
    }

    /// The draft files a previous run kept (#3015): one the hub holds as its uploaded pill, one not uploaded yet while
    /// its plaintext is still there, under a fresh upload id (the old one may be a finished record on the hub). Read
    /// before any kept send is recovered, which puts its own files ahead of these.
    private static func keptDraftFiles(_ copy: ChatOfflineCopy) -> [Int64: [ComposerAttachment]] {
        let kept: [Int64: [ChatOutgoingSend.File]]
        do {
            kept = try copy.draftFiles()
        } catch {
            logger.error("kept draft files unreadable: \(String(describing: type(of: error)), privacy: .public)")
            return [:]
        }
        return kept.mapValues { files in
            files.compactMap { file in
                let url = URL(fileURLWithPath: file.path)
                if let id = file.attachmentID {
                    return ComposerAttachment(id: file.id, name: file.name, mime: file.mime, size: file.size, file: url, state: .uploaded(id))
                }
                guard FileManager.default.fileExists(atPath: file.path) else { return nil }
                return ComposerAttachment(id: UUID().uuidString, name: file.name, mime: file.mime, size: file.size, file: url)
            }
        }
    }

    private static func keepDraftFiles(_ files: [ComposerAttachment], conversation: Int64, in copy: ChatOfflineCopy) {
        let kept = files.map { file -> ChatOutgoingSend.File in
            let id: Int64? = if case let .uploaded(id) = file.state { id } else { nil }
            return ChatOutgoingSend.File(id: file.id, name: file.name, mime: file.mime, size: file.size, path: file.file.path, attachmentID: id)
        }
        do {
            try copy.saveDraftFiles(kept, conversation: conversation)
        } catch {
            logger.error("draft files not kept: \(String(describing: type(of: error)), privacy: .public)")
        }
    }

    /// The Chats tab's line while the copy is off (nil otherwise).
    var copyNotice: String? { copyUnavailable ? ChatText.copyUnavailableLine : nil }

    /// The chat screens' client: the relay through this hub, built once.
    var client: RelayChatClient {
        if let relayClient { return relayClient }
        let client = RelayChatClient(center: self, sender: sending, replica: replica, offline: copy, sleep: sleep)
        relayClient = client
        return client
    }

    /// One Inbox Tune sheet: its client over the Tune kinds for `folderID`, sent from `deviceID` (this phone, so Stop
    /// shows only for its own turn), and the conversation and composer on it. The conversation is the newest Tune
    /// chat, which the session asks for once the hub answers (`tune_start`, `new` false).
    func tuneSession(folderID: Int64, deviceID: String?) -> InboxTuneSession {
        session(TuneChatClient(center: self, folderID: folderID, deviceID: deviceID, sleep: sleep))
    }

    /// One session's Watchman chat (`watchman_chat_start` for its target), on the same sheet machinery as Tune.
    func watchmanChat(sessionID: Int64, targetID: Int64, deviceID: String?) -> InboxTuneSession {
        let chat = TuneChatClient.WatchmanChat(sessionID: sessionID, targetID: targetID)
        return session(TuneChatClient(center: self, folderID: 0, watchman: chat, deviceID: deviceID, sleep: sleep))
    }

    private func session(_ client: TuneChatClient) -> InboxTuneSession {
        let folderID = client.folderID
        let conversation = ChatConversationModel(client: client, conversationID: nil, clock: SleepClock(sleep: sleep))
        let session = InboxTuneSession(center: self, folderID: folderID, client: client, conversation: conversation)
        tuneSessions.removeAll { $0.session == nil }
        tuneSessions.append(WeakTuneSession(session: session))
        return session
    }

    // MARK: What `ChatTakenMessages` asks

    /// Whether the hub can be asked now (yes while nothing says otherwise).
    var isReachable: Bool { reachability?() ?? true }

    /// A send of the chat has not settled its draft yet: on its way, or a composer is still taking its answer.
    func isSendUnsettled(_ conversation: Int64) -> Bool {
        if let turn = sending.pending[conversation], !turn.isApplied { return true }
        return liveComposers.contains {
            $0.composer?.conversation.conversationID == conversation && $0.composer?.inFlightKey != nil
        }
    }

    /// What is typed in the chat's open field, into the kept draft: a text put ahead of it then keeps it.
    func keepOpenDraft(_ conversation: Int64) {
        shownSessions(conversation).forEach { $0.keepDraft() }
    }

    func isTuneChatShown(_ conversation: Int64) -> Bool { !shownSessions(conversation).isEmpty }

    private func shownSessions(_ conversation: Int64) -> [InboxTuneSession] {
        tuneSessions.compactMap(\.session).filter { $0.isShown && $0.conversation.conversationID == conversation }
    }

    /// The Chats list's model, kept with the hub so a delete waiting for its Undo survives the tab switch.
    var listModel: ChatListModel {
        if let chatList { return chatList }
        let model = ChatListModel(client: client, clock: SleepClock(sleep: sleep))
        // The list the center holds now, so the first frame has its rows; the client's stream follows.
        if let list = snapshot.list { model.store.apply(.snapshot(list)) }
        chatList = model
        return model
    }

    func readingPlace(_ key: String) -> ChatReadingPlace? {
        readingPlaces.map { ChatReadingPlace(key: key, store: $0) }
    }

    /// The models of one conversation screen: a saved chat, or a new one (`ChatRoute.new`). The composer starts from
    /// the conversation's kept draft (what was typed before, or a send a relaunch gave back).
    func conversation(_ route: ChatRoute) -> (ChatConversationModel, ChatComposerModel) {
        let conversation = ChatConversationModel(
            client: client, conversationID: route.isNew ? nil : route.id, clock: SleepClock(sleep: sleep)
        )
        // Before the hit: its wait is measured from the moment it is set.
        conversation.focusPatience = TimeInterval(RelayChatClient.recordPatience.components.seconds)
        conversation.focusMessageID = route.messageID
        if route.isNew { client.follow(conversation) }
        let composer = ChatComposerModel(conversation: conversation)
        if route.isNew { newChatComposers = newChatComposers.filter { $0.composer != nil } + [WeakComposer(composer: composer)] }
        let draft = drafts.draft(route.id)
        composer.absorb(ChatComposerDraft(text: draft.text, quotes: draft.quotes, clientKey: draft.clientKey))
        composer.editing = draft.editing
        composer.routing = draft.routing
        composer.projectID = draft.projectID
        if let projects = snapshot.list?.readProjects { composer.offerProjects(projects) }
        composer.shellFileHooks = ChatShellFileHooks(
            freeze: { [weak self, weak conversation] in
                self?.drafts.freezeStagedFiles(conversation: conversation?.conversationID ?? 0)
            },
            restore: { [weak self] key in self?.drafts.restoreFrozenFiles(key) },
            discard: { [weak self] key in self?.drafts.discardFrozenFiles(key) }
        )
        // A queued message on its way when the screen was left comes back unsent: into the chat's open composer, or
        // its kept draft (with its key).
        composer.onLateReturn = { [weak self, weak conversation, weak composer] returned in
            self?.keepLateReturn(returned, conversation: conversation?.conversationID ?? 0, from: composer)
        }
        // A Send applied after the screen was left: out of the chat's open composer, or its key out of the kept draft.
        composer.onLateApplied = { [weak self, weak conversation, weak composer] sent in
            self?.dropLateApplied(sent, conversation: conversation?.conversationID ?? 0, from: composer)
        }
        return (conversation, composer)
    }

    /// The screen shows `composer` (its `onAppear`; a Tune sheet once its chat is open): a late return of the chat goes
    /// into it. Not at build time: a SwiftUI rebuild of the screen builds models it throws away (only the first
    /// `@State` value is kept).
    func register(_ composer: ChatComposerModel, for conversation: Int64) {
        composers[conversation] = WeakComposer(composer: composer)
    }

    /// A queued message of `conversation` that came back after its screen was left (`ChatComposerModel.leave()`):
    /// into the chat's composer when a newer one is open, so its next keepDraft keeps it; else ahead of the kept text
    /// and quotes, with its key while it is the whole draft, for the composer built when the chat opens again. While the
    /// draft keeps a Watchman edit (`keepsEditApart`: the Watchman chat's sheet) it joins the follow-up that edit set
    /// aside, files included, never the edit's words or tray, so Cancel Edit brings it back (#3014, CHAT-01). A main
    /// chat's recovered edit has no follow-up apart: the message joins the field there, as it always did.
    func keepLateReturn(
        _ returned: ChatComposerDraft,
        conversation: Int64,
        from left: ChatComposerModel?,
        keepsEditApart: Bool = false
    ) {
        if let open = composers[conversation]?.composer, open !== left, !open.hasLeft {
            open.absorb(returned)
            return
        }
        mergeReturned(returned, conversation: conversation, keepsEditApart: keepsEditApart)
    }

    /// A message's text back into the kept draft, ahead of what is there (`keepLateReturn`, `ChatTakenMessages`).
    func mergeReturned(_ returned: ChatComposerDraft, conversation: Int64, keepsEditApart: Bool) {
        // The files its frozen sets put back, by their ids: none for a set already gone (`attachment_missing`).
        let returnedIDs = drafts.takeReturnedFiles(returned.frozenFileKeys)
        drafts.update(conversation) { draft in
            // The returned message's own files are already back ahead of the staged ones (`restore`): the rest were
            // staged since, and make the draft a new message.
            guard keepsEditApart, draft.editing != nil else {
                let staged = draft.attachments.count > returned.frozenFileCount
                let kept = ChatComposerDraft(text: draft.text, quotes: draft.quotes, hasShellFiles: staged,
                                             clientKey: draft.clientKey)
                let merged = returned.followed(by: kept)
                // The keyed message the field held keeps its place (counted from the end, and the return goes in
                // front) only while the field's text is in the merge; an empty field's carried place is stale.
                let fieldHeld = kept.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil
                    : ChatDraftAside(text: draft.text, quotes: draft.quotes, clientKey: draft.clientKey,
                                     carried: draft.carried).held
                draft.text = merged.text
                draft.quotes = merged.quotes
                draft.clientKey = merged.clientKey
                draft.carried = merged.clientKey == nil ? fieldHeld : nil
                return
            }
            // A kept edit holds the field: its own files came back into the edit's tray, so they move to the follow-up.
            let files = draft.attachments.filter { returnedIDs.contains($0.id) }
            draft.attachments.removeAll { returnedIDs.contains($0.id) }
            let aside = draft.followUp
            let kept = ChatComposerDraft(text: aside.text, quotes: aside.quotes, hasShellFiles: !aside.attachments.isEmpty,
                                         clientKey: aside.clientKey)
            let merged = returned.followed(by: kept)
            // Not one message any more: it carries the keyed one either held, the aside's (its tail) first.
            let returnedHeld = returned.clientKey.map {
                ChatDraftAside.Carried(key: $0, text: returned.text, quoteIDs: returned.quotes.map(\.id))
                    .behind(aside.text, of: returned.text, separator: "\n\n")
            }
            draft.followUp = ChatDraftAside(
                text: merged.text, quotes: merged.quotes,
                attachments: files + aside.attachments.filter { file in !files.contains { $0.id == file.id } },
                clientKey: merged.clientKey, carried: merged.clientKey == nil ? aside.held ?? returnedHeld : nil
            )
        }
    }

    /// A Send of `conversation` the hub applied after its screen was left (`ChatComposerModel.onLateApplied`): out of the
    /// chat's open composer when a newer one shows it, else only its key out of the kept draft. The kept text and
    /// quotes are the coordinator's: it settled them on the same applied echo (its composer was off screen,
    /// `ChatSendCoordinator.ownsDraft`), so taking the text out here too would cut what was typed after it. A Tune
    /// sheet's open composer follows the kept draft (`InboxTuneSession.draftChanged`), so the settle already reached
    /// it (`openFollowsKeptDraft`): only the key leaves it; a main-chat screen's does not, so the sent message does.
    func dropLateApplied(
        _ sent: ChatComposerDraft,
        conversation: Int64,
        from left: ChatComposerModel?,
        openFollowsKeptDraft: Bool = false
    ) {
        if let open = composers[conversation]?.composer, open !== left, !open.hasLeft {
            open.dropApplied(openFollowsKeptDraft ? ChatComposerDraft(clientKey: sent.clientKey) : sent)
            return
        }
        drafts.update(conversation) { draft in
            if let key = sent.clientKey, draft.clientKey == key { draft.clientKey = nil }
            // A Watchman follow-up set aside by a kept edit keeps its key there (#3014).
            if let key = sent.clientKey, draft.beforeEdit?.clientKey == key { draft.beforeEdit?.clientKey = nil }
            if let key = sent.clientKey, draft.followUp.carried?.key == key { draft.followUp.carried = nil }
        }
    }

    /// The routing pill of a conversation screen's composer (the Mac's pill, ask #1418): its catalog is the list's
    /// `models[]` and `routing`, refreshed on every list update; nil without a list (no pill). **Use preferred** goes
    /// through the hub's `chat_manage`.
    func routing(_ composer: ChatComposerModel) -> ChatRoutingModel {
        let routing = ChatRoutingModel(client: client) { composer }
        routing.catalog = snapshot.list.map(ChatRoutingCatalog.init(list:))
        routings.removeAll { $0.model == nil }
        routings.append(WeakRouting(model: routing))
        return routing
    }

    /// A conversation screen's composer came on screen: while it is, it owns its conversation's kept draft and
    /// settles its own field after a send (`ChatSendCoordinator.ownsDraft`).
    func composerAppeared(_ composer: ChatComposerModel) {
        liveComposers.removeAll { $0.composer == nil || $0.composer === composer }
        liveComposers.append(WeakComposer(composer: composer))
    }

    /// A conversation screen's composer left the screen: a send it made settles the kept draft instead.
    func composerDisappeared(_ composer: ChatComposerModel) {
        liveComposers.removeAll { $0.composer == nil || $0.composer === composer }
    }

    /// The composer on screen that made the send `clientKey` into `conversation`: it settles its own field when the
    /// send is applied.
    func hasLiveComposer(_ conversation: Int64, sending clientKey: String) -> Bool {
        liveComposers.contains { $0.composer?.conversation.conversationID == conversation && $0.composer?.inFlightKey == clientKey }
    }

    /// Whether a composer on screen made the send `clientKey` (a New chat's: no conversation to match yet).
    func hasLiveComposer(sending clientKey: String) -> Bool {
        liveComposers.contains { $0.composer?.inFlightKey == clientKey }
    }

    /// The composer's text and quotes (and the key of an unanswered send they are exactly), kept per conversation while
    /// the screen is away; the notice a relaunch left goes with the next edit. `carried` is the message on its way the
    /// text starts with, at the place the composer knows.
    func keepDraft(
        _ conversation: Int64,
        text: String,
        quotes: [ChatQuoteDraft],
        clientKey: String? = nil,
        carried: ChatDraftAside.Carried? = nil
    ) {
        drafts.update(conversation) { draft in
            if draft.text != text || draft.quotes != quotes { draft.notice = nil }
            // A message the draft carries keeps its place only while the text is the same (`Carried.kept`).
            draft.carried = carried ?? draft.carried?.kept(from: draft.text, as: text)
            draft.text = text
            draft.quotes = quotes
            draft.clientKey = clientKey
        }
    }

    // MARK: - Files waiting to go with the next send (the composer's pills)

    /// The session stopped: a library photo still loading then is refused, so none is written back in plaintext after
    /// an unlink deleted the hub's files.
    func closeFiles() { filesClosed = true }

    /// A picked file, prepared and staged into the conversation's draft (0 is a new chat); it uploads with the next
    /// send. Refused with the Mac's reason when it breaks a limit or the message's 30 MB: the reason comes back.
    @discardableResult
    func attach(data: Data, fileName: String, conversation: Int64) -> String? {
        guard !filesClosed else { return ChatSendCoordinator.couldNotSend }
        let held = drafts.draft(conversation).attachments
        guard held.count < ComposerAttachment.fileLimit else { return ComposerAttachment.fileLimitNotice }
        switch ChatAttachmentPrep.prepare(data: data, fileName: fileName) {
        case let .failure(rejection):
            return rejection.message
        case let .success(prepared):
            let all = held.map { (mime: $0.mime, size: $0.size) } + [(mime: prepared.mime, size: Int64(prepared.data.count))]
            guard ChatAttachmentLimits.fitsMessage(all) else { return ChatAttachmentLimits.Rejection.overMessage.message }
            do {
                let staged = try ChatAttachmentPrep.stage(prepared, in: staging)
                drafts.update(conversation) { $0.attachments.append(staged) }
                return nil
            } catch {
                return ChatSendCoordinator.couldNotSend
            }
        }
    }

    func removeAttachment(_ id: String, conversation: Int64) {
        if let file = drafts.draft(conversation).attachments.first(where: { $0.id == id }) { ChatAttachmentPrep.discard(file.file) }
        drafts.update(conversation) { $0.attachments.removeAll { $0.id == id } }
    }

    /// Retry on a refused pill: the same file under a fresh upload id (a refused upload is a finished record).
    func retryAttachment(_ id: String, conversation: Int64) {
        drafts.update(conversation) { draft in
            if let index = draft.attachments.firstIndex(where: { $0.id == id }) { draft.attachments[index] = draft.attachments[index].retried() }
        }
    }

    /// One New chat at a time (iPhone Duo review rounds 3 and 4): a New chat's send is on its way from the first
    /// Send until it is applied, refused or given up. That is its `chat_new` waiting (`isCreatingNewChat`), or a
    /// composer of a New chat screen still sending with no conversation yet: a lost answer's resend, and the wait for
    /// the hub to come back before `ChatUI` gives up (`ChatConversationModel.reconnectPatience`).
    var isNewChatUnfinished: Bool {
        sending.isCreatingNewChat || newChatComposers.contains { held in
            held.composer.map { $0.isSending && $0.conversation.conversationID == nil } ?? false
        }
    }

    /// The hold of a conversation screen on `route`. A New chat's screen (no conversation yet) that is not the one
    /// sending, built while a New chat's send is on its way (a fold rebuilt it), holds Send over the text already on
    /// its way instead of starting a second `chat_new` (review rounds 3 and 4); any other screen reads its
    /// conversation's send.
    func hold(_ route: ChatRoute, _ conversation: Int64?, composerSending: Bool, host: TowerHost) -> String? {
        if conversation == nil, route.isNew, !composerSending, isNewChatUnfinished { return ChatText.waitingForHub(host) }
        return hold(conversation ?? (route.isNew ? 0 : nil), composerSending: composerSending, host: host)
    }

    /// Why a conversation's composer may not send now: a send of it is still on its way that this composer is not
    /// waiting for — one the outbox could not take back after the patience (the hub may have it), one a previous run
    /// kept, or one sent from this chat before the screen was opened again. "Waiting for your Mac…" until its echo
    /// settles it; Send stays off, so it is never sent twice.
    func hold(_ conversation: Int64?, composerSending: Bool, host: TowerHost) -> String? {
        guard let id = conversation, let turn = sending.pending[id], !turn.isApplied else { return nil }
        guard turn.isStalled || turn.isRecovered || !composerSending else { return nil }
        return ChatText.waitingForHub(host)
    }

    /// Where the composer's send of `clientKey` stands (the provisional bubble's line); it never goes back:
    /// - received once its turn is applied (the outbox row is gone, the feed may still be behind), or once the hub's
    ///   `received` echo was on its queued turn (`receivedKeys`), whatever its row or its answer does after that;
    /// - waiting for the host while its turn (a first send's included: conversation 0) is stalled or kept from a
    ///   previous run;
    /// - else sending.
    func stage(clientKey: String) -> ChatSendStage {
        let turn = sending.pending.values.first { $0.clientKey == clientKey }
        if turn?.isApplied == true || receivedKeys.contains(clientKey) { return .received }
        return turn.map { $0.isStalled || $0.isRecovered } == true ? .waitingForHost : .sending
    }

    /// The client keys of the turns in `queued` the hub said it has.
    private static func receivedKeys(_ queued: [String: QueuedChatAction]) -> Set<String> {
        Set(queued.values.compactMap { action in
            guard action.echoStatus == .received else { return nil }
            switch action.kind {
            case .chatTurn: return (try? ChatTurnParams(wireParams: action.params))?.clientKey
            case .tuneTurn: return (try? TuneTurnParams(wireParams: action.params))?.clientKey
            default: return nil
            }
        })
    }

    /// The Chats tab's gate as the screen on top computes it: whether the hub answers, and the copy the chat shows
    /// when it does not.
    func setGate(_ gate: ChatsGateModel, host: TowerHost = .mac) {
        client.setGate(gate, host: host)
    }

    /// Observes the replica's chat records for the session's lifetime.
    func start(store: ReplicaStore, gate: ReplicaObservationGate? = nil) {
        guard cancellable == nil else { return }
        replica = store
        let (cache, records) = (decodeCache, recordCache)
        cancellable = ResilientObservation(
            name: "chats",
            reader: store.reader,
            gate: gate,
            observation: {
                ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion, ReplicaStore.pendingActionsRegion]) { db in
                    try ChatsSnapshot.read(from: db, store: store, cache: cache, records: records)
                }
                .removeDuplicates()
            },
            onChange: { [weak self] value in self?.apply(value) }
        )
    }

    /// A snapshot as the observation delivers it (the screenshot tour and the tests set their own). New feeds and
    /// pages go to the offline copy; refusals reach the sends waiting for them.
    func apply(_ value: ChatsSnapshot) {
        // Before the equality check: the first read after a relaunch settles the sends a previous run kept, even when
        // it reads the same as the empty start.
        sending.recover(failures: value.failures, queued: value.queued)
        guard value != snapshot else {
            taken.step()
            return
        }
        let previous = snapshot
        snapshot = value
        let received = Self.receivedKeys(value.queued)
        if !received.isSubset(of: receivedKeys) { receivedKeys.formUnion(received) }
        if value.list != previous.list {
            let catalog = value.list.map(ChatRoutingCatalog.init(list:))
            routings.removeAll { $0.model == nil }
            for routing in routings { routing.model?.catalog = catalog }
        }
        saveToCopy(value, previous: previous)
        sending.receive(failures: value.failures)
        sending.settle(feeds: value.feeds)
        prefetch.feedsArrived(Set(value.feeds.filter { previous.feeds[$0.key] != $0.value }.keys))
        stepPrefetch()
        relayClient?.snapshotChanged()
        tuneSessions.removeAll { $0.session == nil }
        tuneSessions.forEach { $0.session?.snapshotChanged() }
        taken.step()
        tuneSessions.forEach { $0.session?.syncWaiting() }
    }

    /// An applied echo of any chat action (the session's one applied observer).
    func receiveApplied(_ action: ActionRequestPayload) {
        guard Self.chatKinds.contains(action.kind) else { return }
        if appliedChatAt.map({ action.createdAt > $0 }) ?? true { appliedChatAt = action.createdAt }
        sending.receiveApplied(action)
    }

    /// The chat refusal the gate shows: `snapshot.refusal`, unless a chat action this phone made after the refused
    /// one was applied this run (#2574). An applied row leaves the outbox, so the refused one would otherwise stay
    /// "newest" for good and keep chat off after the owner allowed it; the hub applying a later chat action is the
    /// owner's allow. Not kept across a relaunch: by then the grant record decides (`ChatsGateModel.notAllowed`).
    var refusal: String? {
        guard let refusedAt = snapshot.refusalAt, let appliedChatAt, appliedChatAt > refusedAt else { return snapshot.refusal }
        return nil
    }

    /// Whether the hub answers now, as the hub session sees it (its heartbeat and the relay), read fresh at every
    /// prefetch step; the session sets it, so the prefetch needs no screen.
    func setReachability(_ reachable: @escaping @MainActor () -> Bool) {
        reachability = reachable
        stepPrefetch()
    }

    /// The app came to the foreground or left it: the prefetch runs in the foreground only.
    func setForeground(_ foreground: Bool) {
        prefetch.setForeground(foreground)
        stepPrefetch()
    }

    /// One prefetch step when the hub answers now (a fetch ended, the app came back, a feed arrived, the patience
    /// of the one in flight ran out).
    func stepPrefetch() {
        taken.step()
        guard prefetches else { return }
        prefetch.step(list: snapshot.list, online: reachability?() ?? false)
    }

    /// The error state's Retry (mockup 1h): asks the hub to publish `chat_list` again, `chat_feed_request` with
    /// conversation 0. False when the request could not be queued.
    @discardableResult
    func retryList() async -> Bool {
        do {
            try await sender(ChatFeedRequestParams(conversationID: 0, purpose: .prefetch))
            return true
        } catch {
            Self.logger.warning("chat list retry not queued: \(String(describing: type(of: error)), privacy: .public)")
            return false
        }
    }

    /// Waits for every copy write queued so far (tests).
    func copyWritesDone() async {
        await copyWrites?.value
    }

    private func saveToCopy(_ value: ChatsSnapshot, previous: ChatsSnapshot) {
        let feeds = value.feeds.filter { previous.feeds[$0.key] != $0.value }.mapValues(\.payload)
        var pages: [(Int64, Int64, Data)] = []
        for (id, byBefore) in value.pages {
            for (before, entry) in byBefore where previous.pages[id]?[before] != entry {
                pages.append((id, before, entry.payload))
            }
        }
        guard !feeds.isEmpty || !pages.isEmpty else { return }
        let copy = copy
        let previousWrite = copyWrites
        copyWrites = Task.detached(priority: .utility) {
            await previousWrite?.value
            do {
                for (id, payload) in feeds {
                    try copy.saveFeed(conversationID: id, payload: payload)
                }
                for (id, before, payload) in pages {
                    try copy.savePage(conversationID: id, beforeMessageID: before, payload: payload)
                }
                try copy.evict()
            } catch {
                Self.logger.error("chat copy not saved: \(String(describing: type(of: error)), privacy: .public)")
            }
        }
    }
}

/// The center's `sleep` as `ChatUI`'s clock (the list's Undo window).
private struct SleepClock: ChatUIClock {
    let sleep: @Sendable (Duration) async throws -> Void

    func sleep(for duration: Duration) async throws {
        try await sleep(duration)
    }
}

/// A conversation screen's composer (or a Tune sheet's), held weakly by the center.
private struct WeakComposer {
    weak var composer: ChatComposerModel?
}

/// An open Tune sheet, held weakly by the center.
private struct WeakTuneSession {
    weak var session: InboxTuneSession?
}

/// A conversation screen's routing pill, held weakly by the center.
private struct WeakRouting {
    weak var model: ChatRoutingModel?
}
