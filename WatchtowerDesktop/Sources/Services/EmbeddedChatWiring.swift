import ChatUI
import ChatWire
import Foundation
import GRDB
import WatchtowerCore
import WatchtowerInterface

/// Owns `AppState.embeddedChatCenter` and builds the engines it hands out: a
/// database chat reads the pool opened at launch and its turns save
/// themselves (`ai query --persist`, the Mac's own writes through
/// `chatWrites`), a memory chat keeps its rows in the engine; every turn goes
/// through `watchtower ai query`.
@MainActor
final class EmbeddedChatEngineFactory {
    /// Set once the database opens. A database chat is only ever requested
    /// with a conversation id read from this same pool, so it is always set
    /// by then.
    var dbPool: DatabasePool? {
        get { pool.value }
        set {
            pool.value = newValue
            draftMirror.reader = newValue
            remember.center = newValue.flatMap { pool in
                ProcessCLIRunner.makeDefault().map { RememberCenter(cli: WorkbenchCLI(runner: $0), dbPool: pool) }
            }
            remember.knowledge = newValue.map { [pool] in ChatKnowledgeCenter(dbPool: $0) { pool.writes?.tower } }
        }
    }
    /// The chat writes (the tower); set with `dbPool`.
    var chatWrites: ChatWrites? {
        get { pool.writes }
        set {
            pool.writes = newValue
            draftMirror.writes = newValue
        }
    }
    /// The engine's client (`chat.sock`), read when an engine is made: a
    /// surface that takes files (`ChatSurfaceSpec.attachments`) attaches them
    /// through it. Nil (or a nil answer) leaves that engine without a tray.
    var chatClient: (@MainActor () -> (any ChatClient)?)? {
        get { pool.client }
        set { pool.client = newValue }
    }
    /// Remember in place for every chat that carries the owner's
    /// instructions (the main chat is wired in `AppState+Remember`); nil
    /// until the database opens.
    var rememberCenter: RememberCenter? { remember.center }
    /// Decisions and facts saved in place, for the same chats; nil until the
    /// database opens.
    var knowledgeCenter: ChatKnowledgeCenter? { remember.knowledge }

    private let remember: RememberBox
    let center: EmbeddedChatCenter
    private let pool: PoolBox
    private let draftMirror: DatabaseDraftMirror

    init(draftMirror: DatabaseDraftMirror? = nil) {
        let pool = PoolBox()
        let mirror = draftMirror ?? DatabaseDraftMirror()
        self.draftMirror = mirror
        let remember = RememberBox()
        self.pool = pool
        self.remember = remember
        center = EmbeddedChatCenter(draftMirror: mirror) { spec, gate in
            Self.makeEngine(spec: spec, gate: gate, pool: pool, draftMirror: mirror, remember: remember)
        }
    }

    /// The app's quit: every reply keeps what streamed (`EmbeddedChatCenter.finishAllAsPartialForQuit`), then the
    /// unsent texts land as they are now, so a text whose turn was stored meanwhile does not come back too.
    func finishAllForQuit() async {
        await center.finishAllAsPartialForQuit()
        await draftMirror.settleForQuit()
    }

    /// A chat that draws its own cards reads them this often besides each step and turn end: a built-in call the
    /// gate holds is proposed a moment after its step starts, and the turn waits on it.
    static let actionFeedPoll: Duration = .seconds(5)

