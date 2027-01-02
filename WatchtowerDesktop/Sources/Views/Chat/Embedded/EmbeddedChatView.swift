import AppKit
import ChatUI
import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign
import WatchtowerCore

/// How roomy a chat is: tab-sized embedded chats use `.regular`; docks, the setup side panel, popovers and collapsible
/// sections `.compact`.
enum ChatDensity {
    case regular
    case compact

    /// The thread column; a compact chat uses its whole (narrow) width.
    var maxColumnWidth: CGFloat? { self == .regular ? 760 : nil }
    /// The thread's margins, as the app's own feed had them (the bottom one less the feed's 2 pt end mark).
    var margins: EdgeInsets {
        switch self {
        case .regular: EdgeInsets(top: Spacing.large, leading: Spacing.page, bottom: Spacing.medium + Spacing.tight,
                                  trailing: Spacing.page)
        case .compact: EdgeInsets(top: Spacing.regular, leading: Spacing.medium, bottom: Spacing.compact,
                                  trailing: Spacing.medium)
        }
    }

    /// The composer's growth limit for a chat that has no window-relative one.
    var composerMaxHeight: CGFloat { self == .regular ? 200 : 120 }
}

/// An embedded assistant chat (target, track, idea, meeting, onboarding, setup) drawn by ChatUI's feed (unified chat
/// spec §9.2) over its own engine (`EmbeddedChatCenter`, so leaving this view never stops a turn), then an optional
/// footer, then `ChatComposerBar`. Slots: `accessory` under a message (the target's action cards) and `footer` above
/// the composer (Approve all, quick replies, Continue/Skip).
struct EmbeddedChatView<Accessory: View, Footer: View>: View {
    let engine: EmbeddedChatEngine
    var density: ChatDensity = .regular
    let placeholder: String
    /// The draft's name, under which the composer keeps its chips; nil: this engine.
    var chipsKey: String?
    /// Hides the composer while the surface offers other input instead
    /// (onboarding's quick replies).
    var showsComposer = true
    /// Esc in the composer; nil stops the running answer (a popover closes
    /// itself instead).
    var onEscape: (() -> Void)?
    /// Focus the composer when it appears.
    var autoFocus = false
    @ViewBuilder var accessory: (ChatThreadItem) -> Accessory
    @ViewBuilder var footer: () -> Footer
    @State private var artifact: ChatArtifactContent?
    @State private var isInSight = true
    /// Nil where no app state is given: the chat then opens at its end.
    @Environment(AppState.self) private var appState: AppState?

    var body: some View {
        let feed = feed
        VStack(spacing: 0) {
            ChatUI.ChatFeedView(messages: feed.messages, context: feed.context(follows: true), reader: engine.readerSignals)
                .feedInSight($isInSight)
            footer()
            if showsComposer {
                EmbeddedChatComposer(engine: engine, placeholder: placeholder,
                                     chipsKey: chipsKey, density: density, onEscape: onEscape,
                                     autoFocus: autoFocus)
            }
        }
        .embeddedArtifactSheet($artifact)
        .macChatStyle(hooks: .app, look: .embedded)
        .showsActionCards(of: engine.actionFeed)
    }

    private var feed: EmbeddedChatFeed<Accessory> {
        var feed = EmbeddedChatFeed(engine: engine, density: density, accessory: accessory) { artifact = $0 }
        feed.readingPlaces = appState?.readingPlaceStore
        feed.isInSight = isInSight
        return feed
    }
}

extension EmbeddedChatView where Accessory == EmptyView, Footer == EmptyView {
    init(
        engine: EmbeddedChatEngine,
        density: ChatDensity = .regular,
        placeholder: String,
        chipsKey: String? = nil,
        onEscape: (() -> Void)? = nil
    ) {
        self.init(engine: engine, density: density, placeholder: placeholder, chipsKey: chipsKey,
                  onEscape: onEscape, accessory: { _ in EmptyView() }, footer: { EmptyView() })
    }
}

