import Foundation
import WatchtowerCore
import WatchtowerInterface

/// The assistant tabs of ONE target: the conversation list, which tab is
/// active, and one `TargetChatViewModel` per conversation the user has opened.
///
/// The chat VMs are owned here rather than by the view precisely so a turn
/// started in one tab keeps streaming while the operator reads another — and,
/// because the container itself lives in `TargetAssistantCenter` on `AppState`,
/// so it also keeps streaming after the operator leaves the target screen
/// (house rule: async operations survive navigation).
@MainActor
@Observable
final class TargetAssistantViewModel {
    /// Builds the chat VM for one conversation. Injected by tests; production
    /// uses the real `TargetChatViewModel`.
    typealias ChatFactory = (Int64) -> TargetChatViewModel

    /// Title a tab carries until its first user message renames it.
    static let newChatTitle = "New chat"
    /// How much of that first message becomes the tab's title.
    static let titleLimit = 30
    /// A brainstorm's tab (C13): this name, then "Brainstorm 2" and so on.
    static let brainstormTitle = "Brainstorm"

    let targetID: Int

    /// Every conversation of this target, oldest first — the tab order.
    private(set) var conversations: [ChatConversation] = []
    private(set) var activeConversationID: Int64?
    /// The chat VM of the active tab. Kept as stored state (never lazily created
    /// inside `body`) so rendering the section has no side effects.
    private(set) var activeChat: TargetChatViewModel?
    private(set) var errorMessage: String?

    /// Forwarded to every chat VM this container owns: an applied action or a
    /// finished turn is activity on the target. Set by the host screen, which
    /// re-derives its next-step staleness badge from it.
    var onTargetActivity: (() -> Void)?

    private let dbManager: DatabaseManager
    private let embeddedChats: EmbeddedChatCenter?
    private let chatWrites: ChatWrites
    private let makeChat: ChatFactory
    private let firstTabTitle: String
    private var chats: [Int64: TargetChatViewModel] = [:]
    /// Every tab write, one after another (board #670): they await the
    /// writer, never block the main thread.
    @ObservationIgnored private let writes = SerialWrites()
    /// The tab being created, if any: one at a time, so a second `+` (or a
    /// `load` meanwhile) never opens two; `readyChat()` awaits it.
    private var creating: Task<Int64?, Never>?
    /// Chats whose brainstorm name is being written.
    private var namingBrainstorm: Set<Int64> = []
    /// The tab list could not be read: which chats the target has is unknown.
    private var listUnread = false
    /// Tabs whose close is under way: their Close does nothing meanwhile.
    private(set) var closingIDs: Set<Int64> = []
    @ObservationIgnored private var isStopped = false
    /// A tab is being created: `+` and Start a chat are disabled meanwhile.
    var isCreating: Bool { creating != nil }

    /// `embeddedChats` hands each tab its engine (the app-wide turn limit);
    /// nil in tests, where every tab runs its own.
    init(
        target: Target,
        viewModel: TargetsViewModel,
        dbManager: DatabaseManager,
        writes: ChatWrites,
        chatFactory: ChatFactory? = nil,
        embeddedChats: EmbeddedChatCenter? = nil
    ) {
        self.embeddedChats = embeddedChats
        self.chatWrites = writes
        self.targetID = target.id
        self.dbManager = dbManager
        self.firstTabTitle = "Task: \(String(target.text.prefix(60)))"
        self.makeChat = chatFactory ?? { conversationID in
            TargetChatViewModel(
                target: target,
                viewModel: viewModel,
                dbManager: dbManager,
                writes: writes,
                conversationID: conversationID,
                center: embeddedChats
            )
        }
        load()
    }

    // MARK: - Loading

    /// Reads the tab list and selects the conversation the user last worked in —
    /// the row the pre-tabs `fetchByContext` would have returned — so a target
    /// with a single conversation behaves exactly as it did before tabs. A target
    /// that has never been chatted with gets its one tab here, on first use:
    /// its write awaits the writer, so the tab (and `activeChat`) shows once it
    /// landed — `readyChat()` waits for it.
    func load() {
        do {
            conversations = try dbManager.dbPool.read { db in
                try ChatConversationQueries.fetchAllByContext(
                    db, type: "target", id: String(targetID)
                )
            }
        } catch {
            // A failed read is "unknown", never "this target has no chats":
            // falling through to the create below would open a duplicate tab and
            // hide the existing ones. The screen offers "Start a chat" instead.
            conversations = []
            listUnread = true
            errorMessage = "Failed to load chats: \(error.localizedDescription)"
            return
        }
        listUnread = false
        if let newest = mostRecentlyUpdated() {
            select(newest.id)
        } else {
            startCreating(title: firstTabTitle)
        }
    }