    private static func makeEngine(
        spec: ChatSurfaceSpec,
        gate: EmbeddedStreamGate,
        pool: PoolBox,
        draftMirror: DatabaseDraftMirror,
        remember: RememberBox
    ) -> EmbeddedChatEngine {
        let store: EmbeddedChatStore
        switch spec.persistence {
        case .memory:
            store = MemoryEmbeddedChatStore()
        case .database(let conversationID):
            if let dbPool = pool.value, let writes = pool.writes {
                store = DatabaseEmbeddedChatStore(dbPool: dbPool, writes: writes, conversationID: conversationID,
                                                  branches: spec.branches)
            } else {
                // Unreachable while ids come from this pool; if it ever is
                // not, the chat shows an error instead of crashing the app.
                store = UnavailableEmbeddedChatStore()
            }
        }
        let engine = EmbeddedChatEngine(spec: spec, store: store, aiService: WatchtowerAIService(), gate: gate,
                                        draftMirror: spec.persistence == .memory ? nil : draftMirror,
                                        currentProvider: Constants.aiProviderID)
        engine.onOwnerMessageStored = ownerMessageHandler(
            spec: spec, remember: { [weak remember] in remember?.center },
            knowledge: { [weak remember] in remember?.knowledge })
        if spec.feedDrawsActionCards, case .database = spec.persistence, let dbPool = pool.value {
            engine.attach(actionFeed: AgentActionFeed(dbPool: dbPool, pollInterval: actionFeedPoll, pollsOnlyWhileShown: true))
        }
        if spec.attachments, case .database(let conversationID) = spec.persistence, let client = pool.client?() {
            engine.attachmentTray = ChatAttachmentTray(client: client, conversationID: conversationID)
        }
        return engine
    }

    /// What a new owner message on disk sets off, by the surface's static
    /// metadata (never `runOptions()`, which a surface may run only at a
    /// turn's start). A composing surface (`spec.compose`, the Inbox Tune
    /// chat) remembers in its `ai query` child, which records the outcome
    /// before `started`: here its mark is only read, so the line is written
    /// once, and no knowledge is saved. Every other chat with the owner's
    /// instructions remembers through the CLI, and saves knowledge where its
    /// context allows.
    static func ownerMessageHandler(
        spec: ChatSurfaceSpec,
        remember: @escaping @MainActor () -> RememberCenter?,
        knowledge: @escaping @MainActor () -> ChatKnowledgeCenter?
    ) -> (String, Int64, Int64) -> Void {
        if spec.compose != nil {
            return { _, _, messageID in
                MainActor.assumeIsolated { remember()?.loadOutcomes(messageIDs: [messageID], announcing: [messageID]) }
            }
        }
        let savesKnowledge = savesKnowledge(contextType: spec.key.contextType)
        return { text, conversationID, messageID in
            MainActor.assumeIsolated {
                remember()?.ownerMessageSent(text: text, conversationID: conversationID, messageID: messageID)
                if savesKnowledge {
                    knowledge()?.ownerMessageSent(text: text, conversationID: conversationID, messageID: messageID)
                }
            }
        }
    }

    /// Whether a knowledge prefix (`решили:`, `факт:`) typed in a chat of
    /// this context saves a decision or fact. None of these leaves its own
    /// surface: a workbench code question (spec 2026-10-02 §9.4), a spec
    /// review Discuss thread (spec 2026-11-08 §3), Branch review's reviewer
    /// thread, which quotes the folder's code (board #1025), the Inbox's Tune
    /// chat (spec 2026-11-28 §4), the ask explain chat, which holds the
    /// ask's and the folder's text (spec 2026-11-24), a session decision's
    /// Discuss chat (board #2640), and a target's Watchman chat, which
    /// repeats its sessions' text (board #2732).
    /// The Go readers filter the same context types (`ListChatTurnsForIdeas`, the kb chat-artifact
    /// source, `get_chat_history`). Remember still applies, as in every chat
    /// with the owner's instructions.
    static func savesKnowledge(contextType: String) -> Bool {
        ![CodeQuestionList.contextType, SpecReviewThreadKey.contextType, ReviewerSurface.contextType,
          InboxTuningChatSurface.contextType, AskExplainKey.contextType,
          SessionDecisionDiscussKey.contextType, WatchmanChatSurface.contextType].contains(contextType)
    }

    @MainActor
    private final class RememberBox {
        var center: RememberCenter?
        var knowledge: ChatKnowledgeCenter?

    }

    @MainActor
    private final class PoolBox {
        var value: DatabasePool?
        var writes: ChatWrites?
        var client: (@MainActor () -> (any ChatClient)?)?
    }
}

