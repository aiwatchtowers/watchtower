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
        if typed.isEmpty {
            // Into an empty field the kept draft comes whole, with the key of a queued message that came back
            // unanswered: a Send of it repeats that key.
            composer.absorb(ChatComposerDraft(text: kept, quotes: keptDraft.quotes, clientKey: keptDraft.clientKey))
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
        guard id == conversation.conversationID, let kept = center?.drafts.draft(id).text else { return }
        if composer.inFlightKey == nil, composer.draft == followed, composer.draft != kept { composer.draft = kept }
        // The Watchman chat's quotes follow the same way: a refused send's quotes restored into the kept draft come
        // back to the field while the owner has not changed its quotes since.
        let keptQuotes = center?.drafts.draft(id).quotes ?? []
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
        Task { await composer.send() }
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
        guard let id = conversation.conversationID else { return }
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
        actions.canRetry = { id in branches && Self.isNewestFailedReply(id, of: conversation) }
        if branches { actions.retry = { id in Task { await conversation.retry(id) } } }
        actions.offersContinue = false
        actions.showsSources = false
        var rows = ChatRowActions()
        rows.copy = copy
        rows.allowsEdit = branches
        rows.allowsRegenerate = branches
        if branches {
            rows.edit = composer.beginEditing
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

    /// Retry is offered on the chat's newest reply alone, once no turn runs: the tower refuses an older one as stale.
    static func isNewestFailedReply(_ id: Int64, of conversation: ChatConversationModel) -> Bool {
        guard !conversation.isTurnRunning, let newest = conversation.messages.last else { return false }
        return newest.id == id && newest.role == "assistant" && newest.status == ChatMessageStatus.error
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