/// The rows alone, with no scroll of their own — for a chat that sits
/// inside its pane's `ScrollView` (the idea/decision Discuss section, the
/// tuning panel). Its composer is docked outside that scroll
/// (`EmbeddedChatComposer`): the input's `NSScrollView` collapses inside a
/// SwiftUI `ScrollView`.
struct EmbeddedChatRows<Accessory: View>: View {
    let engine: EmbeddedChatEngine
    var density: ChatDensity = .compact
    @ViewBuilder var accessory: (ChatThreadItem) -> Accessory
    @State private var artifact: ChatArtifactContent?

    var body: some View {
        let feed = EmbeddedChatFeed(engine: engine, density: density, accessory: accessory) { artifact = $0 }
        VStack(alignment: .leading, spacing: Spacing.cozy) {
            ChatFeedRows(messages: feed.messages, context: feed.context(follows: false))
        }
        .embeddedArtifactSheet($artifact)
        .macChatStyle(hooks: .app, look: .embedded)
        .showsActionCards(of: engine.actionFeed)
    }
}

extension EmbeddedChatRows where Accessory == EmptyView {
    init(engine: EmbeddedChatEngine) {
        self.init(engine: engine) { _ in EmptyView() }
    }
}

/// What ChatUI's feed draws for an embedded chat: the stored rows through `EmbeddedChatFeedAdapter`, the Mac's own
/// pieces under a message (the surface's accessory, a reply the surface could not use, the reviewed actions, a reply
/// whose end could not be saved, the remember and knowledge marks), and after the rows the streaming reply (its own
/// view, so only it re-renders on a delta), the queued message and, for an empty chat, the hint and starter prompts.
@MainActor
struct EmbeddedChatFeed<Accessory: View> {
    let engine: EmbeddedChatEngine
    let density: ChatDensity
    let accessory: (ChatThreadItem) -> Accessory
    let openArtifact: (ChatArtifactContent) -> Void
    /// The hint and starter prompts of an empty chat; off for a surface with its own (the Inbox Tune chat).
    var showsEmptyState = true

    static var queuedCaption: String { "Queued" }
    static var notSavedLine: String { "Not saved" }
    static var stoppedLine: String { "Stopped" }
    /// The surface's line under the newest reply while another process runs
    /// its turn (`EmbeddedChatEngine.turnHeldElsewhere`); nil draws none.
    var runningElsewhereLine: String?
    /// The workspace's reading places and whether the reader sees the feed, for a chat with a scroll of its own.
    var readingPlaces: ChatReadingPlaceStore?
    var isInSight = true

    /// The streaming reply when it is the last row: drawn after the rows by its own view.
    private var streaming: (live: LiveTurn, item: ChatThreadItem)? {
        guard let live = engine.liveTurn, let last = engine.messages.last, last.id == live.messageID else { return nil }
        return (live, last)
    }

    /// The rows the feed lays out; the streaming reply is drawn in the footer instead.
    var messages: [ChatFeed.Message] {
        let rows = streaming == nil ? engine.messages : Array(engine.messages.dropLast())
        return EmbeddedChatFeedAdapter.messages(rows: rows, live: streaming == nil ? engine.liveTurn : nil,
                                                runningElsewhere: runningElsewhereID)
    }

    /// The newest reply while another process still writes it.
    private var runningElsewhereID: Int64? {
        guard engine.turnHeldElsewhere else { return nil }
        return engine.newestReply?.id
    }