/// A queued owner message per chat, kept in `chat_queued_drafts` (#604 S15)
/// so an app quit before its turn starts brings it back as an unsent draft
/// (CHAT-01). `restore` is synchronous: it answers from what this process saved
/// or cleared, else reads the row. A message queued before the database opens
/// stays in memory and is written once `writes` is set; setting it also moves
/// the legacy `embeddedChat.queuedDraft.*` defaults into the table. The
/// writes are `chat.draft.save` / `chat.draft.clear`, one after another, each
/// with its chat's latest value: a change made while one is under way waits
/// once per chat. A failed write goes again with the next one, and at the quit.
@MainActor
final class DatabaseDraftMirror: EmbeddedDraftMirror {
    /// Set once the database opens.
    var reader: (any DatabaseReader)?
    /// Set once the database opens (with `reader`).
    var writes: ChatWrites? {
        didSet { if oldValue == nil, writes != nil { flushOnOpen() } }
    }
    private let defaults: UserDefaults
    /// Returns when the quit stops waiting for the writes; tests open it by hand.
    private let quitLimit: @MainActor () async -> Void
    static let legacyPrefix = "embeddedChat.queuedDraft."
    /// What this process saved (text) or cleared (nil), by surface key.
    private var known: [String: String?] = [:]
    private let chain = SerialWrites()
    /// The keys whose latest value is not in the database: changed since, or refused.
    private var unwritten: [String] = []
    /// A pass over `unwritten` is queued and has not begun.
    private var passWaits = false
    /// The legacy defaults still to remove, by the surface key whose write removes them.
    private var legacyNames: [String: Set<String>] = [:]

    init(
        defaults: UserDefaults = .standard,
        quitLimit: @escaping @MainActor () async -> Void = { try? await Task.sleep(for: .seconds(3)) }
    ) {
        self.defaults = defaults
        self.quitLimit = quitLimit
    }

    func save(_ text: String, for key: EmbeddedChatKey) {
        known[key.description] = .some(text)
        write(key.description)
    }

    func clear(for key: EmbeddedChatKey) {
        known[key.description] = .some(nil)
        write(key.description)
    }

    func forget(_ key: EmbeddedChatKey, movedTo newKey: EmbeddedChatKey) {
        // The old key's default holds a text the new key's write replaces; it stays until that one lands.
        if let names = legacyNames.removeValue(forKey: key.description) {
            legacyNames[newKey.description, default: []].formUnion(names)
        }
        known[key.description] = nil
        unwritten.removeAll { $0 == key.description }
    }

    func clearContext(type: String, id: String) {
        let prefix = "\(type).\(id)."
        var keys = Set(known.keys.filter { $0.hasPrefix(prefix) })
        do {
            keys.formUnion(try reader?.read { try QueuedDraftQueries.keys($0, prefix: prefix) } ?? [])
        } catch {
            NSLog("DatabaseDraftMirror: reading a deleted chat's queued drafts failed: %@", error.localizedDescription)
        }
        // "1" is not the start of "1.2": only a conversation id may follow. One already cleared is not cleared again.
        for key in keys.sorted() where Int64(key.dropFirst(prefix.count)) != nil && known[key] != .some(nil) {
            known[key] = .some(nil)
            write(key)
        }
    }

    func restore(for key: EmbeddedChatKey) -> String? {
        if let value = known[key.description] { return value }
        guard let reader else { return nil }
        do {
            return try reader.read { try QueuedDraftQueries.text($0, key: key.description) }
        } catch {
            NSLog("DatabaseDraftMirror: reading a queued draft failed: %@", error.localizedDescription)
            return nil
        }
    }

    /// Returns once every write asked for so far has landed (the quit, tests).
    func writesSettled() async {
        await chain.idle()
    }

    /// The app's quit: what is not written yet, a failed write included, is tried once, and the quit goes on when
    /// that is done or `quitLimit` returns. A daemon that is down would hold each write for many seconds.
    func settleForQuit() async {
        startPass()
        let (ends, end) = AsyncStream<Bool>.makeStream()
        let settled = Task {
            await chain.idle()
            end.yield(true)
        }
        let limit = Task {
            await quitLimit()
            end.yield(false)
        }
        for await landed in ends {
            if !landed { NSLog("DatabaseDraftMirror: quitting before every queued draft was written") }
            break
        }
        settled.cancel()
        limit.cancel()
    }

