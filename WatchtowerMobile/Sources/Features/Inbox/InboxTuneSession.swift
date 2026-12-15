import ChatUI
import ChatWire
import Foundation
import Observation
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync

/// What an open Tune sheet shows: the chat, or why it cannot (this phone not allowed chat, or chat off on the hub —
/// the Chats tab's own titles and lines).
enum InboxTuneContent: Equatable {
    case chat
    case blocked(title: String, line: String)
}

/// One open Tune sheet, made when its button is pressed and kept for the sheet's life: its folder (captured then, so
/// a feed that changes under it never blanks the sheet), the client over the Tune kinds, and the conversation and
/// composer on it. It follows the hub's gate (`follow`): reachability, Send held while the Mac is away, the chat
/// asked for once the hub answers, and the content replaced (messages dropped) when this phone may no longer see it.
@MainActor
@Observable
final class InboxTuneSession: Identifiable {
    let id = UUID()
    let folderID: Int64
    let client: TuneChatClient
    let conversation: ChatConversationModel
    let composer: ChatComposerModel
    private(set) var content = InboxTuneContent.chat
    /// The artifact the viewer shows (a reply's artifact button).
    var artifact: ChatArtifactContent?
    @ObservationIgnored private weak var center: ChatsCenter?
    @ObservationIgnored private(set) var visible = false
    @ObservationIgnored private var starting = false
    /// The last `tune_start` was refused or failed: its reason is the composer's line, and Send starts it again.
    @ObservationIgnored private var startFailed = false
    /// The hub answers now, and which tower it is (`follow`): Send's hold reads them.
    @ObservationIgnored private var online = false
    @ObservationIgnored private var host = TowerHost.mac
    /// The kept draft's text the composer last took: while the owner has not typed past it, the composer follows the
    /// kept draft (a relaunch's restore, an applied send's settle).
    @ObservationIgnored private var followed = ""
    /// The kept draft's quotes the composer last took (`followed`'s twin for the Watchman chat's quotes).
    @ObservationIgnored private var followedQuotes: [ChatQuoteDraft] = []
    /// The unsent text an edit set aside (the Mac's `draftBeforeEdit`): back on Cancel Edit, or after the edit started.
    @ObservationIgnored private var draftBeforeEdit = ""
    /// The quotes the field held when the edit began, set aside with `draftBeforeEdit` (an edit carries none of them).
    @ObservationIgnored private var quotesBeforeEdit: [ChatQuoteDraft] = []
    /// The message of the recovered edit this composer took from the kept draft (`takeEdit`), until it ends: when the
    /// kept draft stops naming it (the session that sent that edit saw it applied), the field leaves Edit mode.
    @ObservationIgnored private var adoptedEdit: Int64?

    init(center: ChatsCenter, folderID: Int64, client: TuneChatClient, conversation: ChatConversationModel) {
        self.center = center
        self.folderID = folderID
        self.client = client
        self.conversation = conversation
        composer = ChatComposerModel(conversation: conversation)
        conversation.onConversationCreated = { [weak self] id in self?.adopted(id) }
        // As the Chats tab's screens (`ChatsCenter.conversation`): a queued message on its way when the sheet closed
        // comes back unsent into the chat's open composer or its kept draft (with its key); a Send applied after the
        // sheet closed leaves only its key there (the coordinator settled the kept text). The closures outlive the
        // session while a send of the composer is on its way.
        composer.onLateReturn = { [weak center, weak conversation, weak composer] returned in
            guard let id = conversation?.conversationID else { return }
            center?.keepLateReturn(returned, conversation: id, from: composer)
        }
        composer.onLateApplied = { [weak center, weak conversation, weak composer] sent in
            guard let id = conversation?.conversationID else { return }
            center?.dropLateApplied(sent, conversation: id, from: composer, openFollowsKeptDraft: true)
        }
        // The Watchman chat takes files (the main chat's shell pills): a queued message freezes the pills staged with
        // it, and files alone are a message (#3014 B4: the hub's `tune_turn` takes blank text with files; an older
        // tower refuses it `invalid_params`, shown under the field with the text and pills kept). The Inbox Tune
        // sheet takes none, so its Send still needs text.
        if client.watchman != nil {
            composer.shellFileHooks = ChatShellFileHooks(
                freeze: { [weak center, weak conversation] in
                    center?.drafts.freezeStagedFiles(conversation: conversation?.conversationID ?? 0)
                },
                restore: { [weak center] key in center?.drafts.restoreFrozenFiles(key) },
                discard: { [weak center] key in center?.drafts.discardFrozenFiles(key) }
            )
        }
    }