    func context(follows: Bool) -> ChatFeedContext {
        let items = Dictionary(engine.messages.map { ($0.id, $0) }) { _, last in last }
        let lastAssistantID = engine.newestReply?.id
        var context = ChatFeedContext(
            // A reply another process still writes is running too (no
            // answerable question card); the composer's Stop stays the
            // engine's own (`EmbeddedChatComposer`).
            isTurnRunning: engine.isBusy || engine.turnHeldElsewhere,
            partActions: partActions(lastAssistantID: lastAssistantID),
            rowActions: rowActions
        )
        // A surface holding its turns (a pick being stored) answers no card and offers no Edit or Regenerate — the
        // engine would refuse them — yet runs nothing, so no stopped reply shows "Thinking…".
        // Messages waiting on an idle engine go first, so the engine refuses the same: locked this way, not as a
        // running turn, which would show "Thinking…" on a stopped reply.
        context.holdsTurns = engine.spec.holdsTurns() || !engine.waiting.isEmpty
        context.caption = { message in items[message.id].flatMap(Self.caption) }
        context.messageAccessory = { message in
            items[message.id].map { AnyView(extras(for: $0, lastAssistantID: lastAssistantID)) }
        }
        context.footer = AnyView(footer(lastAssistantID: lastAssistantID))
        context.compact = density == .compact
        context.columnMaxWidth = density.maxColumnWidth
        context.margins = density.margins
        context.lastMessageID = engine.messages.last?.id
        if follows {
            context.follow = ChatFeedFollow(conversationID: engine.spec.key.conversationID,
                                            liveMessageID: engine.liveTurn?.messageID)
            context.isInSight = isInSight
            context.liveReplyName = streaming.map { ChatFeedLayout.rowID($0.item.id) }
            if let readingPlaces,
               let key = ChatReadingPlaceKey.embedded(engine.spec.key, isKept: engine.spec.persistence != .memory) {
                context.readingPlace = ChatReadingPlace(key: key, store: readingPlaces)
            }
        }
        return context
    }

    /// Copy, and quoting on the Watchman chats (a selected passage of a reply, through the feed's quote chip). Edit,
    /// Regenerate and the version switcher only where the chat branches (`spec.branches`: the Watchman goal chat,
    /// #3014 D7b); the row hides Edit and Regenerate while a turn runs and turns the switcher off.
    private var rowActions: ChatRowActions {
        let engine = engine
        var actions = ChatRowActions(copy: Self.copy)
        actions.allowsEdit = engine.spec.branches
        actions.allowsRegenerate = engine.spec.branches
        if engine.spec.branches {
            actions.edit = { engine.beginEditing(messageID: $0.id) }
            actions.regenerate = { engine.regenerate(replyID: $0) }
            actions.selectBranch = { id in Task { await engine.selectBranch(messageID: id) } }
        }
        if engine.spec.quotes {
            let engine = engine
            actions.quote = { engine.addQuote($0) }
        }
        return actions
    }

    private func partActions(lastAssistantID: Int64?) -> ChatPartActions {
        let engine = engine
        var actions = ChatPartActions(
            // A question card's answers are an ordinary owner turn.
            sendFixedText: { _ = engine.send($0) },
            openURL: Self.open,
            copy: Self.copy,
            retry: { _ in engine.retry() },
            openArtifact: openArtifact
        )
        actions.reviewActions = { engine.reviewActions(messageID: $0) }
        actions.canRetry = { id in Self.retryEnabled(engine: engine, messageID: id, lastAssistantID: lastAssistantID) }
        actions.offersContinue = false
        actions.showsSources = false
        return actions
    }

    /// Retry sits on the last failed reply only, and only while nothing runs
    /// — here or in another process (`turnHeldElsewhere`). A surface holding its turns keeps the offer (its label
    /// reads "Not saved") and only turns the Retry control off (`retryEnabled`).
    static func offersRetry(engine: EmbeddedChatEngine, messageID: Int64, lastAssistantID: Int64?) -> Bool {
        engine.canRetry && !engine.isBusy && !engine.turnHeldElsewhere && messageID == lastAssistantID
    }

    /// The Retry control is live: offered, the surface holds no turns (a pick being stored) and no message waits.
    static func retryEnabled(engine: EmbeddedChatEngine, messageID: Int64, lastAssistantID: Int64?) -> Bool {
        offersRetry(engine: engine, messageID: messageID, lastAssistantID: lastAssistantID)
            && !engine.spec.holdsTurns() && engine.waiting.isEmpty
    }

    /// "model · time" under a row.
    static func caption(_ item: ChatThreadItem) -> String {
        let time = item.message.createdDate.formatted(date: .omitted, time: .shortened)
        guard let model = item.message.model, !model.isEmpty else { return time }
        return "\(model) · \(time)"
    }

