import ChatUI
import ChatWire
import Foundation
import GRDB

/// The chat engine as the app's two chat models meet it: chats with messages, one running turn in each, one list and a
/// feed for each chat, told to everyone who follows them. The test ends the turns; no socket, no clock.
/// It tells a change before the echo of the operation that made it; the real engine tells it up to 150 ms (a feed) and
/// 500 ms (the list) later: `holdsFeeds`, `holdsList`, `holdsSnapshots` until `catchUp()`.
final class HelpChatEngine: ChatClient, @unchecked Sendable {
    struct Chat {
        var title = ""
        var updatedAt: Date
        var messages: [ChatFeed.Message] = []
        var turnID: String?
        var createdAt: Date

        init(title: String = "", at now: Date, messages: [ChatFeed.Message] = []) {
            (self.title, updatedAt, self.messages, createdAt) = (title, now, messages, now)
        }
    }

    struct Dropped: ChatConnectionError {}

    private let lock = NSLock()
    /// Held while followers are told: a send runs off the main actor, and what it tells never comes after newer news.
    private let telling = NSLock()
    private var chats: [Int64: Chat] = [:]
    private var recorded: [ChatOperation] = []
    private var nextID: Int64 = 100
    private(set) var state = ChatReachability.connected
    private var watchers: [AsyncStream<ChatReachability>.Continuation] = []
    private var lists: [AsyncStream<ChatListUpdate>.Continuation] = []
    private var feeds: [(chat: Int64, feed: AsyncStream<ChatFeedUpdate>.Continuation)] = []
    /// The day's clock; the test moves it.
    var now = Date(timeIntervalSince1970: 1_790_000_000)
    /// Awaited before a turn is answered.
    var beforeTurn: @Sendable () async -> Void = {}
    /// The next turns are refused as busy.
    var refusesTurns = false
    /// The followed chats' changes wait for `catchUp()`.
    var holdsFeeds = false
    /// The first snapshot of a chat opened now waits too.
    var holdsSnapshots = false
    var holdsList = false
    /// The app's database, which the real engine writes: the chats' rows, before anyone is told.
    var pool: DatabasePool?

    @MainActor var provisionalDrawDelay: Duration { .zero }

    var ops: [ChatOperation] { lock.withLock { recorded } }

    var turns: [ChatTurnRequest] {
        ops.compactMap { op in
            guard case .turn(let request) = op else { return nil }
            return request
        }
    }

    func turns(in chat: Int64) -> [String] { turns.filter { $0.conversationID == chat }.map(\.text) }

    /// The owner's messages the chat holds: a refused turn is not one.
    func asked(in chat: Int64) -> [String] {
        lock.withLock { chats[chat]?.messages.filter { $0.role == "user" }.map(\.text) ?? [] }
    }

    /// A turn is recorded in `turns` before the engine begins its answer; only then can the test end it.
    func isAnswering(_ chat: Int64) -> Bool { lock.withLock { chats[chat]?.turnID != nil } }

    var discarded: [Int64] {
        ops.compactMap { op in
            guard case let .manage(id, .discard, _, _) = op else { return nil }
            return id
        }
    }

    var chatIDs: [Int64] { lock.withLock { chats.keys.sorted() } }

    // MARK: What the test does

    /// A chat with a question and its answer.
    @discardableResult
    func addChat(_ title: String, id: Int64? = nil) -> Int64 {
        let id = id ?? newID()
        let (question, answer) = (newID(), newID())
        lock.withLock {
            chats[id] = Chat(title: title, at: now, messages: [
                ChatFeed.Message(id: question, role: "user", text: title, createdAt: now),
                ChatFeed.Message(id: answer, role: "assistant", text: "Yes.", createdAt: now)
            ])
        }
        tell(id)
        return id
    }

    /// An empty chat: one the owner has begun and not sent.
    func addDraft(id: Int64) {
        lock.withLock { chats[id] = Chat(at: now) }
        tell(id)
    }

    /// A turn another way than through `send`: an answer runs in `chat`.
    func startTurn(in chat: Int64, text: String = "And then?") { _ = begin(chat, text: text) }

    func write(_ text: String, in chat: Int64) { changeReply(chat) { $0 = Self.reply($0.id, text: text, status: "partial", at: self.now) } }

    /// The running answer of `chat` ends.
    func finish(_ chat: Int64, code: String? = nil) {
        changeReply(chat, ends: true) {
            $0 = Self.reply($0.id, text: code == nil ? "Done." : "", status: code == nil ? "complete" : "error", code: code, at: self.now)
        }
    }

    /// Deleted or archived, here or on the phone: off the list.
    func remove(_ chat: Int64) -> Chat? {
        let removed = lock.withLock { chats.removeValue(forKey: chat) }
        tell(chat)
        return removed
    }

    func restore(_ chat: Int64, _ was: Chat?) {
        lock.withLock { chats[chat] = was }
        tell(chat)
    }

    /// What was held is told, as it is now.
    func catchUp() {
        (holdsFeeds, holdsSnapshots, holdsList) = (false, false, false)
        chatIDs.forEach(tell)
    }

    func report(_ state: ChatReachability) {
        lock.withLock { self.state = state; return watchers }.forEach { $0.yield(state) }
    }

    // MARK: ChatClient