    /// The chat's id is known: the composer takes its kept draft (what was typed, or a send a relaunch gave back
    /// with its reason as `notice`), and Send is held while a send of it is still on its way.
    private func adopted(_ id: Int64) {
        // What was typed while the chat opened goes beside the kept draft (as a relaunch's restore merges), and is kept.
        // No send runs here: Send only ever starts the chat while it is not open (`send`).
        let typed = composer.draft.trimmingCharacters(in: .whitespacesAndNewlines)
        let keptDraft = center?.drafts.draft(id) ?? ChatDraft()
        let kept = keptDraft.text
        if keptDraft.editing != nil {
            // A recovered edit (a relaunch, or a refusal after the sheet closed, gave it back) is still an edit: its
            // text takes the field and the next Send replaces that message. What was typed meanwhile is never merged
            // into it: it joins the text the edit set aside, which Cancel Edit brings back.
            let aside = keptDraft.beforeEdit ?? ChatDraftAside()
            let held = composer.quotes
            composer.draft = kept
            composer.quotes = keptDraft.quotes
            takeEdit(keptDraft, aside: ChatDraftAside(
                text: [aside.text, typed].filter { !$0.isEmpty }.joined(separator: "\n\n"),
                quotes: aside.quotes + held.filter { quote in !aside.quotes.contains { $0.id == quote.id } }
            ))
        } else if typed.isEmpty {
            // Into an empty field the kept draft comes whole, with the key of a queued message that came back
            // unanswered: a Send of it repeats that key.
            composer.absorb(ChatComposerDraft(text: kept, quotes: keptDraft.quotes, clientKey: keptDraft.clientKey))
            composer.editing = nil
        } else {
            if !kept.isEmpty, kept != composer.draft { composer.draft = kept + "\n\n" + composer.draft }
            let added = keptDraft.quotes.filter { quote in !composer.quotes.contains { $0.id == quote.id } }
            composer.quotes = added + composer.quotes
        }
        followed = composer.draft
        followedQuotes = composer.quotes
        keepDraft()
        registerComposer()
        updateHold()
    }

    /// A conversation's kept draft changed (`ChatDraftStore.onChange`): the composer follows it while it still shows
    /// the text it last took, so a restore merges in and an applied send leaves, and what the owner typed since stays.
    /// Not while this composer's own send is on its way: it settles its own field when the send is applied, and the
    /// coordinator's settle of the kept draft (no composer on screen: the sheet blocked) is the same removal, so
    /// following it too would cut the field twice. One remover per copy: the composer for the field, the coordinator
    /// for the kept draft.
    func draftChanged(_ id: Int64) {
        guard id == conversation.conversationID, let keptDraft = center?.drafts.draft(id) else { return }
        let kept = keptDraft.text
        if composer.inFlightKey == nil, keptDraft.editing != nil, composer.editing == nil {
            // An edit given back while the chat is open (a relaunch's) returns with its target; the field's text and
            // quotes are set aside, never merged into it (the kept draft's own aside is that same text, kept).
            let aside = keptDraft.beforeEdit ?? ChatDraftAside(text: composer.draft, quotes: composer.quotes)
            composer.draft = kept
            composer.quotes = keptDraft.quotes
            takeEdit(keptDraft, aside: aside)
        } else if composer.inFlightKey == nil, keptDraft.editing == nil, let adopted = adoptedEdit,
                  composer.editing == adopted {
            // The recovered edit this field took was applied by the session that sent it (a sheet closed with that
            // edit on its way): the field leaves Edit mode with the follow-up set aside, so the next Send is a new
            // turn, never an edit of a message already replaced. An edit the owner began here on another message
            // is not this one, and stays.
            composer.cancelEditing()
            composer.draft = draftBeforeEdit
            composer.quotes = quotesBeforeEdit
            clearEditStash()
        } else if composer.inFlightKey == nil, composer.draft == followed, composer.draft != kept {
            composer.draft = kept
        }
        // The Watchman chat's quotes follow the same way: a refused send's quotes restored into the kept draft come
        // back to the field while the owner has not changed its quotes since.
        let keptQuotes = keptDraft.quotes
        if composer.inFlightKey == nil, composer.quotes == followedQuotes, composer.quotes != keptQuotes {
            composer.quotes = keptQuotes
        }
        followed = kept
        followedQuotes = keptQuotes
        updateHold()
    }

