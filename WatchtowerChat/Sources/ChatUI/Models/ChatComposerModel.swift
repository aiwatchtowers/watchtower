import ChatWire
import Foundation
import Observation
import WatchtowerChatText

/// A file attached to the draft (stored by the engine, sent with the next message by id).
public struct ChatComposerAttachment: Equatable, Identifiable, Sendable {
    public let id: Int64
    public let name: String
    /// The file's type and size as attached ("" and 0 when unknown).
    public let mime: String
    public let size: Int64

    public init(id: Int64, name: String, mime: String = "", size: Int64 = 0) {
        self.id = id
        self.name = name
        self.mime = mime
        self.size = size
    }
}

/// A message the owner sent while the assistant answered: it waits in the composer (memory only) and goes as the next
/// turn once the running one ends with a complete reply.
public struct ChatQueuedMessage: Identifiable, Equatable {
    public let id = UUID()
    /// What the queued row shows: the text it sends, else its files' names.
    public let preview: String
    /// It is on its way to the engine: it leaves the queue once its echo is applied, and cannot be removed meanwhile.
    public internal(set) var isSending = false
    let content: ChatComposerModel.SentContent
    let attachments: [ChatComposerAttachment]
    let text: String
    let routing: ChatRouting?
    let screenContext: String?
    /// The key its first send used, or the unanswered send's key it repeats: a send the engine may have taken goes
    /// again under it, so it is answered with the first turn, never a second.
    var clientKey: String?
    /// The shell's staged files it took when it was queued (the phone); nil without hooks.
    let shellFiles: ChatShellFiles?

    /// Its line in `QueuedMessagesView`.
    public var row: QueuedMessagesView.Row { .init(id: id, preview: preview, isSending: isSending) }

    /// The message as the field held it, with the key it may have been taken under.
    var draft: ChatComposerDraft {
        ChatComposerDraft(text: content.draft, quotes: content.quotes, attachments: attachments,
                          mentions: content.mentions, skill: content.skill, hasShellFiles: shellFiles != nil,
                          frozenFileCount: shellFiles?.names.count ?? 0, frozenFileKeys: shellFiles.map { [$0.key] } ?? [],
                          clientKey: clientKey)
    }
}

/// The part of the draft that is on its way, which the field does not show (`ChatComposerModel.hidesSentDraft`).
public struct ChatSentPart: Equatable, Sendable {
    public let key: String
    /// The draft exactly as it went.
    public let text: String
    public let quoteIDs: Set<UUID>

    public init(key: String, text: String, quoteIDs: Set<UUID> = []) {
        self.key = key
        self.text = text
        self.quoteIDs = quoteIDs
    }
}

/// The composer (unified chat spec §6.1, CHAT-01): the draft stays in the field until the engine's echo is `applied`;
/// a refused send (`busy` from a turn another device started, or any other refusal) leaves it there with the reason,
/// and while the chat is unreachable or the conversation is gone Send is off and the draft is kept. While a turn runs
/// (whoever started it) Send queues the message (`queued`): the first goes when the turn ends with a complete reply,
/// one per turn, in order; a Stop, a failed turn, a refusal, the chat out of reach or gone, or the screen going away
/// puts every queued message back in the field, never sent unasked and never lost.
@MainActor
@Observable
public final class ChatComposerModel {
    public static let newPlaceholder = "Message"
    public static let followUpPlaceholder = "Ask a follow-up"
    public static let quotePlaceholder = "Ask about the quote"
    public static let editingLine = "Editing your message"
    public static let overLimitLine = "A message holds up to 32 000 characters."
    public static let sendLabel = "Send"
    public static let stopLabel = "Stop"
    public static let retryLabel = "Retry"
    /// A file whose `attach` got no answer (the chat could not be reached); the message itself may still go.
    public static let attachUnreachableLine = ChatAttachmentTray.attachUnreachableLine
    /// The caption over the queued messages.
    public static let queuedCaption = "Queued · sends when the answer ends"
    /// The caption while the chat cannot be reached: the queue waits for it.
    public static let queuedOfflineCaption = "Queued · sends when Watchtower is back"
    public static let queuedSendingCaption = "Sending…"
    public static let editQueuedLabel = "Edit"
    public static let removeQueuedLabel = "Remove"
    /// A queued message whose files are all it carries.
    public static let queuedFilesPreview = "Attached files"
    /// The turn did not end with a complete reply (or the chat went away): the queued messages are back in the field.
    public static let queueReturnedLine = "The answer didn't finish, so your queued messages are back in the field."
    /// The chat was deleted elsewhere: the queued messages are back in the field.
    public static let queueGoneLine = "This chat was deleted, so your queued messages are back in the field."

