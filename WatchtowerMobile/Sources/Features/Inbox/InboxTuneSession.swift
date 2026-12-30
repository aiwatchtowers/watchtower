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
    /// The Watchman goal chat's models, in its title (#3014 D-M5): offered only while the record carries `models`.
    let routing: ChatRoutingModel
    private(set) var content = InboxTuneContent.chat
    /// The artifact the viewer shows (a reply's artifact button).
    var artifact: ChatArtifactContent?
    @ObservationIgnored private(set) weak var center: ChatsCenter?
    @ObservationIgnored private(set) var visible = false
    /// The owner sees this chat: a returned text in its field needs no line on another screen.
    var isShown: Bool { visible && content == .chat }
    @ObservationIgnored private var starting = false
    /// The last `tune_start` was refused or failed: its reason is the composer's line, and Send starts it again.
    @ObservationIgnored private var startFailed = false
    /// The hub answers now, and which tower it is (`follow`): Send's hold reads them.
    @ObservationIgnored private(set) var online = false
    @ObservationIgnored private(set) var host = TowerHost.mac
    /// `syncWaiting`'s two notes: what waited when it last looked, and the started messages whose rows do not show yet.
    @ObservationIgnored var lastWaiting: [ChatTakenMessages.Waiting] = []
    var landing: [Landing] = []
    /// The kept follow-up (`ChatDraft.followUp`) the composer last saw: while the owner has not typed past it, a field
    /// out of Edit mode follows it (a relaunch's restore, an applied send's settle, a closed sheet's late remainder).
    @ObservationIgnored private var followed = ChatDraftAside()
    /// The recovered edit this field took from the kept draft (`takeEdit`), with the words and quotes it took: when the
    /// kept draft stops naming it (the session that sent it saw it applied), the field leaves Edit mode and what the
    /// owner added here meanwhile stays.
    @ObservationIgnored private var takenEdit: TakenEdit?

    private struct TakenEdit {
        let message: Int64
        let words: ChatDraftAside
    }

    init(center: ChatsCenter, folderID: Int64, client: TuneChatClient, conversation: ChatConversationModel) {
        self.center = center
        self.folderID = folderID
        self.client = client
        self.conversation = conversation
        let composer = ChatComposerModel(conversation: conversation)
        self.composer = composer
        routing = ChatRoutingModel(client: client) { composer }
        conversation.onConversationCreated = { [weak self] id in self?.adopted(id) }
        client.pendingPick = { [weak composer] in composer?.routing }
        client.pickSettled = { [weak self] carried in self?.pickSettled(carried) }
        // As the Chats tab's screens (`ChatsCenter.conversation`): a queued message on its way when the sheet closed
        // comes back unsent into the chat's open composer or its kept draft (with its key); a Send applied after the
        // sheet closed leaves only its key there (the coordinator settled the kept text). The closures outlive the
        // session while a send of the composer is on its way.
        composer.onLateReturn = { [weak center, weak conversation, weak composer] returned in
            guard let id = conversation?.conversationID else { return }
            center?.keepLateReturn(returned, conversation: id, from: composer, keepsEditApart: true)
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
            composer.hidesSentDraft = true
        }
    }

    /// A Watchman message on its way that this composer did not send itself (the chat opened again, or built again)
    /// is hidden from the field too (the kept draft starts with it, or after a relaunch the coordinator alone has it),
    /// and the feed shows it as a bubble.
    private func syncSentPart() {
        guard composer.inFlightKey == nil else { return }
        composer.hideSent(composer.editing == nil ? keptPartOnItsWay : nil)
        guard composer.hidesSentDraft, let center, let id = conversation.conversationID else { return }
        syncSentBubble(center, conversation: id)
    }

    /// The message on its way at the start of the kept draft (nil in the Inbox Tune sheet, whose field shows it).
    private var keptPartOnItsWay: ChatSentPart? {
        guard composer.hidesSentDraft, let id = conversation.conversationID, let center,
              let turn = center.sending.pending[id], !turn.isApplied, let key = turn.clientKey else { return nil }
        let kept = center.drafts.draft(id).followUp
        guard let held = kept.held, held.key == key, let offset = held.endOffset,
              offset + held.text.count == kept.text.count else { return nil }
        return ChatSentPart(key: key, text: held.text, quoteIDs: Set(held.quoteIDs))
    }

    /// The bubble of that message in this composer's feed, until the feed has it (applied) or its text is back in the
    /// field (every other end). One message the chat has on its way, one bubble: the composer that sent it draws its own.
    private func syncSentBubble(_ center: ChatsCenter, conversation id: Int64) {
        let turn = center.sending.pending[id]
        if let key = composer.followedKey, turn?.clientKey != key {
            let message = center.sending.appliedKeys[key]
            composer.endFollowedSend(message.map {
                .applied(.turn(ChatTurnStarted(userMessageID: $0, assistantMessageID: 0, turnID: "")))
            })
        }
        guard let turn, let key = turn.clientKey, turn.mode == .send, !turn.isApplied, !turn.text.isEmpty else { return }
        composer.followSend(ChatProvisionalTurn(clientKey: key, text: turn.text, ownerMessageFloor: turn.ownerMessageFloor))
    }

    /// The files staged in the chat's draft as the composer shows them: the files of a Watchman message on its way are
    /// hidden with its text (its bubble stands for them) and are back with it on a refusal. Files sent with no text
    /// have no bubble: they stay in the tray (`waitingFiles`).
    var shownFiles: [ComposerAttachment] {
        let (kept, sent, hasText) = filesOnTheirWay
        return hasText ? kept.filter { !sent.contains($0.id) } : kept
    }

    /// The ids of the pills that went with no text: they show, but cannot be removed until the message is applied (they
    /// go) or refused.
    var waitingFiles: Set<String> {
        let files = filesOnTheirWay
        return files.hasText ? [] : files.sent
    }

    /// The draft's pills, the ids of those a Watchman message on its way carries, and whether it has text. A relaunch
    /// gives a pill a fresh id: its path names it then (`ChatDraftStore.removeDelivered`).
    private var filesOnTheirWay: (kept: [ComposerAttachment], sent: Set<String>, hasText: Bool) {
        guard let id = conversation.conversationID, let center else { return ([], [], false) }
        let kept = center.drafts.draft(id).attachments
        guard composer.hidesSentDraft, let turn = center.sending.pending[id], turn.mode == .send, !turn.isApplied else {
            return (kept, [], false)
        }
        let sent = kept.filter { pill in turn.files.contains { $0.id == pill.id || $0.path == pill.file.path } }
        return (kept, Set(sent.map(\.id)), !turn.text.isEmpty)
    }

    /// The hidden message as the kept draft carries it, with what was typed behind it: its applied echo takes exactly
    /// it out, also when no composer of the chat is on screen then.
    private var carriedPart: ChatDraftAside.Carried? {
        guard composer.keptDraft.clientKey == nil, let part = composer.hiddenPart else { return nil }
        return ChatDraftAside.Carried(
            key: part.key, text: part.text, quoteIDs: part.quoteIDs.sorted { $0.uuidString < $1.uuidString },
            endOffset: composer.draft.count - part.text.count
        )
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
            var aside = keptDraft.beforeEdit ?? ChatDraftAside()
            let held = composer.quotes
            if !typed.isEmpty || !held.isEmpty {
                // The follow-up's own files and the keyed message it holds stay with it (#3014).
                aside = ChatDraftAside(
                    text: [aside.text, typed].filter { !$0.isEmpty }.joined(separator: "\n\n"),
                    quotes: aside.quotes + held.filter { quote in !aside.quotes.contains { $0.id == quote.id } },
                    attachments: aside.attachments,
                    carried: aside.held?.behind(typed, of: aside.text, separator: "\n\n")
                )
            }
            composer.draft = kept
            composer.quotes = keptDraft.quotes
            takeEdit(keptDraft, aside: aside)
        } else if typed.isEmpty {
            // Into an empty field the kept draft comes whole, with the key of a queued message that came back
            // unanswered: a Send of it repeats that key.
            composer.absorb(ChatComposerDraft(text: kept, quotes: keptDraft.quotes, clientKey: keptDraft.clientKey))
            composer.editing = nil
        } else {
            if keptPartOnItsWay != nil {
                // Behind a message on its way it goes as text typed during a send does, so the message stays hidden;
                // the same words again are the reader's next message, not the one on its way.
                composer.draft = kept + "\n" + composer.draft
            } else if !kept.isEmpty, kept != composer.draft {
                composer.draft = kept + "\n\n" + composer.draft
            }
            let added = keptDraft.quotes.filter { quote in !composer.quotes.contains { $0.id == quote.id } }
            composer.quotes = added + composer.quotes
        }
        syncSentPart()
        keepDraft()
        followed = keptFollowUp
        registerComposer()
        updateHold()
        syncRouting()
        center?.taken.step()
    }

    /// The model choices from the record's `models`.
    func syncRouting() {
        routing.catalog = conversation.conversationID.flatMap(client.routingCatalog)
    }

    /// The hub confirmed the turn that carried `carried`: it stored the pick, so the composer lets it go and the pill
    /// shows the record. A later Mac pick is never overridden by this phone's old one, and a newer pick made here
    /// since stays. A refused turn never gets here: its pick stays carried and goes with the next one.
    private func pickSettled(_ carried: ChatRouting) {
        if composer.routing == carried { composer.routing = nil }
    }

    /// The chat's kept follow-up now.
    private var keptFollowUp: ChatDraftAside {
        conversation.conversationID.flatMap { center?.drafts.draft($0).followUp } ?? ChatDraftAside()
    }

    /// A conversation's kept draft changed (`ChatDraftStore.onChange`). Not while this composer's own send is on its
    /// way: it settles its own field when the send is applied, and the coordinator's settle of the kept draft (no
    /// composer on screen) is the same removal, so following it too would cut the field twice.
    /// - A kept edit this session has not let go (`ChatDraft.editOwner`) takes the field on screen when it is out of
    ///   Edit mode (a closed sheet's session takes none: it catches up when shown again).
    /// - The recovered edit this field took ended elsewhere by its target (applied by the session that sent it,
    ///   `ChatDraft.settledEdits`): the field leaves Edit mode and keeps what the owner added to it, ahead of the
    ///   follow-up. One only replaced by another message's kept edit is not ended: the field stays on it, and the
    ///   store keeps its stored words ahead of the follow-up (`ChatDraft.makeRoomForEdit`).
    /// - Otherwise a field out of Edit mode follows the kept follow-up while it still shows what it last took, so a
    ///   restore merges in and an applied send leaves, and what the owner typed since stays.
    func draftChanged(_ id: Int64) {
        guard id == conversation.conversationID, let keptDraft = center?.drafts.draft(id) else { return }
        if composer.inFlightKey == nil {
            if visible, keptDraft.editing != nil, composer.editing == nil, keptDraft.editOwner != self.id {
                // An edit given back while the chat is open (a refusal, a relaunch's) returns with its target; the
                // field's text and quotes are set aside, never merged into it (the kept aside is that same text).
                let aside = keptDraft.beforeEdit ?? field
                setField(ChatDraftAside(text: keptDraft.text, quotes: keptDraft.quotes))
                takeEdit(keptDraft, aside: aside)
            } else if let taken = takenEdit, composer.editing == taken.message, keptDraft.editing != taken.message,
                      keptDraft.settledEdits.contains(taken.message) {
                leaveTakenEdit(taken)
            } else if composer.editing == nil {
                let kept = keptDraft.followUp
                // The message on its way left the kept draft (applied): it leaves this composer too, and what is in
                // the field stays exactly.
                if let part = composer.hiddenPart, kept.held?.key != part.key { composer.dropHiddenPart() }
                if composer.draft == followed.text, composer.draft != kept.text { composer.draft = kept.text }
                if composer.quotes == followed.quotes, composer.quotes != kept.quotes { composer.quotes = kept.quotes }
            }
        }
        followed = keptFollowUp
        updateHold()
    }

    /// The center's snapshot moved: the record, and Send's hold (a send recovered after a relaunch, or settled).
    func snapshotChanged() {
        client.snapshotChanged()
        syncRouting()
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
        guard let editing = composer.editing else {
            let (composer, conversation) = (composer, conversation)
            Task { [weak self, weak center] in
                let applied = await composer.send()
                // The composer let its send go: a message the Mac took is the waiting list's now, and a text on its
                // way back may go into the field.
                defer {
                    self?.syncWaiting()
                    center?.taken.step()
                }
                // Refused after the Watchman chat closed: the kept draft has the text, and the reason with it, for the
                // chat opened again.
                guard !applied, composer.hidesSentDraft, composer.hasLeft,
                      let notice = composer.notice, let id = conversation.conversationID else { return }
                center?.drafts.setNotice(notice, conversation: id)
            }
            return
        }
        Task { [weak self] in
            guard let self else { return }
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
        syncSentPart()
        syncWaiting()
        let hold = currentHold
        if composer.hold != hold { composer.hold = hold }
    }

    /// Why the last send came back after a relaunch; cleared by the next edit. A kept edit's refusal is not shown by
    /// the session that let that edit go while its field is off it (the edit is no longer on screen here).
    var notice: String? {
        guard let id = conversation.conversationID, let draft = center?.drafts.draft(id) else { return nil }
        if let kept = draft.editing, draft.editOwner == self.id, composer.editing != kept { return nil }
        // The composer that heard the refusal itself shows it already (its chat closed meanwhile and is open again).
        if composer.hidesSentDraft, draft.notice == composer.notice { return nil }
        return draft.notice
    }

    /// The composer's text and quotes, kept with the chat with the key of an unanswered send it is exactly (the next
    /// edit clears a relaunch's notice). Only the Watchman chat quotes; the Inbox Tune sheet's quotes stay empty.
    func keepDraft() {
        // The field holds an edit's text then, never the chat's draft: the kept draft keeps the follow-up (written
        // when the edit began), and Cancel Edit or the edit's start brings it back from there.
        guard composer.editing == nil, let id = conversation.conversationID, let center else { return }
        if center.drafts.draft(id).editing != nil {
            // A kept edit this field let go (or one given back while this field's send is on its way): the field is
            // its follow-up, with the key of an unanswered message it is exactly, and the edit's words stay.
            // The follow-up's own files (kept apart from the edit's tray) and the keyed message it holds stay (#3014).
            let key = composer.keptDraft.clientKey
            center.drafts.update(id) { draft in
                let kept = draft.followUp
                // The message it carries keeps its place only while the text is the same (`Carried.kept`).
                let carried = key == nil ? carriedPart ?? kept.carried?.kept(from: kept.text, as: composer.draft) : nil
                draft.followUp = ChatDraftAside(text: composer.draft, quotes: composer.quotes,
                                                attachments: kept.attachments, clientKey: key, carried: carried)
            }
        } else {
            center.keepDraft(id, text: composer.draft, quotes: composer.quotes, clientKey: composer.keptDraft.clientKey,
                             carried: carriedPart)
        }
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
            if let id = conversation.conversationID { draftChanged(id) }
            center?.taken.step()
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
        // Nor while this field's send is on its way: `beginEdit` refuses then, so the row offers no Edit to ignore.
        rows.canEdit = { [composer] in !$0.textCut && !composer.isSending }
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
        addWaiting(to: &context)
        var follow = ChatFeedFollow(conversationID: conversation.conversationID)
        follow.anchorsBottom = true
        context.follow = follow
        // The record's window holds the newest messages; the older ones (and a fork above them) are read on the Mac.
        // `conversation.hasEarlier` reads the record's `more`, but this context keeps `hasEarlier` false: the phone
        // pages no Tune record, so a Load button here could only fail.
        if conversation.feed?.hasMore == true { context.earlierLine = TuneText.earlierOnTower }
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

    /// Starts editing an owner message: the unsent text and quotes in the field stay the chat's kept follow-up (the
    /// Mac's `draftBeforeEdit`, kept in the store so every session of the chat shares one) and the message's words take
    /// the field. Never while a turn runs (the row hides Edit then).
    func beginEdit(_ message: ChatFeed.Message) {
        // Nor while a send of this field is on its way: its answer settles the field (`send`), and an edit started
        // under it would be cut by that settle, as Cancel Edit would (`canCancelEdit`).
        guard !conversation.isTurnRunning, !composer.isSending else { return }
        if composer.editing != message.id { takenEdit = nil }
        if composer.editing == nil {
            keepDraft()
            composer.quotes = []
        }
        composer.beginEditing(message)
        composer.editKeepsFiles = !message.attachments.isEmpty
    }

    /// Cancel Edit is off while the edit is on its way: its answer settles the field (`send`), and a restore before
    /// it would be cut by that settle.
    var canCancelEdit: Bool { !composer.isSending }

    /// Cancel Edit: the kept draft stops naming this edit (only this one: a kept edit of another message stays), and
    /// the field gets back the follow-up.
    func cancelEdit() {
        guard canCancelEdit, let editing = composer.editing else { return }
        takenEdit = nil
        composer.cancelEditing()
        settle(editing, ahead: ChatDraftAside())
    }

    /// The edit started (its send applied): what was typed after Send (the composer's remainder, and quotes added
    /// meanwhile) goes ahead of the follow-up, as on the Mac. Whether or not the sheet is still open, the follow-up is
    /// the kept one now, so a newer one typed in a sheet opened meanwhile is never written over.
    private func endEdit(_ editing: Int64) {
        takenEdit = nil
        settle(editing, ahead: field)
    }

    /// The recovered edit this field took was applied by the session that sent it: Edit mode ends, so the next Send is
    /// a new turn, never an edit of a message already replaced. What the owner added to that edit here is kept ahead
    /// of the follow-up (CHAT-01): the words past the ones taken (all of them when rewritten), and the new quotes.
    private func leaveTakenEdit(_ taken: TakenEdit) {
        let words = composer.draft
        let added = ChatDraftAside(
            text: words.hasPrefix(taken.words.text)
                ? String(words.dropFirst(taken.words.text.count)).trimmingCharacters(in: .whitespacesAndNewlines)
                : words,
            quotes: composer.quotes.filter { quote in !taken.words.quotes.contains { $0.id == quote.id } }
        )
        takenEdit = nil
        composer.cancelEditing()
        settle(taken.message, ahead: added)
    }

    /// One write for every end of an edit: the kept edit of `message` (only that one) gives way to its follow-up,
    /// `added` goes ahead of it, and the field (out of Edit mode) takes the result.
    private func settle(_ message: Int64, ahead added: ChatDraftAside) {
        guard let id = conversation.conversationID, let drafts = center?.drafts else {
            setField(added)
            return
        }
        drafts.update(id) { draft in
            draft.settleEdit(message)
            draft.putAhead(added)
        }
        // The write may have given this field another message's kept edit (`draftChanged` takes one given back while
        // the chat is open): its words and its target stay together, and the follow-up is set aside with it.
        guard composer.editing == nil else { return }
        setField(drafts.draft(id).followUp)
        followed = field
    }

    private var field: ChatDraftAside { ChatDraftAside(text: composer.draft, quotes: composer.quotes) }

    private func setField(_ aside: ChatDraftAside) {
        guard let key = aside.clientKey else {
            composer.draft = aside.text
            composer.quotes = aside.quotes
            return
        }
        // A follow-up that is exactly a message the engine may have taken: the next Send repeats its key.
        composer.draft = ""
        composer.quotes = []
        composer.absorb(ChatComposerDraft(text: aside.text, quotes: aside.quotes, clientKey: key))
    }

    /// A recovered edit takes the composer (its text is already in the field): its target, whether it keeps its
    /// message's files, and what it set aside. The kept edit is this session's now (`ChatDraft.editOwner`).
    private func takeEdit(_ kept: ChatDraft, aside: ChatDraftAside) {
        guard let message = kept.editing else { return }
        composer.editing = message
        composer.editKeepsFiles = false
        refreshEditKeepsFiles()
        takenEdit = TakenEdit(message: message, words: field)
        keepEdit(notice: kept.notice, aside: aside, owner: id)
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
    /// (`ChatDraft.beforeEdit`, the one the store holds now: `ChatDraft.setEditAside`). Never the chat's plain draft.
    /// `aside`, when given, is the follow-up this field just took from the kept draft (`takeEdit`). `owner` is the
    /// session that holds the edit in its field; a keep of the same edit by another writer leaves it as it was.
    private func keepEdit(notice: String?, aside taken: ChatDraftAside? = nil, owner: UUID? = nil) {
        guard let editing = composer.editing, let id = conversation.conversationID else { return }
        let text = composer.draft
        let quotes = composer.quotes
        center?.drafts.update(id) { draft in
            draft.makeRoomForEdit(editing)
            if let taken {
                draft.beforeEdit = taken.isEmpty ? nil : taken
            } else {
                draft.setEditAside()
            }
            draft.editOwner = owner ?? (draft.editing == editing ? draft.editOwner : nil)
            draft.text = text
            draft.quotes = quotes
            draft.editing = editing
            draft.clientKey = nil
            draft.carried = nil
            if let notice { draft.notice = notice }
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