    /// The center's snapshot moved: the record, and Send's hold (a send recovered after a relaunch, or settled).
    func snapshotChanged() {
        client.snapshotChanged()
        refreshEditKeepsFiles()
        updateHold()
    }

    /// Why Send waits: the hub away; the chat opening (`tune_start` on its way); a send of this chat still on its
    /// way (`ChatsCenter.hold`, as the Chats tab's), so the same text never goes twice. After a refused or failed
    /// start nothing holds: the composer's line says why, and Send starts the chat again (`send`) — it never sends
    /// the turn then, so a turn goes out only through an open chat, kept in `chat_outgoing` before it is queued.
    var currentHold: String? {
        guard online else { return ChatText.waitingForHub(host) }
        guard let id = conversation.conversationID else { return startFailed && !starting ? nil : ChatText.opening(host) }
        return center?.hold(id, composerSending: composer.isSending, host: host)
    }

    /// The composer's Send: the turn while the chat is open, else only the chat's start again.
    func send() {
        guard conversation.conversationID != nil else {
            startChat()
            return
        }
        let editing = composer.editing
        Task { [weak self] in
            guard let self, let editing else {
                _ = await self?.composer.send()
                return
            }
            let applied = await composer.send()
            if applied, composer.editing == nil {
                endEdit(editing)
            } else if !applied, composer.hasLeft, composer.editing == editing {
                // Refused (or unanswered) after the sheet closed: the edit is kept as a recovered edit, as a
                // relaunch's refusal is, so a sheet opened later still has its words and its target.
                keepEdit(notice: composer.notice)
            }
        }
    }

    /// `tune_start` for the newest Tune chat; one at a time.
    private func startChat() {
        guard !starting else { return }
        starting = true
        startFailed = false
        updateHold()
        Task {
            startFailed = await composer.prepareConversation() == nil
            starting = false
            updateHold()
        }
    }

    func updateHold() {
        let hold = currentHold
        if composer.hold != hold { composer.hold = hold }
    }

    /// Why the last send came back after a relaunch; cleared by the next edit.
    var notice: String? {
        conversation.conversationID.flatMap { center?.drafts.draft($0).notice }
    }

    /// The composer's text and quotes, kept with the chat with the key of an unanswered send it is exactly (the next
    /// edit clears a relaunch's notice). Only the Watchman chat quotes; the Inbox Tune sheet's quotes stay empty.
    func keepDraft() {
        // The field holds an edit's text then, never the chat's draft: the kept draft keeps what was there (the text
        // set aside, or a recovered edit with its target), and Cancel Edit or the edit's start saves the field again.
        guard composer.editing == nil, let id = conversation.conversationID else { return }
        center?.keepDraft(id, text: composer.draft, quotes: composer.quotes, clientKey: composer.keptDraft.clientKey)
    }