    @ViewBuilder
    private func extras(for item: ChatThreadItem, lastAssistantID: Int64?) -> some View {
        let engine = engine
        if item.message.isUser, engine.spec.showsRememberMarks {
            let body = ChatOwnerText.displayParts(item.message.text).body
            RememberMarkView(messageID: item.id, text: body)
            ChatKnowledgeMarkView(conversationID: item.message.conversationID, messageID: item.id, text: body)
        }
        // A reply whose error could not be written stays `partial` on disk: Retry where the chat offers it.
        if item.message.isAssistant, item.message.status == "partial", item.message.errorCode == nil,
           engine.liveTurn?.messageID != item.id {
            HStack(spacing: Spacing.regular) {
                if engine.turnHeldElsewhere, item.id == lastAssistantID {
                    if let runningElsewhereLine {
                        Text(runningElsewhereLine).font(.caption).foregroundStyle(.secondary)
                    }
                } else if Self.offersRetry(engine: engine, messageID: item.id, lastAssistantID: lastAssistantID) {
                    Text(Self.notSavedLine).font(.caption).foregroundStyle(.secondary)
                    Button("Retry") { engine.retry() }.controlSize(.small)
                        .disabled(!Self.retryEnabled(engine: engine, messageID: item.id, lastAssistantID: lastAssistantID))
                } else {
                    Text(Self.stoppedLine).font(.caption).foregroundStyle(.secondary)
                }
            }
        }
        if let failure = engine.postTurnResults[item.id]?.failure {
            Label(failure, systemImage: "exclamationmark.triangle")
                .font(.caption)
                .foregroundStyle(Tone.warning)
        }
        accessory(item)
        if item.message.isAssistant, let feed = engine.actionFeed {
            // Only the newest reply takes the unattached cards: the chat's turns are read for that row alone.
            let takesUnattached = item.id == lastAssistantID
            EmbeddedChatActionCards(feed: feed, turnID: item.message.turnID,
                                    takesUnattached: takesUnattached, messages: engine.messages,
                                    chatTurnIDs: takesUnattached ? engine.chatTurnIDs : nil)
        }
        if engine.reviewedMessageID == item.id {
            ChatActionReviewView(actions: engine.reviewedActions)
        }
    }

    @ViewBuilder
    private func footer(lastAssistantID: Int64?) -> some View {
        let engine = engine
        if showsEmptyState, engine.messages.isEmpty && !engine.isQueued && engine.pendingOwnerText == nil
            && engine.waiting.isEmpty {
            EmbeddedChatEmptyState(hint: engine.spec.emptyHint, prompts: engine.spec.starterPrompts) { prompt in
                if prompt.sendsImmediately {
                    engine.send(prompt.text)
                } else {
                    engine.draft = prompt.text
                }
            }
        }
        if let streaming {
            EmbeddedLiveRow(turn: streaming.live, item: streaming.item, partActions: partActions(lastAssistantID: nil),
                            rowActions: rowActions)
            extras(for: streaming.item, lastAssistantID: lastAssistantID)
        }
        // The owner's message at once, while its run writes it.
        if let pending = engine.pendingOwnerText {
            let message = ChatFeed.Message(id: -2, role: "user", text: pending, createdAt: .now)
            ChatMessageRow(message: message, parts: ChatMessageParts.parts(for: message),
                           context: ChatPartContext(message: message), rowActions: rowActions, isTurnRunning: true)
        }
        if let queued = engine.queuedText {
            let message = ChatFeed.Message(id: -1, role: "user", text: queued, createdAt: .now)
            ChatMessageRow(message: message, parts: ChatMessageParts.parts(for: message),
                           context: ChatPartContext(message: message), rowActions: rowActions, isTurnRunning: true,
                           caption: Self.queuedCaption)
                .opacity(0.6)
        }
    }