    public let conversation: ChatConversationModel
    public var draft = "" {
        // A draft changed away from an unanswered send is a new message: typing the same words again later is a new
        // send too, never the old turn (final review M1). Text typed beside a part the field hides changes nothing of
        // what went: the send keeps its key.
        didSet { if hiddenPart == nil, let sent = unanswered?.content.draft, draft != sent { unanswered = nil } }
    }
    public var quotes: [ChatQuoteDraft] = []
    /// The field shows the draft without the part on its way (the iPhone's Watchman chat): it empties at once with a
    /// Send, while the model keeps the whole text until the echo is applied (CHAT-01).
    public var hidesSentDraft = false
    private var sentPart: ChatSentPart?
    /// The part of the draft the field leaves out now: it stands at the draft's start, alone or with the reader's text
    /// on the next line. A draft that no longer starts with it, or an edit, shows whole.
    public var hiddenPart: ChatSentPart? {
        guard let part = sentPart, editing == nil, !part.text.isEmpty,
              draft == part.text || draft.hasPrefix(part.text + "\n") else { return nil }
        return part
    }
    /// The quotes the composer shows: without the ones on their way.
    public var shownQuotes: [ChatQuoteDraft] {
        guard let part = sentPart, editing == nil else { return quotes }
        return quotes.filter { !part.quoteIDs.contains($0.id) }
    }
    /// Hides the part of a send this composer did not make itself (its chat was closed and opened again while the send
    /// was on its way), or, with nil, shows the draft whole. A send of this composer's own settles its part itself.
    public func hideSent(_ part: ChatSentPart?) {
        guard inFlightKey == nil, sentPart != part else { return }
        sentPart = part
    }
    /// The hidden part was applied (a send this composer did not make): it leaves the draft, what was typed stays as it is.
    public func dropHiddenPart() {
        guard inFlightKey == nil, let part = hiddenPart else { return }
        let rest = typedDraft
        sentPart = nil
        draft = rest
        quotes.removeAll { part.quoteIDs.contains($0.id) }
    }
    /// The draft as the text field binds it, without the part on its way: a change through here is the reader's typing,
    /// written behind that part, so the part itself never changes under its send.
    public var typedDraft: String {
        get {
            guard let part = hiddenPart else { return draft }
            return String(draft.dropFirst((part.text + "\n").count))
        }
        set {
            if newValue != typedDraft { edits += 1 }
            guard let part = hiddenPart else {
                draft = newValue
                return
            }
            draft = newValue.isEmpty ? part.text : part.text + "\n" + newValue
        }
    }
    /// How many times the reader changed the text by hand (`ChatReaderSignals.edits`). A restored draft, a chat switch
    /// and the queue coming back set `draft` itself and do not count.
    public private(set) var edits = 0
    /// The draft's files: the shared tray holds them (attach, remove, refusal lines).
    public let tray: ChatAttachmentTray
    public private(set) var attachments: [ChatComposerAttachment] {
        get { tray.attachments }
        set { tray.attachments = newValue }
    }
    /// The `@` and `/` picker: its rows, and the mentions and skill picked for the draft.
    public let picker: ComposerPickerModel
    /// The `@` mentions picked into the draft; only those still in the text go with the message.
    public var mentions: [ChatCompose.Mention] {
        get { picker.mentions }
        set { picker.mentions = newValue }
    }
    /// The `/` skill picked for the next message.
    public var skill: String? {
        get { picker.skill }
        set { picker.skill = newValue }
    }
    /// The conversation's pick (`ChatConversationModel.routing`): Regenerate, Retry and Continue carry it too.
    public var routing: ChatRouting? {
        get { conversation.routing }
        set { conversation.routing = newValue }
    }
    /// The project of a new conversation.
    public var projectID: Int64?
    /// Editing this owner message instead of sending a new one.
    public var editing: Int64?
    /// The message being edited has files of its own, which the edit keeps: a blank edit is a message (the Mac's
    /// `editKeepsFiles`). Set by the shell that starts the edit; an applied send or a cancel clears it.
    public var editKeepsFiles = false
    public private(set) var isSending = false
    /// The projects a new chat may be started in; set by a shell that offers them (the phone).
    public var newChatChoices: ChatNewChatChoices?
    /// Why the shell holds sending (for example a send that waits for the hub after a relaunch): Send is off and the
    /// line says so. Nil lets the composer send.
    public var hold: String? {
        // A queued message held back by the shell goes once the hold clears.
        didSet { if hold == nil, oldValue != nil { checkQueue() } }
    }
    /// The shell holds files of its own that go with the next send (the phone's staged pills, uploaded by its client):
    /// a saved chat may then send them with no text, as it may its own `attachments`.
    public var hasShellAttachments = false
    /// Files alone never make a message here: Send needs text (the Watchman chat, whose hub refuses a blank turn).
    /// false: a saved chat may send its files with no text.
    public var filesNeedText = false
    /// The shell's staged files go with a queued message through these (the phone); nil: the shell has none.
    public var shellFileHooks: ChatShellFileHooks?
    public private(set) var notice: String?
    /// Files being attached (their names) and attachments being removed: the chips show it.
    public var importing: [String] { tray.importing }
    public var removing: Set<Int64> { tray.removing }
    /// A send waits for the files attached just before it.
    public var isWaitingForAttachments: Bool { tray.isWaitingForAttachments }
    /// The last send the engine never answered, and what it carried: Send again with the same content reuses its
    /// `client_key`, so the engine answers the first turn instead of starting a second (final review M1).
    @ObservationIgnored private var unanswered: (key: String, content: SentContent)?
    /// The client key of this composer's own send (a Send or a queued message's) while its echo is awaited (a fixed
    /// answer has none): the shell knows the composer that sent a turn is still on screen to settle its own field.
    @ObservationIgnored public private(set) var inFlightKey: String?
    /// This composer's own Send while its message is not in the feed: the feed draws it as a provisional owner bubble
    /// (`ChatConversationModel.feedContext`). Set as the send goes, given the echo's message id once applied, and
    /// cleared once the feed has that message or the send fails (the text is still in the field, CHAT-01).
    public private(set) var provisional: ChatProvisionalTurn?
    /// The client's draw delay has passed since the provisional send went (`ChatClient.provisionalDrawDelay`): the
    /// feed draws its bubble only then.
    public private(set) var provisionalIsDue = false
    /// The client key of the send on its way that another composer made and this one draws (`followSend`).
    @ObservationIgnored public private(set) var followedKey: String?
    /// The send on its way whose message the feed already has (its bubble went, its echo has not come yet): the
    /// strip keeps its queued head hidden until the echo settles it.
    private var landedKey: String?
    /// The newest owner message an echo of this composer named: the next bubble's floor, even once its own bubble
    /// is gone (a send of files alone) and before its row is in the feed.
    @ObservationIgnored private var lastAckedUserMessageID: Int64?
    /// The creation in flight — a `chat_new` (the first-keystroke prewarm, an attach, a send) or a send that creates
    /// its chat with its turn (conversation 0): the others await it, so they never make two chats or send into a chat
    /// other than the one adopted.
    @ObservationIgnored private var creating: Task<Int64?, Never>? {
        didSet {
            guard creating == nil, let projects = projectsWhileCreating else { return }
            projectsWhileCreating = nil
            // A chat that was made keeps the project it was made with.
            if conversation.conversationID == nil {
                offerProjects(projects)
            } else if newChatChoices == nil {
                newChatChoices = ChatNewChatChoices(projects: projects)
            }
        }
    }
    /// The newest list's projects that came while the chat was being made.
    @ObservationIgnored private var projectsWhileCreating: [ChatList.Project]?
    /// Why the last creation made no chat: an attach that awaited it names its file with this reason.
    @ObservationIgnored private var creationFailure: String?
    /// The messages sent while a turn ran, oldest first.
    public private(set) var queued: [ChatQueuedMessage] = []
    /// The queue as the strip shows it: the head on its way leaves the strip once its provisional bubble shows in
    /// the feed, and stays out once the feed has its message (never both at once); it stays in `queued` until its
    /// echo settles it.
    public var visibleQueued: [ChatQueuedMessage] {
        guard let key = inFlightKey else { return queued }
        let bubbleShows = provisionalIsDue && provisional?.clientKey == key
        guard bubbleShows || landedKey == key else { return queued }
        return queued.filter { !$0.isSending }
    }
    /// The reply the queue's head waits for: the turn running when the queue formed, then each queued turn's own.
    @ObservationIgnored private var awaited: ReplyWait?
    /// The reply of the newest turn this composer started. The echo comes before the feed shows the turn (the engine
    /// tells a feed at most every 150 ms): until `seen` the chat looks quiet while it answers.
    private var ownStart: ReplyWait?
    /// The queue formed (`ask`) before it was known which reply it waits for: a send was on its way, or the chat's feed
    /// was not read yet.
    @ObservationIgnored private var formsEarly = false
    /// The newest reply seen while a lease was up: a `partial` reply at or before it was seen running.
    @ObservationIgnored private var leasedReply: Int64?
    /// Counts the owner's Stops: a queued send that waited for its files across one stays in the field.
    @ObservationIgnored private var stops = 0
    /// The shell left this chat (`leave()`): the field is its kept draft, and nothing more is queued or sent.
    @ObservationIgnored public private(set) var hasLeft = false
    /// A queued send on its way when the shell left the chat came back unsent (refused, unanswered, the screen
    /// stopped): the shell keeps it as that chat's draft. The left composer's field gets it too.
    @ObservationIgnored public var onLateReturn: ((ChatComposerDraft) -> Void)?
    /// A Send applied after the shell left the chat (the field, and so the kept draft, still held it): what it sent,
    /// with its key, so the shell takes exactly that out of the kept draft.
    @ObservationIgnored public var onLateApplied: ((ChatComposerDraft) -> Void)?
    /// A turn of this composer started, its Send's, a queued message's, a card answer's or the comments': the client key
    /// it went under. The shell knows by it which message in the feed is the question it asked (`ask`).
    @ObservationIgnored public var onTurnStarted: ((String, ChatTurnStarted) -> Void)?

