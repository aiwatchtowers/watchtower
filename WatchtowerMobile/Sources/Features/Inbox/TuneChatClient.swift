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
/// - every other operation answers `unsupported` without sending (no regenerate, edit, branches, pages, pickers,
///   attachments, routing or row actions).
/// Turns are not kept across a kill (no `chat_outgoing` row): the text is in the composer until applied.
@MainActor
@Observable
final class TuneChatClient: ChatClient {
    static let repeatInterval: Duration = RelayChatClient.repeatInterval

    let folderID: Int64
    @ObservationIgnored private weak var center: ChatsCenter?
    @ObservationIgnored private let actions: ChatSender
    @ObservationIgnored private let sender: ChatSendCoordinator
    @ObservationIgnored private let deviceID: String?
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void
    /// One key per sheet: a second `tune_start` (a send racing the sheet's own start) answers the same chat.
    @ObservationIgnored private let startKey = UUID().uuidString
    @ObservationIgnored private var current: ChatReachability = .offline(reason: "")
    @ObservationIgnored private var host = TowerHost.mac
    @ObservationIgnored private var reachabilityWatches: [UUID: AsyncStream<ChatReachability>.Continuation] = [:]
    @ObservationIgnored private var feedWatches: [UUID: FeedWatch] = [:]
    @ObservationIgnored private var ended: Set<UUID> = []
    /// The newest `tune_feed_request` per conversation (its outbox id): refused `not_found`, the chat is gone.
    @ObservationIgnored private var feedRequests: [Int64: String] = [:]
    @ObservationIgnored private var repeats: [Int64: Task<Void, Never>] = [:]
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "TuneChatClient")

    private struct FeedWatch {
        let conversation: Int64
        let continuation: AsyncStream<ChatFeedUpdate>.Continuation
        var shown: ChatFeed?
        var gone = false
    }

    init(center: ChatsCenter, folderID: Int64, deviceID: String?, sleep: @escaping @Sendable (Duration) async throws -> Void) {
        self.center = center
        self.folderID = folderID
        self.deviceID = deviceID
        self.sleep = sleep
        actions = center.sender
        sender = center.sending
    }

    /// The center's snapshot now (empty once the center is gone).
    private var snapshot: ChatsSnapshot { center?.snapshot ?? ChatsSnapshot() }

    /// The record of `conversation` the hub published last.
    func tuneFeed(_ conversation: Int64) -> TuneFeed? { snapshot.tuneFeeds[conversation] }

    /// The record as `ChatUI` reads it. The running turn is the conversation's lease: with its id only when it is
    /// this phone's own (so Stop shows only then), with none for the Mac's or another phone's turn.
    static func chatFeed(_ tune: TuneFeed, deviceID: String?) -> ChatFeed {
        let feed = tune.feed
        guard tune.running else { return feed }
        let own = tune.ownTurnID(deviceID: deviceID)
        let c = feed.conversation
        let conversation = ChatFeed.Conversation(
            id: c.id, title: c.title, project: c.project, routing: c.routing, actualProvider: c.actualProvider,
            actualModel: c.actualModel, routingReason: c.routingReason, liveSlackSince: c.liveSlackSince,
            lease: ChatFeed.Lease(owner: own == nil ? "desktop" : "hub", turnID: own ?? "")
        )
        return ChatFeed(conversation: conversation, messages: feed.messages, hasMore: false, artifacts: feed.artifacts,
                        actions: feed.actions)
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
            let first = Self.chatFeed(tune, deviceID: deviceID)
            continuation.yield(.snapshot(first))
            watch.shown = first
        }
        feedWatches[id] = watch
        requestFeed(conversation)
        guard repeats[conversation] == nil else { return }
        repeats[conversation] = Task { [weak self, sleep] in
            while !Task.isCancelled {
                do { try await sleep(Self.repeatInterval) } catch { return }
                self?.requestFeed(conversation)
            }
        }
    }

    private func endFeed(_ id: UUID) {
        guard let watch = feedWatches.removeValue(forKey: id) else {
            ended.insert(id)
            return
        }
        guard !feedWatches.values.contains(where: { $0.conversation == watch.conversation }) else { return }
        repeats.removeValue(forKey: watch.conversation)?.cancel()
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
                watch.gone = true
                watch.shown = nil
                watch.continuation.yield(.gone)
            } else if let tune = snapshot.tuneFeeds[watch.conversation] {
                let feed = Self.chatFeed(tune, deviceID: deviceID)
                guard feed != watch.shown else { continue }
                watch.gone = false
                watch.shown = feed
                watch.continuation.yield(.snapshot(feed))
            }
            feedWatches[id] = watch
        }
    }

    // MARK: - Operations

    func send(_ op: ChatOperation) async throws -> ChatEcho {
        switch op {
        case .new:
            guard isConnected else { return offlineRefusal }
            return await start()
        case let .turn(request) where request.mode == .send:
            guard isConnected else { return offlineRefusal }
            return try await turn(request)
        case let .cancel(conversationID, turnID):
            guard tuneFeed(conversationID)?.ownTurnID(deviceID: deviceID) == turnID else { return unsupported }
            guard isConnected else { return offlineRefusal }
            return await answer(of: TuneCancelParams(conversationID: conversationID, turnID: turnID)) { _ in ChatEchoResult.none }
        default:
            return unsupported
        }
    }

    private var unsupported: ChatEcho { .refused(code: "unsupported", message: ChatText.onlyOnTower(host)) }

    private var offlineRefusal: ChatEcho {
        if case let .offline(reason) = current, !reason.isEmpty { return .refused(code: "unreachable", message: reason) }
        return .refused(code: "unreachable", message: ChatSendCoordinator.couldNotSend)
    }

    /// `tune_start`: the newest Tune chat, or a new one in the sheet's folder.
    private func start() async -> ChatEcho {
        await answer(of: TuneStartParams(folderID: folderID, new: false, clientKey: startKey)) { result in
            guard case let .integer(id)? = result?["conversation_id"] else { return nil }
            return .conversation(id: id)
        }
    }

    /// `tune_turn`. The applied answer carries no turn id for the model to keep: Stop comes from the record alone
    /// (`chatFeed`), so a stale id never offers Stop on someone else's turn.
    private func turn(_ request: ChatTurnRequest) async throws -> ChatEcho {
        let params = TuneTurnParams(conversationID: request.conversationID, text: request.text, clientKey: request.clientKey)
        switch await sender.request(params) {
        case .applied: return .applied(.none)
        case let .failed(failure): return RelayChatClient.refusal(failure.reason, failure.message)
        case .lost: throw RelayAnswerLost()
        }
    }

    private func answer<P: ActionParams>(of params: P, result: ([String: JSONValue]?) -> ChatEchoResult?) async -> ChatEcho {
        switch await sender.request(params) {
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