    private static func copy(_ text: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    /// A link in a card: the system's handler for the schemes the chat allows.
    private static func open(_ url: URL) {
        if AllowedURLSchemes.permits(url) { NSWorkspace.shared.open(url) }
    }
}

/// The streaming reply: the only view that reads `LiveTurn.text`, so only it re-renders on a delta (render isolation).
private struct EmbeddedLiveRow: View {
    let turn: LiveTurn
    let item: ChatThreadItem
    let partActions: ChatPartActions
    let rowActions: ChatRowActions

    var body: some View {
        let message = EmbeddedChatFeedAdapter.messages(rows: [item], live: turn)[0]
        ChatMessageRow(message: message, parts: ChatMessageParts.parts(for: message),
                       context: ChatPartContext(message: message, actions: partActions), rowActions: rowActions,
                       isTurnRunning: turn.isRunning)
            .id(ChatFeedLayout.rowID(item.id))
    }
}

/// The composer of an embedded chat: the draft lives on the engine (it
/// survives navigation), a message sent while a turn runs waits above the
/// field, Stop also withdraws what waits, and a failure not tied to a
/// message shows above the field.
struct EmbeddedChatComposer: View {
    @Bindable var engine: EmbeddedChatEngine
    let placeholder: String
    /// Where the field keeps its pasted-text chips across a rebuild (#2833 D8); nil: this engine.
    var chipsKey: String?
    var density: ChatDensity = .regular
    var onEscape: (() -> Void)?
    var autoFocus = false
    /// The surface shows the banner's failure itself, with its own Retry
    /// (the "Not clear?" chat's first turn that never started): the status
    /// line leaves it out, so it shows once.
    var hidesError = false
    /// A pasted file that could not be written to a temp file (a surface that takes files).
    @State private var pasteError: String?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if !engine.visibleQuotes.isEmpty {
                QuoteBatchView(
                    quotes: engine.visibleQuotes,
                    onEditComment: { engine.editQuoteComment(id: $0, comment: $1) },
                    onRemove: { engine.removeQuote(id: $0) }
                )
            }
            if engine.editing != nil {
                editingLine
            }
            if !engine.waiting.isEmpty {
                QueuedMessagesView(
                    messages: engine.waiting.map { .init(id: $0.id, preview: $0.preview) },
                    caption: ChatComposerModel.queuedCaption,
                    onEdit: { engine.editWaiting(id: $0) },
                    onRemove: { engine.removeWaiting(id: $0) }
                )
            }
            composerBar
            if let line = engine.builtinsNeedClaudeLine {
                Text(line)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.medium)
                    .accessibilityIdentifier("chat.composer.builtinsNeedClaude")
            }
        }
    }

    /// "Editing your message" with Cancel (Esc too): the next Send replaces that message with a new version.
    private var editingLine: some View {
        HStack(spacing: Spacing.small) {
            Text(ChatComposerModel.editingLine)
                .font(.caption)
                .foregroundStyle(.secondary)
            Button("Cancel") { engine.cancelEditing() }
                .buttonStyle(.kitQuiet)
                .font(.caption)
        }
        .padding(.horizontal, Spacing.medium)
        .accessibilityIdentifier("chat.composer.editing")
    }

    private var composerBar: some View {
        let tray = engine.chatAttachmentTray
        let caps = tray == nil ? nil : Self.capabilities(for: engine)
        return ChatComposerBar(
            status: Self.status(of: engine, hidesError: hidesError),
            onCancelQueued: { engine.cancelQueued() },
            onStop: showsSmallStop ? { engine.stop() } : nil,
            input: ChatComposerField(
                text: $engine.typedDraft,
                // Waiting messages keep Stop (and Esc) in reach on an idle engine: it returns them to the field.
                isStreaming: engine.isBusy || !engine.waiting.isEmpty,
                config: ChatComposerFieldConfig(
                    placeholder: engine.visibleQuotes.isEmpty ? placeholder : ChatComposerModel.quotePlaceholder,
                    maxHeight: density.composerMaxHeight,
                    attachUnavailableReason: caps?.attachUnavailableReason,
                    pdfUnavailableReason: caps?.pdfUnavailableReason,
                    // The Watchman chats send a message of files only (#3014 B1); every other surface needs words.
                    // Quotes alone are a message (the main chat's Send rule), and so is an edit of a message with
                    // files, which keeps them (#3014 D7b).
                    hasPendingContent: !engine.visibleQuotes.isEmpty || engine.editKeepsFiles,
                    // A file that goes with the turn not started yet still shows, but it is no content of the next one.
                    filesNeedText: engine.spec.filesNeedText || engine.unclaimedFileIDs.isEmpty,
                    autoFocus: autoFocus,
                    // An edit never waits in the queue.
                    sendBlocked: Self.editMustWait(engine),
                    // A file attaching or being removed holds Send, as does a surface holding its turns (the
                    // engine refuses both meanwhile). It stays Send: a Stop would come under the pointer.
                    sendPaused: (tray?.isBusy ?? false) || engine.spec.holdsTurns(),
                    // As the main chat: Send whenever there is something to send, Stop only with nothing.
                    sendWhileStreaming: true,
                    chipsKey: chipsKey ?? "embedded.\(ObjectIdentifier(engine))"
                ),
                onSend: { engine.sendDraft() },
                // Nothing stops a turn whose rows or end are being written.
                onStop: engine.isFinishing ? nil : { engine.stop() },
                onEscape: escape,
                attachments: tray?.attachments ?? [],
                attachmentProgress: tray.map {
                    AttachmentProgress(importing: $0.importing, removing: $0.removing,
                                       sendWaits: $0.isWaitingForAttachments)
                } ?? AttachmentProgress(),
                attachmentError: tray == nil ? nil : pasteError,
                onAttachFiles: tray.map { tray in { urls in Self.attach(urls, to: tray) } },
                onPasteData: tray.map { tray in { data, name in await attachPasted(data, name: name, to: tray) } },
                onRemoveAttachment: tray.map { tray in { id in Task { await tray.removeAttachment(id) } } }
            )
        )
        .macComposerStyle()
    }

    /// Where Esc is the surface's own, a filled field would leave no way to stop: the round button is Send then. The
    /// bar shows it only then, and keeps its line meanwhile. A slot wait has its Cancel, and nothing stops a turn whose
    /// end is being written.
    private var showsSmallStop: Bool {
        onEscape != nil && engine.isBusy && !engine.isQueued && !engine.isFinishing
    }

    private static func editMustWait(_ engine: EmbeddedChatEngine) -> Bool {
        engine.editing != nil && (engine.isBusy || engine.turnHeldElsewhere || !engine.waiting.isEmpty)
    }

    /// What the next turn's provider takes, once `ai models` was read (nil before: every file is offered, the
    /// turn's own refusal names what it cannot take, as the main chat does).
    private static func capabilities(for engine: EmbeddedChatEngine) -> ProviderCapabilities? {
        let catalog = AIModelCatalog.shared
        guard catalog.isLoaded else { return nil }
        return catalog.capabilities(for: engine.nextTurnProvider)
    }

    private static func attach(_ urls: [URL], to tray: ChatAttachmentTray) {
        Task {
            for url in urls { await tray.attach(.path(url.path)) }
        }
    }

    /// A pasted image or long text becomes a file, as in the main chat (`ChatAttachmentTray.attachPasted`).
    private func attachPasted(_ data: Data, name: String, to tray: ChatAttachmentTray) async -> Bool {
        do {
            let taken = try await tray.attachPasted(data, name: name)
            pasteError = nil
            return taken
        } catch {
            pasteError = ChatAttachmentTray.pasteFailedLine(error)
            return false
        }
    }

    /// Esc: leaves an edit first, else the surface's own (close the ⌘/ panel), else Stop.
    private func escape() {
        if engine.editing != nil { engine.cancelEditing(); return }
        if let onEscape { onEscape() } else { engine.stop() }
    }

    static func status(of engine: EmbeddedChatEngine, hidesError: Bool = false) -> ChatComposerStatus? {
        if engine.isQueued { return .queued }
        if engine.isApplyingChanges { return .finishing }
        if hidesError { return nil }
        // The tray's line (a refused file, files that expired) when no failure of the chat itself shows.
        return (engine.bannerError ?? engine.chatAttachmentTray?.notice).map { .error($0) }
    }
}

