import Foundation
import GRDB
import Observation
import WatchtowerChatText
import WatchtowerCore
import WatchtowerInterface

/// The owner's chat with Watchman about one goal (spec 2026-12-09-watchman-mode §4): `context_type = 'watchman_goal'`,
/// `context_id` = the target, one conversation per target. Go composes each turn (`ai query --compose watchman_goal`)
/// and mounts only the goal's own tools, which propose; the daemon writes its decisions and notes into the same
/// conversation.
enum WatchmanChatSurface {
    static let contextType = "watchman_goal"
    static let surface = AgentSurface.watchman.rawValue
    static let placeholder = "Message Watchman…"
    static let emptyHint = "Ask Watchman how the goal goes, or tell it what to change."
    static let runningElsewhere = "Answering from your iPhone…"
    /// A turn sent from the Mac names itself: the session tools write only inside a turn whose origin was read
    /// (absence never means the Mac; spec 2026-12-13-watchman-chat-session-control §4).
    static let turnOriginArgs = ["--turn-origin", "mac"]

    /// The target's conversation; the first one is made by the daemon, which hands back the same one when Watchman's
    /// own first note (`watchmangoal.ConversationFor`) came before.
    static func conversation(target: Int64, dbPool: DatabasePool, writes: ChatWrites) async throws -> Int64 {
        let (known, title) = try await dbPool.read { db in
            (try WatchmanGoalQueries.conversation(db, target: target),
             try String.fetchOne(db, sql: "SELECT text FROM targets WHERE id = ?", arguments: [target]))
        }
        if let known { return known }
        let created: ChatNewResponse = try await writes.perform(.chatNew) {
            ChatNewRequest(requestID: $0, context: ChatContext(type: contextType, id: String(target),
                                                               title: title ?? "", reuse: true))
        }
        return created.conversationID
    }

    /// No system prompt, replay, purpose, provider or model from here: Go composes them, and `ai query` reads the
    /// chat's model pick from its row (#3014 D-M2; argv carries ids only, CHAT-04). The chat's tools are always
    /// mounted, whatever the pick, as the hub mounts them for the phone (`--tools chat --surface watchman`): Go decides
    /// from the turn's provider (D-M4) and, on a provider with no tool child, drops them and answers draft-only; the
    /// pill's `toolsLine` says so beforehand. `pick` (the chat's pill) only informs the composer: its attachment
    /// controls follow the provider the turn will run on (a pinned pick over the running reply's route), and no turn
    /// starts while a pick is being stored.
    @MainActor static func spec(target: Int64, conversationID: Int64, pick: WatchmanModelPill? = nil) -> ChatSurfaceSpec {
        ChatSurfaceSpec(
            key: EmbeddedChatKey(contextType: contextType, contextID: String(target), conversationID: conversationID),
            persistence: .database(conversationID: conversationID),
            toolAccess: .actions(surface: surface),
            ownerInstructions: true,
            systemPrompt: { "" },
            feedDrawsActionCards: true,
            historyInPrompt: false,
            compose: contextType,
            composeArgs: turnOriginArgs,
            holdsTurns: { pick?.storing ?? false },
            emptyHint: emptyHint,
            starterPrompts: [],
            proposedProvider: { pick?.effectiveProvider },
            pinnedProvider: { pick?.pickedProvider },
            isNote: isNote,
            retryNeedsLeaf: WatchmanChatMark.isCheckinTrigger,
            attachments: true,
            filesNeedText: false,
            quotes: true,
            branches: true
        )
    }

    /// Watchman's own notes carry no turn: they are no reply.
    static func isNote(_ message: ChatMessageRecord) -> Bool {
        message.turnID.isEmpty
    }
}

/// One goal's open chat, shared by every view on that goal (two sessions of one target show one chat): the engine, what
/// Watchman's own notes in it are, and the turns another process runs in it.
@MainActor
@Observable
final class WatchmanChat {
    /// Decides an approval in the daemon; a sentence when it was refused.
    typealias Decide = @MainActor (AgentActionFeed.TowerDecision, Int64) async -> String?