    /// The active tab's chat once a first tab being created has landed; nil
    /// when there is none (a failed read or create, `errorMessage` says why).
    func readyChat() async -> TargetChatViewModel? {
        if activeChat == nil, let creating { _ = await creating.value }
        return activeChat
    }

    /// The chat a brainstorm of this target runs in (D12): the active chat when
    /// it has no messages, otherwise a new tab — a brainstorm never enters a
    /// conversation, and the other chats keep their messages and any reply
    /// being written. A new tab has the brainstorm's name (C13) from the start;
    /// the empty chat gets it once its mark is written (`nameBrainstorm`). Nil when the chats cannot be read (they are read
    /// again on each call) or the tab could not be created; `errorMessage`
    /// says why, and nothing changed.
    func brainstormChat() async -> TargetChatViewModel? {
        await settleTabs()
        // Still unknown chats: a new tab would stand beside ones nobody can see.
        guard !listUnread else { return nil }
        errorMessage = nil
        if let id = activeConversationID, let chat = activeChat, isUnused(chat, conversationID: id) { return chat }
        let title = Self.brainstormTitle(among: conversations.map(\.title))
        guard let created = await startCreating(title: title).value, activeConversationID == created else { return nil }
        return activeChat
    }

    /// The chat whose brainstorm was just opened gets the brainstorm's name
    /// (C13), unless the owner named it. Queued at once, and its first message
    /// does not title it meanwhile.
    func nameBrainstorm(_ chat: TargetChatViewModel) -> Task<Void, Never>? {
        guard let id = chats.first(where: { $0.value === chat })?.key, isUnnamed(id),
              let write = renameWrite(id, to: Self.brainstormTitle(among: conversations.map(\.title))) else { return nil }
        namingBrainstorm.insert(id)
        return Task { [self] in
            await write.value
            namingBrainstorm.remove(id)
        }
    }

    /// D14: the active chat, when it holds only this same brainstorm text
    /// and no word of a reply (`TargetChatViewModel.awaitsBrainstormReply`):
    /// Brainstorm pressed again retries there instead of opening a tab.
    /// Nil for every other chat; `brainstormChat()` then chooses as ever.
    func brainstormRetryChat(for text: String) async -> TargetChatViewModel? {
        await settleTabs()
        guard let chat = activeChat, chat.awaitsBrainstormReply(to: text) else { return nil }
        return chat
    }

    /// Before a brainstorm chooses its chat: a first tab or a "+" under way
    /// lands (its tab may be the empty one), and a tab list that could not be
    /// read is read again, since a failed read is not final.
    private func settleTabs() async {
        while let creating { _ = await creating.value }
        guard listUnread else { return }
        load()
        // `load` starts the first tab of a target that has none.
        while let creating { _ = await creating.value }
    }

    /// No message, sent or being sent: a failed read counts as "has messages".
    private func isUnused(_ chat: TargetChatViewModel, conversationID: Int64) -> Bool {
        guard !chat.hasPendingWork, !chat.isStreaming else { return false }
        do {
            return try dbManager.dbPool.read { db in
                try ChatMessageQueries.fetchByConversation(db, conversationID: conversationID).isEmpty
            }
        } catch {
            return false
        }
    }

    /// The tab still carries a name the app gave it before any message.
    private func isUnnamed(_ conversationID: Int64) -> Bool {
        guard let title = conversations.first(where: { $0.id == conversationID })?.title else { return false }
        return Self.isPlaceholderTitle(title) || title == firstTabTitle
    }

    /// The next brainstorm name among a target's tab titles: one past the
    /// highest the app has given ("Brainstorm" counts as 1).
    static func brainstormTitle(among titles: [String]) -> String {
        let taken = titles.compactMap { title -> Int? in
            let trimmed = title.trimmingCharacters(in: .whitespaces)
            if trimmed == brainstormTitle { return 1 }
            guard trimmed.hasPrefix(brainstormTitle + " "),
                  let number = Int(trimmed.dropFirst(brainstormTitle.count + 1)), number >= 2,
                  trimmed == "\(brainstormTitle) \(number)" else { return nil }
            return number
        }
        guard let highest = taken.max() else { return brainstormTitle }
        return "\(brainstormTitle) \(highest + 1)"
    }

    /// Newest by `updated_at`, ties resolved toward the earlier tab (the list is
    /// already in creation order).
    private func mostRecentlyUpdated() -> ChatConversation? {
        conversations.reduce(nil) { best, candidate in
            guard let best else { return candidate }
            return candidate.updatedAt > best.updatedAt ? candidate : best
        }
    }