    func send(_ op: ChatOperation) async throws -> ChatEcho {
        let isUp = lock.withLock { recorded.append(op); return state == .connected }
        guard isUp else { throw Dropped() }
        switch op {
        case .new:
            let id = newID()
            lock.withLock { chats[id] = Chat(at: now) }
            tell(id)
            return .applied(.conversation(id: id))
        case .turn(let request):
            await beforeTurn()
            if refusesTurns { return .refused(code: "busy", message: "") }
            guard let started = begin(request.conversationID, text: request.text) else { return .refused(code: "busy", message: "") }
            return .applied(.turn(started))
        case .manage(let id, .discard, _, _):
            if lock.withLock({ chats[id]?.messages.isEmpty == true }) { _ = remove(id) }
        case .manage(let id, .delete, _, _), .manage(let id, .archive, _, _):
            _ = remove(id)
        default:
            break
        }
        return .applied(.none)
    }

    func feed(_ conversation: Int64) -> AsyncStream<ChatFeedUpdate> {
        let (stream, continuation) = AsyncStream.makeStream(of: ChatFeedUpdate.self)
        telling.withLock {
            lock.withLock { feeds.append((conversation, continuation)) }
            if !holdsSnapshots { continuation.yield(update(of: conversation)) }
        }
        return stream
    }

    func list() -> AsyncStream<ChatListUpdate> {
        let (stream, continuation) = AsyncStream.makeStream(of: ChatListUpdate.self)
        telling.withLock {
            lock.withLock { lists.append(continuation) }
            if lock.withLock({ state == .connected }) { continuation.yield(.snapshot(listNow())) }
        }
        return stream
    }

    var reachability: AsyncStream<ChatReachability> {
        let (stream, continuation) = AsyncStream.makeStream(of: ChatReachability.self)
        continuation.yield(lock.withLock { watchers.append(continuation); return state })
        return stream
    }

    // MARK: Inside

    private func newID() -> Int64 { lock.withLock { nextID += 1; return nextID } }

    private func begin(_ chat: Int64, text: String) -> ChatTurnStarted? {
        let (question, answer) = (newID(), newID())
        let ok = lock.withLock { () -> Bool in
            guard var row = chats[chat], row.turnID == nil else { return false }
            if row.title.isEmpty { row.title = text }
            row.messages.append(ChatFeed.Message(id: question, role: "user", text: text, createdAt: now))
            row.messages.append(Self.reply(answer, text: "", status: "partial", at: now))
            row.turnID = "t\(answer)"
            row.updatedAt = now
            chats[chat] = row
            return true
        }
        guard ok else { return nil }
        tell(chat)
        return ChatTurnStarted(userMessageID: question, assistantMessageID: answer, turnID: "t\(answer)")
    }

    private static func reply(_ id: Int64, text: String, status: String, code: String? = nil, at now: Date) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: "assistant", text: text, status: status, errorCode: code, createdAt: now)
    }

    private func changeReply(_ chat: Int64, ends: Bool = false, _ change: (inout ChatFeed.Message) -> Void) {
        lock.withLock {
            guard var row = chats[chat], let last = row.messages.indices.last else { return }
            change(&row.messages[last])
            row.updatedAt = now
            if ends { row.turnID = nil }
            chats[chat] = row
        }
        tell(chat)
    }

    private func update(of chat: Int64) -> ChatFeedUpdate {
        lock.withLock {
            guard let row = chats[chat] else { return .gone }
            let lease = row.turnID.map { ChatFeed.Lease(owner: "hub", turnID: $0) }
            return .snapshot(ChatFeed(conversation: ChatFeed.Conversation(id: chat, title: row.title, lease: lease), messages: row.messages))
        }
    }

    private func listNow() -> ChatList {
        lock.withLock {
            ChatList(conversations: chats.sorted { $0.key < $1.key }.map { id, row in
                ChatList.Conversation(id: id, title: row.title, updatedAt: row.updatedAt, state: row.turnID == nil ? .read : .answering,
                                      leaseOwner: row.turnID == nil ? nil : "hub", turnID: row.turnID)
            }, projects: [])
        }
    }

    private func writeRow(_ chat: Int64) {
        guard let pool else { return }
        let row = lock.withLock { chats[chat] }
        try? pool.write { db in
            guard let row else { return try db.execute(sql: "DELETE FROM chat_conversations WHERE id = ?", arguments: [chat]) }
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, created_at, updated_at) VALUES (?, ?, ?, ?)
                ON CONFLICT(id) DO UPDATE SET title = excluded.title, updated_at = excluded.updated_at
                """, arguments: [chat, row.title, row.createdAt.timeIntervalSince1970, row.updatedAt.timeIntervalSince1970])
        }
    }

    private func tell(_ chat: Int64) { telling.withLock { tellNow(chat) } }

    private func tellNow(_ chat: Int64) {
        writeRow(chat)
        guard lock.withLock({ state == .connected }) else { return }
        let feed = update(of: chat)
        if !holdsFeeds { lock.withLock { feeds.filter { $0.chat == chat }.map(\.feed) }.forEach { $0.yield(feed) } }
        guard !holdsList else { return }
        let list = listNow()
        lock.withLock { lists }.forEach { $0.yield(.snapshot(list)) }
    }
}