    /// A reply the queue waits on: by id when known (the running reply, a queued turn's echo), else the newest reply
    /// after `after` (a turn whose reply row is not in the feed yet).
    private struct ReplyWait {
        let replyID: Int64?
        let after: Int64
        /// `replyID` is the reply of this composer's own queued turn, named by its applied echo: it started, so a
        /// `partial` end of it is a stop even when its lease was never seen (started and stopped in one feed batch).
        var own = false
        /// The reply was in the feed once: gone again with no turn running (another branch selected, the turn
        /// deleted), it will not end here.
        var seen = false

        /// The reply that decides: the newest one at or after the awaited reply, so a turn another device ran
        /// after it (or a page that dropped it) is judged by its own end.
        func reply(in messages: [ChatFeed.Message]) -> ChatFeed.Message? {
            if let replyID { return messages.last { $0.role == "assistant" && $0.id >= replyID } }
            return messages.last { $0.role == "assistant" && $0.id > after }
        }
    }

    /// What a send carries, to tell a resend of the same message from a new one.
    struct SentContent: Equatable {
        let draft: String
        let quotes: [ChatQuoteDraft]
        let attachmentIDs: [Int64]
        let mentions: [ChatCompose.Mention]
        let skill: String?
        let editing: Int64?
    }

    public init(conversation: ChatConversationModel) {
        self.conversation = conversation
        let client = conversation.client
        picker = ComposerPickerModel(
            searchEntities: { query in await Self.search(entities: query, client: client) },
            skills: { await Self.skills(client: client) }
        )
        tray = ChatAttachmentTray(client: client, currentConversation: { conversation.conversationID },
                                  ensureConversation: { nil }, creationFailure: { nil })
        conversation.onQueueSignal = { [weak self] signal in self?.queueSignal(signal) }
        tray.ensureConversation = { [weak self] in await self?.ensureConversation() }
        tray.creationFailure = { [weak self] in self?.creationFailure }
        tray.onNotice = { [weak self] line in self?.notice = line }
    }

    private var client: any ChatClient { conversation.client }

    /// The text the next message carries: the typed text, or the quotes with it. A part on its way is not in it.
    public var sendText: String? {
        let typed = typedDraft.trimmingCharacters(in: .whitespacesAndNewlines)
        let quotes = shownQuotes
        guard quotes.isEmpty else { return ChatQuoteReply.compose(quotes: quotes, typed: typed) }
        return typed.isEmpty ? nil : typed
    }

    public var canSend: Bool {
        guard conversation.reachability == .connected, !conversation.isGone, !isSending, !isWaitingForAttachments,
              hold == nil, fits else { return false }
        if conversation.isTurnRunning, !queuesSend, editing != nil || !hostTakesTurns { return false }
        let files = !attachments.isEmpty || !importing.isEmpty || hasShellAttachments
        return sendText != nil || (files && !filesNeedText && conversation.conversationID != nil)
            || (editing != nil && editKeepsFiles)
    }

    /// The caption over the queued messages: they wait for the answer's end, or for the chat to be reachable.
    public var queueCaption: String {
        conversation.reachability == .connected ? Self.queuedCaption : Self.queuedOfflineCaption
    }

    /// Send now queues the message behind the running turn, or behind messages already queued (so it never jumps
    /// them): a saved chat, not an edit (an edit waits for the turn, as before). A host that takes messages while a
    /// turn runs keeps them itself, so nothing new is queued for it.
    public var queuesSend: Bool {
        ((conversation.isTurnRunning && !hostTakesTurns) || !queued.isEmpty) && editing == nil
            && conversation.conversationID != nil && !hasLeft
    }

    private var hostTakesTurns: Bool {
        conversation.conversationID.map(client.takesTurnsWhileRunning) ?? false
    }

    /// The text is within the hub's cap (32 000 Unicode scalars, `ChatLimits`).
    public var fits: Bool { sendText.map(ChatLimits.textFits) ?? true }

    public var placeholder: String {
        if !shownQuotes.isEmpty { return Self.quotePlaceholder }
        return conversation.conversationID == nil ? Self.newPlaceholder : Self.followUpPlaceholder
    }

    /// The state line above the field: unreachable, stopped, gone.
    public var stateLine: ChatStateLine.Content? { conversation.stateLine }

    /// The Mac's status line over the field (`ChatComposerStatus.error`): why Send is off over the length cap, else
    /// the composer's or the conversation's notice (a refusal, the queue coming back).
    public var statusNotice: String? {
        fits ? notice ?? conversation.notice : Self.overLimitLine
    }

    /// The line under the field: a refusal, else the edit mode.
    public var line: String? {
        if let hold { return hold }
        if !fits { return Self.overLimitLine }
        return notice ?? conversation.notice ?? (editing != nil ? Self.editingLine : nil)
    }