    let targetID: Int64
    let conversationID: Int64
    let engine: EmbeddedChatEngine
    /// The chat's model pick (D-M3).
    let modelPick: WatchmanModelPill
    /// Watchman's own notes, by message id.
    private(set) var marks: [Int64: WatchmanChatMark] = [:]
    /// The decisions those notes tell of, by item id.
    private(set) var items: [Int64: WatchmanItem] = [:]

    @ObservationIgnored private let dbPool: DatabasePool
    @ObservationIgnored private let center: EmbeddedChatCenter
    @ObservationIgnored private let lockHeld: @MainActor (Int64) -> Bool
    @ObservationIgnored private let remember: RememberCenter?
    @ObservationIgnored private var rememberRead: Set<Int64> = []
    @ObservationIgnored private var viewers = 0
    /// The notes reads started, numbered; `notesShown` is the number of the newest one whose answer is shown. An
    /// older answer is dropped only once a newer one was shown, so overlapping looks never publish out of order and
    /// a newer look that failed never hides an older good one.
    @ObservationIgnored private var notesReads = 0
    @ObservationIgnored private var notesShown = 0
    /// A test seam: runs after a notes read, before its answer is shown.
    @ObservationIgnored var afterNotesRead: (@MainActor () async throws -> Void)?

    init(
        targetID: Int64,
        conversationID: Int64,
        dbPool: DatabasePool,
        center: EmbeddedChatCenter,
        writes: ChatWrites,
        providerAllowed: @escaping @MainActor (String) -> Bool = { _ in true },
        decide: @escaping Decide,
        lockHeld: (@MainActor (Int64) -> Bool)? = nil,
        remember: RememberCenter? = nil
    ) {
        self.targetID = targetID
        self.conversationID = conversationID
        self.dbPool = dbPool
        self.center = center
        self.lockHeld = lockHeld ?? Self.probe(dbPath: dbPool.path)
        self.remember = remember
        // A goal reopened while its engine lives gets that engine's pill back (a pick still being stored holds on).
        modelPick = WatchmanModelPill.forChat(conversationID: conversationID, dbPool: dbPool, writes: writes,
                                              allowed: providerAllowed)
        // The center repoints an engine it kept to this spec (`EmbeddedChatCenter.engine(for:)`).
        engine = center.engine(for: WatchmanChatSurface.spec(target: targetID, conversationID: conversationID,
                                                             pick: modelPick))
        modelPick.onSettled = { [weak engine] in engine?.turnsReleased() }
        // Only the daemon can run what this chat proposes: a decision never goes to the `watchtower actions` child.
        engine.actionFeed?.towerDecide = decide
        engine.onTurnFinished = { [weak self] _ in Task { @MainActor in await self?.follow(drains: false) } }
    }

    /// The decision line of journal item `item` in this chat, if Watchman wrote one and the version shown holds it
    /// (#3014 D7b): a line on another branch has no row to focus, so "In chat" is not offered, as for a missing one.
    func message(ofItem item: Int64) -> Int64? {
        guard let id = marks.first(where: { $0.value == .decision(item: item) })?.key,
              engine.messages.contains(where: { $0.id == id }) else { return nil }
        return id
    }

    /// The check-in trigger rows, known from each row's own key: hidden from the first render, before any notes read.
    var checkinTriggers: Set<Int64> {
        Set(engine.messages.filter { WatchmanChatMark.isCheckinTrigger($0.message) }.map(\.id))
    }

    /// The marks as the feed draws them: a plain note is known from its row's own key, like a check-in's trigger, so
    /// it is Watchman's row while the notes are read and when that read fails.
    var rowMarks: [Int64: WatchmanChatMark] {
        engine.messages.reduce(into: marks) { marks, item in
            guard let key = item.message.clientKey, WatchmanChatMark(clientKey: key) == .note else { return }
            marks[item.id] = .note
        }
    }

    /// The newest goal-reached report: only that one draws as the report card.
    var reachedMessage: Int64? {
        marks.filter { if case .goalReached = $0.value { true } else { false } }.keys.max()
    }

    /// A view of the goal came on screen, or went; the engine is released only when none shows it.
    func appeared() {
        viewers += 1
        if viewers == 1 { center.markShown(engine.spec.key) }
    }