extension EmbeddedChatEngine {
    /// "Hand to Session" reads the stored messages: not while an answer streams or words still wait to go.
    var allowsHandOff: Bool { !isBusy && waiting.isEmpty }
}

/// An embedded chat's empty state: what the chat is for, plus the surface's
/// starter prompts.
struct EmbeddedChatEmptyState: View {
    let hint: String
    let prompts: [ChatStarterPrompt]
    let onPrompt: (ChatStarterPrompt) -> Void

    var body: some View {
        VStack(spacing: 10) {
            Text(hint)
                .font(.callout)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
            if !prompts.isEmpty {
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 160), spacing: 8)], spacing: 8) {
                    ForEach(prompts) { prompt in
                        Button(prompt.title) { onPrompt(prompt) }
                            .buttonStyle(.bordered)
                            .frame(maxWidth: .infinity)
                    }
                }
                .frame(maxWidth: 520)
            }
        }
        .padding(.vertical, 16)
        .frame(maxWidth: .infinity)
    }
}

extension View {
    /// Tells the center while this view shows `key`'s chat, so an engine no
    /// screen has shown for a while can be released. A key swapped in place
    /// (another tab, another record) hands the mark over.
    func embeddedChatVisibility(_ key: EmbeddedChatKey, in center: EmbeddedChatCenter) -> some View {
        onAppear { center.markShown(key) }
            .onDisappear { center.markHidden(key) }
            .onChange(of: key) { old, new in
                center.markHidden(old)
                center.markShown(new)
            }
    }
}