    /// The sheet is on screen (or left it): the conversation's subscriptions follow. Closing it leaves the chat, as
    /// leaving a Chats tab screen does: the queued messages go back into the field, kept as the chat's draft, and
    /// nothing more is queued or sent from this composer.
    func setVisible(_ visible: Bool) {
        self.visible = visible
        if visible, content == .chat { conversation.start() } else { conversation.stop() }
        registerComposer()
        if visible {
            composer.rejoin()
        } else {
            composer.leave()
            // An edit not on its way is kept as a recovered edit; one on its way is kept if it comes back (`send`).
            if composer.editing != nil, !composer.isSending { keepEdit(notice: nil) }
            keepDraft()
        }
    }

    /// While the chat is on screen its composer settles its own field after a send and takes the chat's late returns;
    /// otherwise (closed, or blocked with no composer shown) an applied send settles the kept draft.
    private func registerComposer() {
        guard visible, content == .chat else {
            center?.composerDisappeared(composer)
            return
        }
        center?.composerAppeared(composer)
        if let id = conversation.conversationID { center?.register(composer, for: id) }
    }

    static func content(_ inputs: ChatsGateInputs, watchman: Bool = false) -> InboxTuneContent {
        guard InboxTune.contentAllowed(grant: inputs.grant) else {
            return .blocked(title: ChatsGateModel.notAllowedTitle,
                            line: ChatsGateModel.notAllowedLine(inputs.host, refusal: inputs.refusal))
        }
        let gate = ChatsGateModel(inputs)
        switch gate.state {
        case .needsUpdate, .turnedOff, .needsRelay, .notAllowed, .unavailable:
            return .blocked(title: gate.title ?? ChatsGateModel.unavailableTitle, line: gate.line ?? "")
        default:
            // A Watchman chat is offered only by a tower that publishes the session's Watchman record.
            guard watchman || inputs.heartbeat == nil || inputs.heartbeat?.capabilities?.inboxTuneOn == true else {
                return .blocked(title: ChatsGateModel.unavailableTitle, line: ChatText.unavailableLine(inputs.host))
            }
            return .chat
        }
    }

    /// The hub's gate moved.
    func follow(_ inputs: ChatsGateInputs) {
        let gate = ChatsGateModel(inputs)
        let next = Self.content(inputs, watchman: client.watchman != nil)
        if next != content {
            content = next
            if next == .chat {
                if visible { conversation.start() }
            } else {
                // Chat went off or this phone lost it: nothing of the chat stays on screen, the viewer included.
                conversation.stop()
                conversation.store = ChatFeedStore()
                artifact = nil
            }
            registerComposer()
        }
        client.setGate(gate, host: inputs.host)
        online = gate.online
        host = inputs.host
        updateHold()
        guard content == .chat, gate.online, conversation.conversationID == nil else { return }
        startChat()
    }

    /// The feed's context: copy, links, artifacts and fixed answers — no continue or sources. The Watchman chat also
    /// quotes an answer into the next message (#3014 C3), the main chat's `ChatQuoteReply` path through the composer;
    /// the Inbox Tune sheet does not. On a tower whose record says `branches` (#3014 D8b) the Watchman chat edits an
    /// owner message (the composer's edit mode), regenerates a reply, switches branches and offers Retry on the chat's
    /// newest failed reply only (as the Mac: the tower refuses an older one as stale); without the flag none of these
    /// show, whatever the siblings say.
    func feedContext(openURL: @escaping (URL) -> Void, copy: @escaping (String) -> Void) -> ChatFeedContext {
        let composer = composer
        let conversation = conversation
        let branches = conversation.conversationID.map(client.branches) ?? false
        var actions = ChatPartActions(
            // A card's answer goes only when Send could: never queued behind a hold, never noted or put in the field
            // without an attempt.
            sendFixedText: { text in
                guard composer.hold == nil else { return }
                Task { await composer.sendFixed(text) }
            },
            openURL: openURL,
            copy: copy
        )
        actions.openArtifact = { [weak self] in self?.artifact = $0 }
        // Watchman's notes and goal reports are no replies (#3014): no Regenerate or Retry, and a trailing one never
        // hides Retry on the real newest reply. A reply stopped at the provider's quota is never regenerated
        // (provider-fallback.md: send a new message instead); it keeps its switcher.
        let notes = conversation.conversationID.flatMap(client.tuneFeed)?.notes ?? []
        actions.canRetry = { id in branches && Self.isNewestFailedReply(id, of: conversation, notes: notes) }
        if branches { actions.retry = { id in Task { await conversation.retry(id) } } }
        actions.offersContinue = false
        actions.showsSources = false
        var rows = ChatRowActions()
        rows.copy = copy
        rows.allowsEdit = branches
        rows.allowsRegenerate = branches
        // A clipped message (`text_cut`) is not edited: the edit would drop its hidden tail.
        rows.canEdit = { !$0.textCut }
        rows.canRegenerate = { !notes.contains($0.id) && $0.errorCode != Self.quotaExhausted }
        if branches {
            rows.edit = { [weak self] in self?.beginEdit($0) }
            rows.regenerate = { id in Task { await conversation.regenerate(id) } }
            rows.selectBranch = { id in Task { await conversation.selectBranch(id) } }
        }
        if client.watchman != nil { rows.quote = composer.addQuote }
        var context = ChatFeedContext(
            isTurnRunning: conversation.isTurnRunning, partActions: actions, rowActions: rows,
            runningTurnID: conversation.runningTurnID
        )
        context.provisional = conversation.provisional(of: composer)
        return context
    }