    /// Sends the draft. The text stays until the echo is `applied` (CHAT-01); a lost echo resends with the same key.
    /// `screenContext` (the Mac's ⌘/ panel: the screen the owner asked from) goes to the provider only; the engine
    /// never stores it, so the stored owner text is the typed text alone.
    /// Whether the engine applied the send.
    @discardableResult
    public func send(screenContext: String? = nil) async -> Bool {
        guard canSend else { return false }
        if queuesSend {
            await enqueue(screenContext: screenContext)
            return false
        }
        isSending = true
        var isApplied = false
        defer { endSend(isApplied: isApplied) }
        let importRefusal = await waitForImports()
        let sentDraft = draft
        let sentQuotes = quotes
        let sentAttachments = sendableAttachments
        let content = currentContent()
        let clientKey = unanswered?.content == content ? unanswered?.key ?? UUID().uuidString : UUID().uuidString
        let text = sendText ?? ""
        let (echo, createsOnTurn) = await deliver(content, text: text, screenContext: screenContext, clientKey: clientKey)
        switch echo {
        case .applied?:
            isApplied = true
            if hasLeft {
                onLateApplied?(ChatComposerDraft(text: sentDraft, quotes: sentQuotes, attachments: sentAttachments,
                                                 mentions: content.mentions, skill: content.skill, clientKey: clientKey))
            }
            unanswered = nil
            notice = importRefusal
            // Behind a hidden part the reader's text is known exactly: it stays as they typed it.
            draft = hiddenPart == nil ? Self.remainder(of: draft, after: sentDraft) : typedDraft
            sentPart = nil
            // Only the quotes that went with it: one added while the send was on its way stays (as the text typed
            // after it does, and as the phone's kept draft settles by quote id).
            quotes.removeAll { quote in sentQuotes.contains { $0.id == quote.id } }
            attachments = []
            picker.reset()
            editing = nil
            editKeepsFiles = false
            return true
        case let .refused(code, message)?:
            // Unreachable past the patience: the engine may still have taken it, so the key is kept for a resend.
            if code != ChatConversationModel.unreachableCode { unanswered = nil }
            showSentPart()
            notice = ChatConversationModel.refusalLine(code: code, message: message)
            if createsOnTurn { creationFailure = notice }
            return false
        case nil:
            showSentPart()
            return false
        }
    }

    /// Sends `text` as a message of its own; what the field holds stays as it is (a ready question pressed outside the
    /// chat). It queues behind a running answer, as a Send does, and also while it is not known yet whether one runs: a
    /// send is on its way, the feed does not show the turn just started, or it is not read yet. One that does not go
    /// (the chat out of reach, refused) joins the field, after the text there, and is never sent later by itself.
    /// `clientKey` names it for `onTurnStarted`. Whether the engine applied it now.
    /// For the Mac's chats only: it knows neither a host that takes messages while a turn runs nor `hidesSentDraft`.
    @discardableResult
    public func ask(_ text: String, screenContext: String? = nil, clientKey: String = UUID().uuidString) async -> Bool {
        // Sent from the field as it is, it keeps its key: the same question, and never a second turn of one the engine
        // did take.
        let unsent = ChatComposerDraft(text: text, clientKey: clientKey)
        guard conversation.reachability == .connected, !conversation.isGone, !hasLeft, hold == nil,
              ChatLimits.textFits(text) else {
            append(unsent)
            return false
        }
        let content = SentContent(draft: text, quotes: [], attachmentIDs: [], mentions: [], skill: nil, editing: nil)
        let isUnread = conversation.conversationID != nil && conversation.feed == nil
        if isSending || isUnread || awaitsStartedReply || conversation.isTurnRunning || !queued.isEmpty {
            if queued.isEmpty {
                formsEarly = isSending || isUnread
                awaited = awaitsStartedReply ? ownStart : runningReply()
            }
            queued.append(ChatQueuedMessage(preview: text, content: content, attachments: [], text: text, routing: routing,
                                            screenContext: screenContext, clientKey: clientKey, shellFiles: nil))
            checkQueue()
            return false
        }
        isSending = true
        var isApplied = false
        defer { endSend(isApplied: isApplied) }
        let (echo, createsOnTurn) = await deliver(content, text: text, screenContext: screenContext, clientKey: clientKey,
                                                  isAside: true)
        if case .applied? = echo {
            isApplied = true
            notice = nil
            return true
        }
        if case let .refused(code, message)? = echo {
            notice = ChatConversationModel.refusalLine(code: code, message: message)
            if createsOnTurn { creationFailure = notice }
        }
        append(unsent)
        if hasLeft { onLateReturn?(unsent) }
        return false
    }

    /// The engine took a turn of this composer which the feed does not show yet.
    public var awaitsStartedReply: Bool { ownStart?.seen == false }

    private func endSend(isApplied: Bool) {
        isSending = false
        if !isApplied { returnEarlyQueue() }
        checkQueue()
    }

    /// The questions that queued behind a send share its luck: with it unsent they join the field, after what is there.
    private func returnEarlyQueue() {
        guard formsEarly else { return }
        formsEarly = false
        let waiting = queued
        queued = []
        for message in waiting { append(message.draft) }
    }

    /// Whether the queue's reply is known now (`formsEarly`).
    private func knowsAwaited() -> Bool {
        guard formsEarly, !conversation.isGone else { return true }
        // Out of reach before the chat was read: nothing goes later by itself.
        if !isSending, conversation.reachability != .connected { returnEarlyQueue() }
        guard formsEarly, !isSending, conversation.feed != nil else { return false }
        formsEarly = false
        awaited = ownStart ?? (conversation.isTurnRunning ? runningReply() : nil)
        return true
    }

    /// The engine took a turn of this composer.
    private func followStart(_ echo: ChatEcho?, clientKey: String) {
        guard case .applied(.turn(let started))? = echo else { return }
        if started.assistantMessageID > 0 {
            ownStart = ReplyWait(replyID: started.assistantMessageID, after: 0, own: true)
            seeOwnStart()
        }
        onTurnStarted?(clientKey, started)
    }

    private func seeOwnStart() {
        if ownStart?.seen == false, ownStart?.reply(in: conversation.messages) != nil { ownStart?.seen = true }
    }