    func disappeared() {
        guard viewers > 0 else { return }
        viewers -= 1
        if viewers == 0 { center.markHidden(engine.spec.key) }
    }

    /// One look at the conversation as other processes left it: the daemon's notes, the phone's turn. While another
    /// process holds the turn lock its reply says so and offers no Retry (`InboxTuningChat.followTurns`).
    /// A free lock sends the first waiting message. `drains` false: the look a turn's own end asks for, which starts
    /// nothing, or a refused message would be tried again at once; the view's next look sends it.
    func follow(drains: Bool = true) async {
        let held = lockHeld(conversationID)
        engine.refresh()
        // Watchman's own notes say nothing about who answers (`isNote`).
        let newest = engine.newestReply?.id
        if engine.isStreaming || !held {
            engine.setTurnHeldElsewhere(false, drains: drains && !held)
        } else if !engine.isStarting {
            engine.setTurnHeldElsewhere(newest == nil || newest != engine.ownReplyID, drains: false)
        }
        engine.retryFromNewestReply()
        readRememberMarks()
        await modelPick.read()
        await readNotes()
    }

    private func readNotes() async {
        let conversationID = conversationID
        notesReads += 1
        let number = notesReads
        do {
            let (marks, items) = try await dbPool.read { db in
                let marks = try WatchmanGoalQueries.chatMarks(db, conversation: conversationID)
                let ids = Set(marks.values.compactMap { mark -> Int64? in if case let .decision(id) = mark { id } else { nil } })
                return (marks, try WatchmanJournalQueries.items(db, ids: ids))
            }
            try await afterNotesRead?()
            // A later look's answer is already shown: it is newer than this one.
            guard number > notesShown else { return }
            notesShown = number
            let byID = Dictionary(items.map { ($0.id, $0) }) { first, _ in first }
            if marks != self.marks { self.marks = marks }
            if byID != self.items { self.items = byID }
        } catch {
            // A decision or a report then shows as a plain message (a plain note is known from its row); the next look reads again.
            NSLog("WatchmanChat: reading the notes of %lld: %@", conversationID, error.localizedDescription)
        }
    }

    private func readRememberMarks() {
        guard let remember else { return }
        let owners = engine.messages.filter { item in
            item.message.isUser && !rememberRead.contains(item.id)
                && RememberCommand.parse(ChatOwnerText.displayParts(item.message.text).body) != nil
        }
        let ids = owners.map(\.id)
        guard !ids.isEmpty else { return }
        rememberRead.formUnion(ids)
        remember.loadOutcomes(messageIDs: ids, announcing: [])
    }

    private static func probe(dbPath: String) -> @MainActor (Int64) -> Bool {
        { conversationID in
            do {
                return try ChatTurnLockProbe.isHeld(dbPath: dbPath, conversationID: conversationID)
            } catch {
                NSLog("WatchmanChat: probing the turn lock of %lld failed: %@", conversationID, "\(error)")
                return false
            }
        }
    }
}

/// The open Watchman chats, one per target, alive while a view holds one.
@MainActor
final class WatchmanChats {
    private struct Open { weak var chat: WatchmanChat? }
    private var open: [Int64: Open] = [:]
    private let find: @MainActor (Int64) async throws -> Int64
    private let make: @MainActor (_ target: Int64, _ conversation: Int64) -> WatchmanChat

    init(find: @escaping @MainActor (Int64) async throws -> Int64,
         make: @escaping @MainActor (_ target: Int64, _ conversation: Int64) -> WatchmanChat) {
        self.find = find
        self.make = make
    }

    /// The chat another view has open now: a view that took its goal over shows it from its first frame.
    func opened(target: Int64) -> WatchmanChat? { open[target]?.chat }

    func chat(target: Int64) async throws -> WatchmanChat {
        if let chat = open[target]?.chat { return chat }
        let conversation = try await find(target)
        // Two views opened together: the first one's chat serves both.
        if let chat = open[target]?.chat { return chat }
        let chat = make(target, conversation)
        open = open.filter { $0.value.chat != nil }
        open[target] = Open(chat: chat)
        return chat
    }
}