    static let quotaExhausted = "quota_exhausted"
    static let cancelEditLabel = "Cancel Edit"

    /// Retry is offered on the chat's newest reply alone, once no turn runs: the tower refuses an older one as stale.
    /// Watchman's notes are skipped (no replies); the reply failed, or stopped part-way (`partial`) with a code a retry
    /// can help, as on the Mac. A quota stop is never retried.
    static func isNewestFailedReply(_ id: Int64, of conversation: ChatConversationModel, notes: Set<Int64> = []) -> Bool {
        guard !conversation.isTurnRunning,
              let newest = conversation.messages.last(where: { !notes.contains($0.id) }) else { return false }
        guard newest.id == id, newest.role == "assistant", newest.errorCode != quotaExhausted else { return false }
        if newest.status == ChatMessageStatus.error { return true }
        return newest.status == ChatMessageStatus.partial && newest.errorCode != nil
            && ChatErrorText.isRetryable(newest.errorCode)
    }

    // MARK: - Editing (the Mac's `EmbeddedChatEngine` edit, copied)

    /// Starts editing an owner message: the unsent text and quotes in the field are set aside (once, as the Mac's
    /// `draftBeforeEdit`) and the message's words take the field. Never while a turn runs (the row hides Edit then).
    func beginEdit(_ message: ChatFeed.Message) {
        guard !conversation.isTurnRunning else { return }
        if composer.editing != message.id { adoptedEdit = nil }
        if composer.editing == nil {
            draftBeforeEdit = composer.draft
            quotesBeforeEdit = composer.quotes
            composer.quotes = []
        }
        composer.beginEditing(message)
        composer.editKeepsFiles = !message.attachments.isEmpty
    }

    /// Cancel Edit is off while the edit is on its way: its answer settles the field (`send`), and a restore before
    /// it would be cut by that settle.
    var canCancelEdit: Bool { !composer.isSending }

    /// Cancel Edit: the field gets back the text and quotes set aside, and the chat's kept draft no longer names the
    /// edit.
    func cancelEdit() {
        guard canCancelEdit, let editing = composer.editing else { return }
        composer.cancelEditing()
        composer.draft = draftBeforeEdit
        composer.quotes = quotesBeforeEdit
        clearEditStash()
        forgetKeptEdit(editing)
        keepDraft()
    }

    private func clearEditStash() {
        draftBeforeEdit = ""
        quotesBeforeEdit = []
        adoptedEdit = nil
    }