    /// Sends one message, in the chat on screen or a new one, and shows its bubble meanwhile. The echo is nil when no
    /// chat could be made or the screen stopped before an answer; the flag: the turn was to create the chat itself.
    /// `isAside`: the message is not the field's (`ask`).
    private func deliver(
        _ content: SentContent, text: String, screenContext: String?, clientKey: String, isAside: Bool = false
    ) async -> (echo: ChatEcho?, createsOnTurn: Bool) {
        // A client that creates the chat with its first turn sends conversation 0 (the send is kept from the start),
        // unless a creation is already in flight: the send then goes into that chat.
        let createsOnTurn = conversation.conversationID == nil && creating == nil && client.createsConversationOnTurn
        let conversationID: Int64
        if createsOnTurn {
            conversationID = 0
        } else {
            guard let id = await ensureConversation() else { return (nil, false) }
            conversationID = id
        }
        let request = Self.turnRequest(conversationID: conversationID, content: content, text: text, routing: routing,
                                       screenContext: screenContext, clientKey: clientKey,
                                       projectID: createsOnTurn ? projectID : nil)
        if !isAside {
            hideOwnSend(key: clientKey, draft: content.draft, quotes: content.quotes)
            unanswered = (clientKey, content)
        }
        inFlightKey = clientKey
        conversation.countOwnSend()
        // An edit's message is in the feed already.
        if content.editing == nil { startProvisional(clientKey: clientKey, text: text, content: content) }
        // A turn that creates the chat is the creation in flight: a prewarm or an attach meanwhile gets its chat.
        let created = createsOnTurn ? AsyncStream.makeStream(of: Int64?.self) : nil
        if let created {
            creationFailure = nil
            creating = Task {
                for await id in created.stream { return id }
                return nil
            }
        }
        let echo = await conversation.sendTurn(request)
        inFlightKey = nil
        if case .applied(.turn(let started))? = echo, let newID = started.conversationID, conversation.conversationID == nil {
            conversation.adopt(newID)
        }
        if let created {
            created.continuation.yield(conversation.conversationID)
            created.continuation.finish()
            creating = nil
        }
        settleProvisional(echo, clientKey: clientKey)
        followStart(echo, clientKey: clientKey)
        return (echo, createsOnTurn)
    }

    /// Hides what goes now, where the shell asks for it. An edit's words stay in the field: no bubble shows them.
    private func hideOwnSend(key: String, draft: String, quotes: [ChatQuoteDraft]) {
        guard hidesSentDraft, editing == nil else { return }
        sentPart = ChatSentPart(key: key, text: draft, quoteIDs: Set(quotes.map(\.id)))
    }

    /// The send did not go through: its text is in the field again, ahead of what was typed meanwhile. With such text
    /// the field is a new message, so a Send of it takes a new key.
    private func showSentPart() {
        guard sentPart != nil else { return }
        sentPart = nil
        if let sent = unanswered?.content.draft, draft != sent { unanswered = nil }
    }

    /// The bubble of a send going now (a Send's or a queued head's); a send of files alone has no words to show, and
    /// the previous send's bubble goes with it (its stage would read as this send's). Its floor is past the previous
    /// send's message too, even before that row is in the feed: the same text sent again is never matched by the
    /// first one's row.
    private func startProvisional(clientKey: String, text: String, content: SentContent) {
        followedKey = nil
        guard !text.isEmpty else {
            provisional = nil
            provisionalIsDue = false
            return
        }
        let newest = conversation.messages.last { $0.role == "user" }?.id
        let floor = [newest, lastAckedUserMessageID].compactMap { $0 }.max()
        provisional = ChatProvisionalTurn(
            clientKey: clientKey, text: text, ownerMessageFloor: floor, skill: content.skill,
            mentionTokens: content.mentions.map { "\($0.kind):\($0.id)" }
        )
        let delay = client.provisionalDrawDelay
        provisionalIsDue = delay <= .zero
        guard !provisionalIsDue else { return }
        Task { [weak self, clock = conversation.clock] in
            do { try await clock.sleep(for: delay) } catch { return }
            guard let self, self.provisional?.clientKey == clientKey else { return }
            self.provisionalIsDue = true
        }
    }

    /// Draws the bubble of a send this composer did not make (its chat was opened again, or the app relaunched, while
    /// the send was on its way), once: a bubble whose message landed does not come back. Never during a send of its own.
    public func followSend(_ turn: ChatProvisionalTurn) {
        guard !isSending, followedKey != turn.clientKey else { return }
        followedKey = turn.clientKey
        provisional = turn
        provisionalIsDue = true
        dropMatchedProvisional()
    }

    /// The followed send ended: applied, its bubble waits for its message as an own send's does; else (`echo` nil) it
    /// goes, and the shell gives the text back.
    public func endFollowedSend(_ echo: ChatEcho?) {
        guard let key = followedKey else { return }
        followedKey = nil
        settleProvisional(echo, clientKey: key)
    }

    /// The host shows the send `clientKey` itself (`ChatFeedContext.waiting`), or let it go: the composer's own bubble
    /// of it goes and does not come back, also before the send's echo.
    public func endProvisional(clientKey: String) {
        guard provisional?.clientKey == clientKey else { return }
        if clientKey == inFlightKey { landedKey = clientKey }
        provisional = nil
    }

    /// The send's echo decides the bubble: applied, the host has it and it waits for its message — by the id the
    /// echo names, or (an echo that names none, the Tune chat's) by its floor and composed text; gone at once if the
    /// feed has it already. Refused or stopped, it goes.
    private func settleProvisional(_ echo: ChatEcho?, clientKey: String) {
        if landedKey == clientKey { landedKey = nil }
        if case .applied(.turn(let started))? = echo, started.userMessageID > 0 {
            lastAckedUserMessageID = max(lastAckedUserMessageID ?? 0, started.userMessageID)
        }
        guard provisional?.clientKey == clientKey else { return }
        guard case .applied(let result)? = echo else {
            provisional = nil
            return
        }
        provisional?.isApplied = true
        if case .turn(let started) = result, started.userMessageID > 0 { provisional?.userMessageID = started.userMessageID }
        dropMatchedProvisional()
    }

    /// The feed has the provisional send's message: the bubble goes. A send still awaiting its echo is marked landed.
    private func dropMatchedProvisional() {
        guard let turn = provisional, ChatProvisionalTurn.isMatched(turn, in: conversation.messages) else { return }
        if turn.clientKey == inFlightKey { landedKey = turn.clientKey }
        provisional = nil
    }

    // MARK: - The queue (send while the assistant answers)

    /// Puts the field's message in the queue and clears the field. Files still being attached go with it.
    private func enqueue(screenContext: String?) async {
        if queued.isEmpty {
            formsEarly = false
            awaited = runningReply()
        }
        let stopsBefore = stops
        let importRefusal = await waitForImports()
        // While the files attached: the shell left the chat (the field is already its kept draft), or the owner
        // pressed Stop (the message stays in the field, as a queued one would have come back). A failed or
        // complete end is read by `checkQueue` once the message is queued.
        guard !hasLeft, stops == stopsBefore else {
            notice = importRefusal
            return
        }
        let content = currentContent()
        let text = sendText ?? ""
        let shellFiles = hasShellAttachments ? shellFileHooks?.freeze() : nil
        if shellFiles != nil { hasShellAttachments = false }
        let files = sendableAttachments
        let names = files.map(\.name) + (shellFiles?.names ?? [])
        let preview = text.isEmpty ? names.joined(separator: ", ") : text
        queued.append(ChatQueuedMessage(
            preview: preview.isEmpty ? Self.queuedFilesPreview : preview, content: content, attachments: files,
            text: text, routing: routing, screenContext: screenContext,
            clientKey: unanswered?.content == content ? unanswered?.key : nil, shellFiles: shellFiles
        ))
        notice = importRefusal
        draft = ""
        quotes = []
        attachments = []
        picker.reset()
        checkQueue()
    }