/// The approval cards of one reply in a chat whose feed draws them (`ChatSurfaceSpec.feedDrawsActionCards`): the
/// shared card on the conversation's action feed, as the target chat draws its own (decisions through `watchtower
/// actions …`, Allow always included). The newest reply also takes a card whose turn names no reply here (a turn
/// whose reply is not written yet).
struct EmbeddedChatActionCards: View {
    let feed: AgentActionFeed
    let turnID: String
    let takesUnattached: Bool
    let messages: [ChatThreadItem]
    /// Every card of the chat, settled ones too, in their order: a surface whose rows carry no turn to hang a card
    /// under (the spec review thread) still shows past decisions and their rule lines on reopen.
    var takesAll = false
    /// The turns of the chat's rows on every version (`EmbeddedChatEngine.chatTurnIDs`, #3014 D7b): a proposal of
    /// none of them has no row yet and hangs under the newest reply; one of a version not shown stays with it. Nil
    /// reads the turns of `messages`.
    var chatTurnIDs: Set<String>?

    var body: some View {
        let unattached = takesUnattached
            ? AgentActionFeed.unattached(rows: feed.rows, messageTurnIDs: chatTurnIDs ?? Set(messages.map(\.message.turnID)))
            : []
        let cards = takesAll ? feed.rows : (turnID.isEmpty ? [] : feed.cards(forTurn: turnID)) + unattached
        ForEach(cards) { action in
            MacAgentActionCard.targetChat(action, feed: feed)
        }
    }
}

extension View {
    /// The panel draws `feed`'s cards while it is on screen: a feed that polls only while shown polls then
    /// (`AgentActionFeed.viewerAppeared`); nil (a chat that draws no cards) changes nothing. Keyed on the feed, so a
    /// feed that arrives after the panel appeared (a thread still opening) is counted too.
    func showsActionCards(of feed: AgentActionFeed?) -> some View {
        task(id: feed.map(ObjectIdentifier.init)) { @MainActor in
            guard let feed else { return }
            feed.viewerAppeared()
            // Parked until the view goes or the feed changes (SwiftUI cancels the task then).
            while !Task.isCancelled { try? await Task.sleep(for: .seconds(3600)) }
            feed.viewerDisappeared()
        }
    }
}