    /// The edit started (its send applied): what was set aside comes back after anything typed meanwhile, as on the Mac.
    /// After the sheet closed the kept draft is no longer this field's: it keeps its own follow-up (a sheet opened
    /// meanwhile may have typed it), and only a kept edit of this message gives way to the text it set aside.
    private func endEdit(_ editing: Int64) {
        let aside = draftBeforeEdit
        if !aside.isEmpty { composer.draft = composer.draft.isEmpty ? aside : "\(composer.draft)\n\(aside)" }
        composer.quotes += quotesBeforeEdit.filter { quote in !composer.quotes.contains { $0.id == quote.id } }
        clearEditStash()
        forgetKeptEdit(editing)
        if !composer.hasLeft { keepDraft() }
    }

    /// A recovered edit takes the composer (its text is already in the field): its target, whether it keeps its
    /// message's files, and what it set aside.
    private func takeEdit(_ kept: ChatDraft, aside: ChatDraftAside) {
        composer.editing = kept.editing
        composer.editKeepsFiles = false
        refreshEditKeepsFiles()
        draftBeforeEdit = aside.text
        quotesBeforeEdit = aside.quotes
        adoptedEdit = kept.editing
        keepEdit(notice: kept.notice, aside: aside)
    }

    /// An edit's message, once the record has it, says whether a blank edit keeps its files (a recovered edit can
    /// come back before the record does). The record, not the shown feed: the feed follows it a step later.
    private func refreshEditKeepsFiles() {
        guard let id = composer.editing else { return }
        let record = conversation.conversationID.flatMap(client.tuneFeed)?.feed.messages ?? []
        guard let message = record.first(where: { $0.id == id }) ?? conversation.messages.first(where: { $0.id == id })
        else { return }
        composer.editKeepsFiles = !message.attachments.isEmpty
    }

    /// The field's edit, kept as the chat's recovered edit: its words, quotes and target, with the follow-up kept apart
    /// (`ChatDraft.beforeEdit`). Never the chat's plain draft. The follow-up is the one the store holds now
    /// (`ChatDraft.setEditAside`): a sheet opened while this edit was on its way may have typed a newer one, and this
    /// session's snapshot from the edit's start is used only when the store holds none. `aside`, when given, is the
    /// follow-up this field just took from the kept draft (`takeEdit`), so it is already the newest.
    private func keepEdit(notice: String?, aside taken: ChatDraftAside? = nil) {
        guard let editing = composer.editing, let id = conversation.conversationID else { return }
        let snapshot = ChatDraftAside(text: draftBeforeEdit, quotes: quotesBeforeEdit)
        let text = composer.draft
        let quotes = composer.quotes
        center?.drafts.update(id) { draft in
            if let taken {
                draft.beforeEdit = taken.isEmpty ? nil : taken
            } else {
                draft.setEditAside(snapshot: snapshot)
            }
            draft.text = text
            draft.quotes = quotes
            draft.editing = editing
            draft.clientKey = nil
            if let notice { draft.notice = notice }
        }
    }

    /// The kept draft stops naming this edit (cancelled, or applied): it holds the follow-up the edit set aside again.
    /// A kept edit of another message is left alone.
    private func forgetKeptEdit(_ editing: Int64) {
        guard let id = conversation.conversationID else { return }
        center?.drafts.update(id) { draft in
            guard draft.editing == editing else { return }
            draft.text = draft.beforeEdit?.text ?? ""
            draft.quotes = draft.beforeEdit?.quotes ?? []
            draft.editing = nil
            draft.beforeEdit = nil
        }
    }

    /// This chat's field: a Watchman chat's placeholder names Watchman.
    var fieldConfig: ChatComposerFieldConfig {
        guard client.watchman != nil else { return Self.fieldConfig }
        var config = Self.fieldConfig
        config.placeholder = WatchmanPhoneText.placeholder
        return config
    }

    /// The composer's field: the placeholder, and Stop only on this phone's own turn (never a dead one).
    static let fieldConfig: ChatComposerFieldConfig = {
        var config = ChatComposerFieldConfig(placeholder: TuneText.placeholder)
        config.stopOnlyWhenActive = true
        config.chipsKey = "phone.tune"
        return config
    }()
}