    /// The reply of the turn running now. The engine writes a running turn's reply as `partial` in the transaction
    /// that takes the lease, so under the lease the newest reply that is not final is the live one; else the next
    /// reply after the newest one in the feed.
    private func runningReply() -> ReplyWait {
        let last = conversation.messages.last { $0.role == "assistant" }
        if let last, last.status != ChatMessageStatus.complete, last.status != ChatMessageStatus.error,
           conversation.feed?.conversation.lease != nil || last.status == ChatMessageStatus.pending {
            return ReplyWait(replyID: last.id, after: 0)
        }
        return ReplyWait(replyID: nil, after: last?.id ?? 0)
    }

    /// Drops a queued message (not the one on its way); the engine deletes its files.
    public func removeQueued(_ id: UUID) {
        guard let index = queued.firstIndex(where: { $0.id == id && !$0.isSending }) else { return }
        let removed = queued.remove(at: index)
        if let key = removed.shellFiles?.key { shellFileHooks?.discard(key) }
        guard let conversationID = conversation.conversationID else { return }
        let client = client
        for file in removed.attachments {
            Task { _ = try? await client.send(.attachDiscard(conversationID: conversationID, attachmentID: file.id)) }
        }
    }

    /// Takes a queued message (not the one on its way) back into the field, ahead of what is typed there.
    public func editQueued(_ id: UUID) {
        guard let index = queued.firstIndex(where: { $0.id == id && !$0.isSending }) else { return }
        let message = queued.remove(at: index)
        if formsEarly, isSending { append(message.draft) } else { restore([message]) }
    }

    /// Puts every queued message (but the one on its way, which comes back itself if refused) back in the field, in
    /// order and ahead of what is typed there. The shell calls it before it leaves the conversation.
    public func returnQueueToField() {
        // Behind a Send on its way: the field still starts with what it sent, which goes once it is applied.
        if formsEarly, isSending { return returnEarlyQueue() }
        let waiting = queued.filter { !$0.isSending }
        guard !waiting.isEmpty else { return }
        queued.removeAll { !$0.isSending }
        restore(waiting)
    }

    /// The shell leaves this chat (another chat, or the screen goes): the queue goes back into the field, which the
    /// shell keeps as the chat's draft, and nothing more is queued or sent from this composer until `rejoin()`.
    public func leave() {
        hasLeft = true
        returnQueueToField()
    }

    /// The shell is back on a composer it left (the phone's screen under another one, shown again): Send queues again.
    public func rejoin() {
        hasLeft = false
        checkQueue()
    }

    private func queueSignal(_ signal: ChatConversationModel.QueueSignal) {
        switch signal {
        case .feedChanged:
            dropMatchedProvisional()
            checkQueue()
        case .ownerStopped:
            stops += 1
            returnQueueToField()
        case .reachabilityChanged:
            checkQueue()
        }
    }

    /// Puts the waiting messages back in the field with the line saying why.
    private func returnQueue(line: String) {
        guard queued.contains(where: { !$0.isSending }) else { return }
        returnQueueToField()
        notice = line
    }

    /// Reads the queue's state as it is now and acts on it (level-triggered: called on every feed change and once
    /// the queued send in flight settles). The head goes once no turn runs and the reply it waits for is complete;
    /// a failed or stopped reply, or a gone chat, puts the queue back in the field.
    private func checkQueue() {
        if conversation.feed?.conversation.lease != nil,
           let newest = conversation.messages.last(where: { $0.role == "assistant" })?.id {
            leasedReply = max(leasedReply ?? 0, newest)
        }
        if awaited?.reply(in: conversation.messages) != nil { awaited?.seen = true }
        seeOwnStart()
        guard !hasLeft, knowsAwaited(), let head = queued.first, !head.isSending else { return }
        if conversation.isGone { return returnQueue(line: Self.queueGoneLine) }
        // Out of reach, another device's new turn, the shell's hold, a send of this composer on its way: wait — each
        // of them looks again when it clears (reachability, the feed, `hold`, the send's end).
        guard conversation.reachability == .connected, !conversation.isTurnRunning, hold == nil, !isSending,
              conversation.conversationID != nil else { return }
        switch awaitedEnd() {
        case .complete: break
        case .failed: return returnQueue(line: Self.queueReturnedLine)
        case .waiting: return
        }
        queued[0].isSending = true
        Task { await sendHead() }
    }

    /// What `checkQueue` read, read again as the scheduled head is about to go: something changed meanwhile (another
    /// device started a turn: the head waits; a later turn ended badly: the queue comes back) and it does not go.
    private func headStillGoes() -> Bool {
        guard !conversation.isTurnRunning, conversation.reachability == .connected, hold == nil, !isSending else {
            queued[0].isSending = false
            return false
        }
        switch awaitedEnd() {
        case .complete:
            return true
        case .failed:
            queued[0].isSending = false
            returnQueue(line: Self.queueReturnedLine)
            return false
        case .waiting:
            queued[0].isSending = false
            return false
        }
    }

    /// How the turn the queue waits for has ended, read from the feed as it is now (no turn runs).
    private enum AwaitedEnd { case complete, failed, waiting }

    private func awaitedEnd() -> AwaitedEnd {
        guard let awaited else { return .complete }
        // With the lease gone the reply's status is final: the engine writes it and releases the lease in one
        // transaction, and sends the reply's upsert before the lease-clearing update (and a turn's lease before its
        // live reply). `partial` is a stop for a reply seen running (under a lease, or named by this composer's
        // applied echo) or read whole with the feed; another device's reply whose start and stop came in one batch
        // is never seen running, and the queue waits (a v1 limit).
        guard let reply = awaited.reply(in: conversation.messages) else {
            // Not in the feed yet (its echo came first): wait. Gone after it was here: it will not end here.
            return awaited.seen ? .failed : .waiting
        }
        switch reply.status {
        case ChatMessageStatus.complete:
            return .complete
        case ChatMessageStatus.error:
            return .failed
        default:
            let seenRunning = reply.id <= leasedReply ?? 0 || (awaited.own && reply.id == awaited.replyID)
            return seenRunning || conversation.store.lastWasSnapshot ? .failed : .waiting
        }
    }

