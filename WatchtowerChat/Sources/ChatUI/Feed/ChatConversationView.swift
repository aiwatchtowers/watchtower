import ChatWire
import SwiftUI
import WatchtowerDesign

/// The conversation screen's body (feed + composer), shared by the Mac's chat window, its ⌘/ panel and the phone. The
/// navigation shell around it (split view, inspector, tab bar) stays in each app.
public struct ChatConversationView: View {
    let conversation: ChatConversationModel
    let composer: ChatComposerModel
    let partActions: ChatPartActions
    var attachButton: AnyView?
    var onPasteData: ((Data, String) async -> Bool)?
    var composerFiles: ChatComposerShellFiles?
    var focusMessageID: Int64?
    var routing: ChatRoutingModel?
    var readingPlace: ChatReadingPlace?
    var isInSight = true
    /// The message to show first was handed to the conversation. A screen that comes back shows its reading place.
    @State private var tookFocus = false

    public init(
        conversation: ChatConversationModel,
        composer: ChatComposerModel,
        partActions: ChatPartActions
    ) {
        self.conversation = conversation
        self.composer = composer
        self.partActions = partActions
    }

    /// With the shell's attach button and pasted files (the phone's + and pasted images), the shell's own files in the
    /// composer's chips (`ChatComposerView.shellFiles`), a message to show first (a search hit: the feed pages back to
    /// it and scrolls to it), the routing pill, where the reader left the chat and whether the screen can be seen.
    public init(
        conversation: ChatConversationModel,
        composer: ChatComposerModel,
        partActions: ChatPartActions,
        attachButton: AnyView?,
        onPasteData: ((Data, String) async -> Bool)?,
        composerFiles: ChatComposerShellFiles?,
        focusMessageID: Int64?,
        routing: ChatRoutingModel? = nil,
        readingPlace: ChatReadingPlace? = nil,
        isInSight: Bool = true
    ) {
        self.conversation = conversation
        self.composer = composer
        self.partActions = partActions
        self.attachButton = attachButton
        self.onPasteData = onPasteData
        self.composerFiles = composerFiles
        self.focusMessageID = focusMessageID
        self.routing = routing
        self.readingPlace = readingPlace
        self.isInSight = isInSight
    }

    /// Where the phone's chat field keeps its chips across a rebuild (#2833 D8).
    static let chipsKey = "phone.chats"

    public var body: some View {
        let context = feedContext
        VStack(spacing: 0) {
            ChatFeedView(messages: conversation.messages, context: context,
                         reader: conversation.readerSignals(of: composer))
            ChatComposerView(model: composer,
                             field: ChatComposerFieldConfig(placeholder: composer.placeholder, chipsKey: Self.chipsKey),
                             attachButton: attachButton, routing: routing, onPasteData: onPasteData,
                             shellFiles: composerFiles)
        }
        .onAppear {
            if let focusMessageID, !tookFocus { conversation.focusMessageID = focusMessageID }
            tookFocus = true
            conversation.start()
        }
        // The shell shows another hit in the chat that is already open.
        .onChange(of: focusMessageID) { _, hit in if let hit { conversation.focusMessageID = hit } }
        .task(id: conversation.focusKey) { await conversation.followFocus() }
        .onDisappear { conversation.stop() }
        .task(id: conversation.readKey) { await conversation.markRead() }
        // Outside the read task: between it and the feed, a reply would be marked read before the feed holds the read.
        .chatMessageMenuHost(messages: conversation.messages, context: context)
    }

    private var feedContext: ChatFeedContext {
        var context = conversation.feedContext(composer: composer, partActions: partActions)
        context.readingPlace = readingPlace
        context.isInSight = isInSight
        // A hit chosen since then is not this one.
        context.onFocusApplied = { [conversation, focus = context.focusMessageID] in
            if conversation.focusMessageID == focus { conversation.focusMessageID = nil }
        }
        return context
    }
}

extension ChatConversationModel {
    /// The feed's context for this conversation: its rows' turn operations through this model, the composer's
    /// fixed sends, edits and quotes, and the screen's own part actions. Shared by `ChatConversationView` and a shell
    /// that puts its own composer under the feed (the Mac's window).
    public func feedContext(composer: ChatComposerModel, partActions: ChatPartActions) -> ChatFeedContext {
        let conversation = self
        var actions = partActions
        actions.sendFixedText = { text in Task { await composer.sendFixed(text) } }
        actions.retry = { id in Task { await conversation.retry(id) } }
        actions.continueStopped = { id in Task { await conversation.continueStopped(id) } }
        var rowActions = ChatRowActions(copy: partActions.copy)
        rowActions.regenerate = { id in Task { await conversation.regenerate(id) } }
        rowActions.edit = composer.beginEditing
        rowActions.selectBranch = { id in Task { await conversation.selectBranch(id) } }
        rowActions.loadEarlier = { Task { await conversation.loadEarlier() } }
        rowActions.quote = composer.addQuote
        var context = ChatFeedContext(
            provider: conversation.feed?.conversation.actualProvider,
            artifacts: conversation.feed?.artifacts ?? [],
            actions: conversation.feed?.actions ?? [],
            isTurnRunning: conversation.isTurnRunning,
            hasEarlier: conversation.hasEarlier,
            staleLine: conversation.isStale ? Self.staleLine : nil,
            notice: nil,
            partActions: actions,
            rowActions: rowActions,
            focusMessageID: conversation.focusMessageID,
            runningTurnID: conversation.runningTurnID
        )
        context.conversationID = conversation.conversationID
        var follow = ChatFeedFollow(conversationID: conversation.conversationID)
        follow.anchorsBottom = true
        context.follow = follow
        context.isWaitingForSlot = conversation.feed?.conversation.lease?.waitingSlot == true
        context.loadEarlierPage = { await conversation.loadEarlier(quietly: true) }
        context.onReadHold = { conversation.holdsRead = $0 }
        // A hit chosen since then is not this one.
        context.onFocusAbandoned = { [focus = conversation.focusMessageID] in
            if conversation.focusMessageID == focus { conversation.abandonFocus() }
        }
        context.provisional = provisional(of: composer)
        return context
    }

    /// The composer's provisional bubble as the feed draws it: once due, until the feed has its message. Applied, it
    /// reads "picked up" whatever the client says (the phone forgets its pending send as the echo lands, a frame
    /// before the feed has the row); else the client's stage, the host named in the client's own words (a first
    /// send's chat has no id yet, so no hold says it then).
    public func provisional(of composer: ChatComposerModel) -> ChatFeedProvisional? {
        guard let turn = composer.provisional, composer.provisionalIsDue,
              !ChatProvisionalTurn.isMatched(turn, in: messages) else { return nil }
        let stage = turn.isApplied ? .received : client.sendStage(clientKey: turn.clientKey)
        return ChatFeedProvisional(turn: turn, caption: ChatProvisionalTurn.caption(stage, waitingLine: client.waitingForHostLine))
    }
}