    // MARK: - Tabs

    func select(_ conversationID: Int64) {
        guard conversations.contains(where: { $0.id == conversationID }) else { return }
        activeConversationID = conversationID
        activeChat = chatViewModel(for: conversationID)
    }

    /// The VM for one tab, created on first visit and kept for the container's
    /// lifetime — switching tabs never tears a streaming turn down.
    @discardableResult
    func chatViewModel(for conversationID: Int64) -> TargetChatViewModel {
        if let existing = chats[conversationID] { return existing }
        let chat = makeChat(conversationID)
        chat.onTargetActivity = { [weak self] in self?.onTargetActivity?() }
        chat.onUserMessage = { [weak self] text in
            self?.autoTitle(conversationID: conversationID, from: text)
        }
        chats[conversationID] = chat
        return chat
    }

    /// The VM of a tab the user has already visited, without creating one.
    func loadedChat(_ conversationID: Int64) -> TargetChatViewModel? {
        chats[conversationID]
    }

    /// Whether that tab's agent is mid-turn — drives the chip's working dot.
    func isWorking(_ conversationID: Int64) -> Bool {
        chats[conversationID]?.isStreaming ?? false
    }

    /// Whether ANY of this target's tabs is mid-turn or mid-write, or a tab
    /// is being created. The center refuses to evict a container while this
    /// is true.
    var isAnyWorking: Bool {
        creating != nil || !closingIDs.isEmpty || chats.values.contains { $0.hasPendingWork }
    }

    /// Whether any tab's composer holds something unsent: the center keeps the
    /// container then, as the idle sweep keeps such an engine.
    var hasUnsentInput: Bool { chats.values.contains { $0.engine.hasUnsentInput } }

    /// Opens a fresh tab and makes it active once its row is written. Titled
    /// "New chat" until its first user message names it. Nil while another
    /// tab is being created, or when the write failed.
    @discardableResult
    func newConversation() async -> Int64? {
        guard creating == nil else { return nil }
        return await startCreating(title: Self.newChatTitle).value
    }

    @discardableResult
    private func startCreating(title: String) -> Task<Int64?, Never> {
        if let creating { return creating }
        let task = Task { [self] in
            defer { creating = nil }
            return await createConversation(title: title)
        }
        creating = task
        return task
    }

    private func createConversation(title: String) async -> Int64? {
        let (pool, chatWrites) = (dbManager.dbPool, chatWrites)
        let contextID = String(targetID)
        do {
            let conversation = try await writes.runThrowing {
                let created: ChatNewResponse = try await chatWrites.perform(.chatNew) {
                    ChatNewRequest(requestID: $0, context: ChatContext(type: "target", id: contextID, title: title))
                }
                guard let row = try await pool.read({ try ChatConversationQueries.fetchByID($0, id: created.conversationID) })
                else { throw ChatContextGoneError() }
                return row
            }
            // A `load` meanwhile may have read the new row already. Appending
            // keeps the list in creation order — the new tab is newest.
            if !conversations.contains(where: { $0.id == conversation.id }) { conversations.append(conversation) }
            // A container stopped meanwhile (the center dropped it) opens no tab.
            if !isStopped { select(conversation.id) }
            return conversation.id
        } catch {
            errorMessage = "Failed to open a new chat: \(error.localizedDescription)"
            return nil
        }
    }

    func rename(_ conversationID: Int64, to title: String) async {
        await renameWrite(conversationID, to: title)?.value
    }

    /// Queues the rename right away (the auto-title runs from a synchronous
    /// send); the tab's label follows once it landed.
    @discardableResult
    private func renameWrite(_ conversationID: Int64, to title: String) -> Task<Void, Never>? {
        let trimmed = title.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty,
              conversations.contains(where: { $0.id == conversationID }) else { return nil }
        let chatWrites = chatWrites
        return writes.start { [weak self] in
            do {
                let _: ChatDone = try await chatWrites.perform(.chatSetTitle) {
                    ChatSetTitleRequest(requestID: $0, conversationID: conversationID, title: trimmed)
                }
            } catch {
                self?.errorMessage = "Failed to rename the chat: \(error.localizedDescription)"
                return
            }
            self?.reloadConversation(conversationID)
        }
    }

    /// Returns once every tab write queued so far has landed or failed
    /// (tests; the auto-title is queued by a synchronous send).
    func writesSettled() async {
        await writes.idle()
    }