    /// Sends the queue's head as the next turn, through the same request as `send`, under its own key. It leaves the
    /// queue once applied (CHAT-01) and the queue then waits for that turn's reply; refused or unanswered, the whole
    /// queue goes back to the field.
    private func sendHead() async {
        guard let head = queued.first, head.isSending, let conversationID = conversation.conversationID else { return }
        // The chat was left between the check and this task: nothing goes; the message goes to the kept draft.
        guard !hasLeft else {
            queued.removeFirst()
            var unsent = head
            unsent.isSending = false
            restore([unsent])
            onLateReturn?(unsent.draft)
            return
        }
        guard headStillGoes() else { return }
        isSending = true
        let after = conversation.messages.last { $0.role == "assistant" }?.id ?? 0
        let clientKey = head.clientKey ?? UUID().uuidString
        var request = Self.turnRequest(conversationID: conversationID, content: head.content, text: head.text,
                                       routing: head.routing, screenContext: head.screenContext, clientKey: clientKey,
                                       projectID: nil)
        // Marked queued, so a shell never settles a kept draft with it; with a shell's file hooks only the files
        // frozen with it go, never the ones staged since.
        request.draft = ChatTurnDraft(text: head.content.draft, quotes: head.content.quotes.map(\.quote),
                                      quoteIDs: head.content.quotes.map(\.id),
                                      frozenFilesKey: shellFileHooks == nil ? nil : head.shellFiles?.key ?? "",
                                      queued: true)
        // The composer that queued it is the one that settles it (`inFlightKey`, as for its own Send).
        startProvisional(clientKey: clientKey, text: head.text, content: head.content)
        inFlightKey = clientKey
        let echo = await conversation.sendTurn(request)
        inFlightKey = nil
        isSending = false
        settleProvisional(echo, clientKey: clientKey)
        followStart(echo, clientKey: clientKey)
        queued.removeAll { $0.id == head.id }
        var unsent = head
        unsent.isSending = false
        // Unanswered (or the screen stopped before an answer): the engine may have taken it, so it keeps its key.
        if echo == nil || Self.isUnreachable(echo) {
            unsent.clientKey = clientKey
        } else if case .refused? = echo {
            // Refused for its own reason: the engine did not take it, so a Send of it is a new message.
            unsent.clientKey = nil
        }
        if hasLeft {
            // Left meanwhile: nothing more goes from here; an unsent message goes to the shell's kept draft.
            if case .applied? = echo { return }
            restore([unsent])
            onLateReturn?(unsent.draft)
            return
        }
        switch echo {
        case .applied(let result)?:
            unanswered = nil
            notice = nil
            let reply: Int64? = if case .turn(let started) = result, started.assistantMessageID > 0 {
                started.assistantMessageID
            } else {
                nil
            }
            awaited = ReplyWait(replyID: reply, after: after, own: reply != nil)
            checkQueue()
        case let .refused(code, message)? where code == ChatConversationModel.unreachableCode:
            // Unreachable past the patience: the engine may still have taken it. It stays at the head under its key
            // and goes again at the next look at the feed (the chat back), answered with the first turn if taken.
            queued.insert(unsent, at: 0)
            notice = ChatConversationModel.refusalLine(code: code, message: message)
        case let .refused(code, message)?:
            // The engine did not take it: the unanswered send it repeated is no longer one either.
            if unanswered?.key == clientKey { unanswered = nil }
            returnQueueToField()
            restore([unsent])
            notice = ChatConversationModel.refusalLine(code: code, message: message)
        case nil:
            returnQueueToField()
            restore([unsent])
        }
    }

    private static func isUnreachable(_ echo: ChatEcho?) -> Bool {
        if case let .refused(code, _)? = echo { return code == ChatConversationModel.unreachableCode }
        return false
    }

    /// Merges messages back into the field ahead of what it holds (`ChatComposerDraft.followed(by:)`).
    private func restore(_ messages: [ChatQueuedMessage]) {
        // The frozen files go back ahead of the staged ones, last message first so the first ends up first.
        for key in messages.compactMap(\.shellFiles?.key).reversed() { shellFileHooks?.restore(key) }
        let returned = messages.map(\.draft).reduce(ChatComposerDraft()) { $0.followed(by: $1) }
        // A message the engine may have taken that becomes the whole field keeps its key (`absorb`).
        absorb(returned)
    }

    /// The field, whole: what a shell keeps as the chat's draft while another chat is on screen. A file being removed
    /// is already out: the engine discards it whatever the answer, so a draft opened again never sends it.
    public var keptDraft: ChatComposerDraft {
        let content = currentContent()
        return ChatComposerDraft(text: draft, quotes: quotes, attachments: sendableAttachments, mentions: mentions, skill: skill,
                                 hasShellFiles: hasShellAttachments,
                                 clientKey: unanswered?.content == content ? unanswered?.key : nil)
    }

    /// Takes `sent` (a Send of this chat applied after it was left, `onLateApplied`) out of the field.
    public func dropApplied(_ sent: ChatComposerDraft) {
        let rest = keptDraft.removing(sent)
        draft = rest.text
        quotes = rest.quotes
        attachments = rest.attachments
        mentions = rest.mentions
        skill = rest.skill
        if let key = sent.clientKey, unanswered?.key == key { unanswered = nil }
    }

    /// Puts `kept` into the field ahead of what it holds (into an empty field: the field becomes `kept`); the field's
    /// own skill wins.
    public func absorb(_ kept: ChatComposerDraft) {
        fill(kept.followed(by: keptDraft))
    }

    /// Puts `added` into the field after what it holds.
    public func append(_ added: ChatComposerDraft) {
        fill(keptDraft.followed(by: added))
    }

    private func fill(_ merged: ChatComposerDraft) {
        draft = merged.text
        quotes = merged.quotes
        attachments = merged.attachments
        mentions = merged.mentions
        skill = merged.skill
        // The field is exactly a message the engine may have taken: Send repeats its key.
        if let key = merged.clientKey { unanswered = (key, currentContent()) }
    }

    /// The field's files that go with a message: not the ones being removed (the engine discards them).
    private var sendableAttachments: [ChatComposerAttachment] { tray.sendable }

    /// What the field would send now.
    private func currentContent() -> SentContent {
        SentContent(draft: draft, quotes: quotes, attachmentIDs: sendableAttachments.map(\.id),
                    mentions: ComposerPickerModel.liveMentions(text: draft, mentions: mentions), skill: skill,
                    editing: editing)
    }

    /// Waits for the files dropped or pasted just before Send: they go with it (the tray's refusal line, if any).
    private func waitForImports() async -> String? {
        await tray.waitForImports()
    }

    private static func turnRequest(
        conversationID: Int64,
        content: SentContent,
        text: String,
        routing: ChatRouting?,
        screenContext: String?,
        clientKey: String,
        projectID: Int64?
    ) -> ChatTurnRequest {
        ChatTurnRequest(
            conversationID: conversationID,
            mode: content.editing == nil ? .send : .edit,
            messageID: content.editing,
            text: text,
            attachmentIDs: content.attachmentIDs,
            routing: routing,
            compose: content.skill == nil && content.mentions.isEmpty
                ? nil : ChatCompose(skill: content.skill, mentions: content.mentions),
            screenContext: screenContext,
            clientKey: clientKey,
            projectID: projectID,
            draft: ChatTurnDraft(text: content.draft, quotes: content.quotes.map(\.quote),
                                 quoteIDs: content.quotes.map(\.id))
        )
    }