    /// Writes what was queued before the database opened, then the legacy
    /// defaults no write of this process superseded; each default goes once
    /// its write lands, so a failed write keeps it for the next launch.
    private func flushOnOpen() {
        for (name, value) in defaults.dictionaryRepresentation() where name.hasPrefix(Self.legacyPrefix) {
            let key = String(name.dropFirst(Self.legacyPrefix.count))
            legacyNames[key, default: []].insert(name)
            // `restore` answers from `known` until the write lands, so a legacy
            // draft is seen at once, not only after the row commits.
            if known[key] == nil { known[key] = .some(value as? String) }
            if !unwritten.contains(key) { unwritten.append(key) }
        }
        startPass()
    }

    private func write(_ key: String) {
        if !unwritten.contains(key) { unwritten.append(key) }
        startPass()
    }

    /// Queues one pass over the unwritten keys behind the one under way; nothing before the database opens.
    private func startPass() {
        guard writes != nil, !passWaits, !unwritten.isEmpty || chain.depth > 0 else { return }
        passWaits = true
        chain.start { await self.writeUnwritten() }
    }

    /// Each key once, with its value of that moment; a refused one waits for the next pass.
    private func writeUnwritten() async {
        passWaits = false
        for key in unwritten {
            guard let writes, unwritten.contains(key), let value = known[key] else { continue }
            unwritten.removeAll { $0 == key }
            do {
                try await send(value, key: key, through: writes)
                for name in legacyNames.removeValue(forKey: key) ?? [] { defaults.removeObject(forKey: name) }
            } catch {
                NSLog("DatabaseDraftMirror: writing a queued draft failed: %@", error.localizedDescription)
                // Forgotten meanwhile (re-keyed): it must not be written again.
                if known[key] != nil, !unwritten.contains(key) { unwritten.append(key) }
            }
        }
    }

    private func send(_ text: String?, key: String, through writes: ChatWrites) async throws {
        guard let text else {
            let _: ChatDone = try await writes.perform(.chatDraftClear) {
                ChatDraftClearRequest(requestID: $0, surfaceKey: key)
            }
            return
        }
        // The engine saves only what fits; an old default may be any length.
        guard EmbeddedDraftLimit.fits(text) else { throw TooLongError() }
        let _: ChatDone = try await writes.perform(.chatDraftSave) {
            ChatDraftSaveRequest(requestID: $0, surfaceKey: key, text: text)
        }
    }

    private struct TooLongError: LocalizedError {
        var errorDescription: String? { "the text is too long for one request" }
    }
}

/// The store of a database chat requested before the database opened: every
/// read and write fails with a reason the chat shows.
@MainActor
private final class UnavailableEmbeddedChatStore: EmbeddedChatStore {
    struct DatabaseNotOpenError: LocalizedError {
        var errorDescription: String? { "The database isn't open yet." }
    }

    var dbPath: String? { nil }
    func loadMessages() throws -> [ChatMessageRecord] { throw DatabaseNotOpenError() }
    func beginTurn(ownerText: String?, turnID: String, provider: String?) async throws -> (ownerID: Int64?, assistantID: Int64) {
        throw DatabaseNotOpenError()
    }
    func saveProgress(messageID: Int64, text: String) async throws { throw DatabaseNotOpenError() }
    func finalize(messageID: Int64, text: String, status: String, errorCode: String?, errorMessage: String?) async throws {
        throw DatabaseNotOpenError()
    }
    func append(role: String, text: String) async throws -> Int64 { throw DatabaseNotOpenError() }
}

/// The main chat's tray is the embedded engine's (#3001 M1): Core sees it only through this protocol.
extension ChatAttachmentTray: EmbeddedAttachmentTray {
    package var sendableIDs: [Int64] { sendable.map(\.id) }
}

extension EmbeddedChatEngine {
    /// The draft's files as the composer shows them; nil on a surface that takes none.
    var chatAttachmentTray: ChatAttachmentTray? { attachmentTray as? ChatAttachmentTray }
}