    /// Closes a tab: the conversation AND its messages are deleted. The last
    /// remaining tab cannot be closed — a target always keeps one assistant
    /// thread.
    func close(_ conversationID: Int64) async {
        guard conversations.count > 1, !closingIDs.contains(conversationID),
              conversations.contains(where: { $0.id == conversationID }) else { return }
        closingIDs.insert(conversationID)
        defer { closingIDs.remove(conversationID) }
        // Stop the turn BEFORE the rows go: cancelling persists whatever the
        // assistant had already streamed, and that write must land in the
        // conversation while it still exists (afterwards it would either fail or
        // orphan a row that the delete below can no longer take with it).
        chats[conversationID]?.cancelStream()
        // A reply whose changes are being written cannot be stopped: its
        // rows go only once it has ended.
        await chats[conversationID]?.engine.finished()
        let chatWrites = chatWrites
        do {
            try await writes.runThrowing {
                // Go deletes the messages with the conversation, in one
                // transaction (`chat.delete` scoped to target chats).
                let _: ChatDone = try await chatWrites.perform(.chatDelete) {
                    ChatDeleteRequest(requestID: $0, conversationID: conversationID, contextType: "target")
                }
            }
        } catch let error as ChatWriteError where error.isGone {
            // Already gone: the tab closes.
        } catch {
            errorMessage = "Failed to close the chat: \(error.localizedDescription)"
            return
        }
        // Found again: the list may have changed while the delete waited.
        guard let index = conversations.firstIndex(where: { $0.id == conversationID }) else { return }
        chats[conversationID]?.stop()
        // Also for a tab not opened since the launch: its unsent text is a row no engine holds.
        embeddedChats?.drop(EmbeddedChatKey(contextType: "target", contextID: String(targetID), conversationID: conversationID))
        chats[conversationID] = nil
        conversations.remove(at: index)
        if activeConversationID == conversationID, !conversations.isEmpty {
            let fallback = conversations[min(index, conversations.count - 1)]
            select(fallback.id)
        }
    }

    /// Tears down every tab's VM — the center calls it before dropping this
    /// container so no evicted tab keeps a GRDB observation running. Only ever
    /// called for an idle container (`isAnyWorking == false`).
    func stop() {
        isStopped = true
        for chat in chats.values {
            chat.stop()
            embeddedChats?.release(chat.engine.spec.key)
        }
        chats.removeAll()
        activeChat = nil
        activeConversationID = nil
    }

    // MARK: - Titling

    /// Names a still-unnamed tab after its first user message. A tab the user
    /// (or an earlier message) already named is left alone.
    private func autoTitle(conversationID: Int64, from text: String) {
        guard !namingBrainstorm.contains(conversationID),
              let conversation = conversations.first(where: { $0.id == conversationID }),
              Self.isPlaceholderTitle(conversation.title) else { return }
        renameWrite(conversationID, to: Self.autoTitle(from: text))
    }

    static func isPlaceholderTitle(_ title: String) -> Bool {
        let trimmed = title.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty || trimmed == newChatTitle
    }

    /// The first ~30 characters of a message, whitespace collapsed onto one line.
    static func autoTitle(from text: String) -> String {
        let collapsed = text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
        guard collapsed.count > titleLimit else { return collapsed }
        let head = collapsed.prefix(titleLimit).trimmingCharacters(in: .whitespaces)
        return head + "…"
    }

    // MARK: - Helpers

    /// Re-reads one row after a write — `ChatConversation` is an immutable
    /// record, so the list is refreshed from the DB rather than patched.
    private func reloadConversation(_ conversationID: Int64) {
        guard let index = conversations.firstIndex(where: { $0.id == conversationID }) else { return }
        do {
            guard let fresh = try dbManager.dbPool.read({ db in
                try ChatConversationQueries.fetchByID(db, id: conversationID)
            }) else { return }
            conversations[index] = fresh
        } catch {
            // The write already landed, so this is a stale label, not lost data
            // — and `errorMessage` would not be rendered on this path anyway
            // (the chat screen shows it only when there is no active chat).
            // Heal it by re-reading the list instead; deliberately NOT load(),
            // which would also re-select the newest tab and move the owner off
            // the chat they are reading. If the retry fails too the label stays
            // stale until the next load, which is the honest outcome here.
            refreshConversationList(after: error)
        }
    }

    /// Second chance for `reloadConversation`: re-read every row, no selection
    /// side effects. Logs rather than surfacing, because by this point the
    /// user-visible state is a tab title one revision behind the database.
    private func refreshConversationList(after original: any Error) {
        do {
            conversations = try dbManager.dbPool.read { db in
                try ChatConversationQueries.fetchAllByContext(
                    db, type: "target", id: String(targetID)
                )
            }
        } catch {
            print("TargetAssistant: chat list is stale — row re-read failed (\(original)), list re-read failed (\(error))")
        }
    }
}