    /// Sends a fixed owner text the owner pressed — a fallback's `chat_turn`, a question card's answers — as its own
    /// message, leaving the draft as it is. Refused, it goes into the field so it is not lost.
    public func sendFixed(_ text: String) async {
        guard conversation.reachability == .connected, !conversation.isGone, !isSending, !conversation.isTurnRunning,
              let conversationID = conversation.conversationID else { return }
        isSending = true
        // A queued head held back by this send looks again when it ends.
        var isApplied = false
        defer { endSend(isApplied: isApplied) }
        let request = ChatTurnRequest(conversationID: conversationID, mode: .send, text: text, routing: routing,
                                      clientKey: UUID().uuidString)
        conversation.countOwnSend()
        let echo = await conversation.sendTurn(request)
        followStart(echo, clientKey: request.clientKey)
        switch echo {
        case .applied?:
            isApplied = true
            notice = nil
        case let .refused(code, message)?:
            notice = ChatConversationModel.refusalLine(code: code, message: message)
            if draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { draft = text }
        case nil:
            break
        }
    }

    /// Sends the open artifact comments with these ids as the owner's message (the Mac's "Send N comments"): the
    /// engine composes them into the owner row and marks them sent in the same transaction (CHAT-05: a comment
    /// reaches the assistant only as the owner's message). Whether the engine took the turn.
    public func sendArtifactComments(_ ids: [Int64]) async -> Bool {
        guard !ids.isEmpty, conversation.reachability == .connected, !conversation.isGone, !isSending,
              !conversation.isTurnRunning, let conversationID = conversation.conversationID else { return false }
        isSending = true
        // A queued head held back by this send looks again when it ends.
        var isApplied = false
        defer { endSend(isApplied: isApplied) }
        let request = ChatTurnRequest(conversationID: conversationID, mode: .send, text: "", routing: routing,
                                      artifactCommentIDs: ids, clientKey: UUID().uuidString)
        conversation.countOwnSend()
        let echo = await conversation.sendTurn(request)
        followStart(echo, clientKey: request.clientKey)
        switch echo {
        case .applied?:
            isApplied = true
            notice = nil
            return true
        case let .refused(code, message)?:
            notice = ChatConversationModel.refusalLine(code: code, message: message)
            return false
        case nil:
            return false
        }
    }

    /// Attaches a file: the Mac passes a path, the phone a sealed upload.
    public func attach(_ source: ChatAttachSource) async {
        await tray.attach(source)
    }

    /// Drops an attachment from the draft (the engine deletes the stored file).
    public func removeAttachment(_ id: Int64) async {
        await tray.removeAttachment(id)
    }

    /// The chat the next send goes into, made now when there is none yet (the Mac's landing makes it on the first
    /// keystroke so its session warms up). Nil when the engine could not make it (`line` says why).
    public func prepareConversation() async -> Int64? {
        await ensureConversation()
    }

    /// The `@` picker's hits (`entity_search`).
    public func search(entities query: String) async -> [ChatEntityHit] {
        await Self.search(entities: query, client: client)
    }

    private static func search(entities query: String, client: any ChatClient) async -> [ChatEntityHit] {
        guard case .applied(.entities(let hits))? = try? await client.send(.entitySearch(query: query, kinds: [])) else {
            return []
        }
        return hits
    }

    /// The `/` picker's skills (`skills_list`).
    public func skills() async -> [ChatSkill] {
        await Self.skills(client: client)
    }

    private static func skills(client: any ChatClient) async -> [ChatSkill] {
        guard case .applied(.skills(let skills))? = try? await client.send(.skillsList) else { return [] }
        return skills
    }

    /// Adds a quoted passage of an answer ("Ask about this"): it goes with the next message (`ChatQuoteReply`).
    public func addQuote(_ passage: String) {
        let trimmed = passage.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        quotes.append(ChatQuoteDraft(quote: trimmed, comment: ""))
    }

    /// Starts editing an owner message: its words go into the field (the engine keeps its skill and mentions).
    public func beginEditing(_ message: ChatFeed.Message) {
        editing = message.id
        draft = ChatOwnerText.displayParts(message.text).body
    }

    /// ↑ in an empty field: edits the last owner message, never while a turn runs.
    public func beginEditingLast() {
        guard !conversation.isTurnRunning,
              let last = conversation.messages.last(where: { $0.role == "user" }) else { return }
        beginEditing(last)
    }

    public func cancelEditing() {
        editing = nil
        editKeepsFiles = false
        draft = ""
    }

    /// The projects of the newest list, for a new chat. A picked one that the list no longer has is dropped, so the
    /// first question does not go with it. While the chat is being made they wait: the request already has its project,
    /// and only a refusal lets another be picked.
    public func offerProjects(_ projects: [ChatList.Project]) {
        guard creating == nil else {
            projectsWhileCreating = projects
            return
        }
        newChatChoices = ChatNewChatChoices(projects: projects)
        guard conversation.conversationID == nil, let projectID, !projects.contains(where: { $0.id == projectID }) else { return }
        self.projectID = nil
    }

    /// The conversation to send into: the open one, or a new one (the first send of a new chat). Callers that come
    /// while the new chat is being made wait for the same one.
    private func ensureConversation() async -> Int64? {
        if let id = conversation.conversationID { return id }
        if let creating { return await creating.value }
        let task = Task { await createConversation() }
        creating = task
        let id = await task.value
        creating = nil
        return id
    }

    private func createConversation() async -> Int64? {
        creationFailure = nil
        let line: String
        do {
            switch try await client.send(.new(projectID: projectID, routing: routing ?? ChatRouting(mode: "auto"))) {
            case .applied(.conversation(let id)):
                conversation.adopt(id)
                return id
            case let .refused(code, message):
                line = ChatConversationModel.refusalLine(code: code, message: message)
            case .applied:
                line = ChatConversationModel.couldNotSend
            }
        } catch {
            line = ChatConversationModel.couldNotSend
        }
        notice = line
        creationFailure = line
        return nil
    }

    /// What is left of the field after the sent text was applied: what the owner typed meanwhile.
    nonisolated static func remainder(of current: String, after sent: String) -> String {
        guard current != sent else { return "" }
        guard current.hasPrefix(sent) else { return current }
        return String(current.dropFirst(sent.count)).trimmingCharacters(in: .whitespacesAndNewlines)
    }
}
