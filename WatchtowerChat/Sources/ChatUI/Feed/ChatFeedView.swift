import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// What the feed's rows may do besides the parts' own actions.
public struct ChatRowActions {
    public var regenerate: (Int64) -> Void
    /// Starts editing an owner message (the composer takes its text).
    public var edit: (ChatFeed.Message) -> Void
    /// Shows the sibling branch with this message id.
    public var selectBranch: (Int64) -> Void
    public var copy: (String) -> Void
    public var loadEarlier: () -> Void
    /// The page the layout asks for, not the reader: a feed shorter than its view loads by itself (#3458), so its
    /// failure shows no error the reader never asked for. Nil: `loadEarlier`.
    public var loadEarlierForLayout: (() -> Void)?
    /// "Ask about this": a passage of an answer to quote in the next message (the Mac selects it in the feed, the
    /// phone picks it in a sheet); nil turns quoting off (embedded chats).
    public var quote: ((String) -> Void)?
    /// Whether an owner message offers Edit and a reply Regenerate; a chat whose engine has neither (embedded chats,
    /// Workchat) turns them off.
    public var allowsEdit = true
    public var allowsRegenerate = true
    /// Per-row gates on top of `allowsEdit`/`allowsRegenerate`: nil offers the action on every row (a Watchman chat
    /// keeps Edit off a cut message and Regenerate off a note or a reply the provider's quota stopped).
    public var canEdit: ((ChatFeed.Message) -> Bool)?
    public var canRegenerate: ((ChatFeed.Message) -> Bool)?
    /// Whether a row offers Copy; off for a feed whose rows only show (Workchat).
    public var allowsCopy = true

    public init(
        regenerate: @escaping (Int64) -> Void = { _ in },
        edit: @escaping (ChatFeed.Message) -> Void = { _ in },
        selectBranch: @escaping (Int64) -> Void = { _ in },
        copy: @escaping (String) -> Void = { _ in },
        loadEarlier: @escaping () -> Void = {},
        quote: ((String) -> Void)? = nil
    ) {
        self.regenerate = regenerate
        self.edit = edit
        self.selectBranch = selectBranch
        self.copy = copy
        self.loadEarlier = loadEarlier
        self.quote = quote
    }
}

/// Everything the feed needs besides its messages. Embedded chats and Workchat build one without a `ChatClient`
/// (ruling F19).
public struct ChatFeedContext {
    public var provider: String?
    public var artifacts: [ChatFeed.Artifact]
    /// The feed's flat actions; the ones no approval part shows are drawn after the last message.
    public var actions: [ChatFeed.Action]
    public var isTurnRunning: Bool
    /// The surface holds its turns (the Mac's Watchman chat while a model pick is stored): Edit, Regenerate, the
    /// version switcher and question cards are off as while a turn runs, but no reply shows "Thinking…".
    public var holdsTurns = false
    /// Whether the rows' own controls are off: a turn runs or the surface holds its turns.
    public var locksControls: Bool { isTurnRunning || holdsTurns }
    /// False while the screen has not learned whether a turn runs (Workchat before the session's state is read): the
    /// newest row may still be written, so the reading place keeps no end over it (#3459). Nothing else reads it.
    public var isTurnKnown = true
    /// The running hub turn waits for a free session: no reply shows "Thinking…" meanwhile (v1 draws no slot label).
    public var isWaitingForSlot = false
    /// The turn running now: an approval card it waits on is outlined.
    public var runningTurnID: String?
    public var hasEarlier: Bool
    /// A quiet line at the top, in place of "Load earlier messages", for a feed with earlier messages this surface
    /// cannot load (the phone's goal chat: the tower keeps them on the Mac); nil draws none.
    public var earlierLine: String?
    /// A subtle line while the feed is stale (events were lost; the fresh snapshot is on its way).
    public var staleLine: String?
    public var notice: String?
    public var partActions: ChatPartActions
    public var rowActions: ChatRowActions
    /// What the app draws under a message (the Mac's "Approve all" and action review); nil draws nothing.
    public var messageAccessory: ((ChatFeed.Message) -> AnyView?)?
    /// What the app draws over a message (a subagent run's "Task" and "Report" headings); nil draws nothing.
    public var messageHeader: ((ChatFeed.Message) -> AnyView?)?
    /// What the app draws a message's row in (the phone's Watchman chat: the author's mark beside it); nil, or nil for
    /// a message, draws the row alone.
    public var messageFrame: ((ChatFeed.Message, AnyView) -> AnyView?)?
    /// What the app draws after the last message (the Mac's cards of an interrupted turn).
    public var footer: AnyView?
    /// The composer's own send whose message is not in the feed yet, drawn after the messages as a dimmed owner
    /// bubble with its stage; nil draws none. It is not a message: it never takes the newest message's place.
    public var provisional: ChatFeedProvisional?
    /// Owner messages the host has taken and not started yet, oldest first, drawn over the provisional bubble and the
    /// same way (the phone's Watchman chat); empty draws none.
    public var waiting: [ChatFeedWaiting] = []
    /// What the app draws before the first message (the tuning chat's figures line); nil draws nothing.
    public var header: AnyView?
    /// A message to scroll to once it is loaded (a search hit); nil follows the newest message.
    public var focusMessageID: Int64?
    /// Each new value scrolls to the end and turns following on, wherever the reader is, also at a focused message. The
    /// value a feed opens with and a switch of chat are no jump. The host clears `focusMessageID` with it, or a feed
    /// built anew opens at that message.
    public var jumpToEnd = 0
    /// The feed went to `focusMessageID`: the host lets the focus go.
    public var onFocusApplied: (() -> Void)?
    /// The reader scrolled, sent, typed or jumped while the feed waited for `focusMessageID`: the host lets it go. Only
    /// a feed with a `readingPlace` calls it.
    public var onFocusAbandoned: (() -> Void)?
    /// The feed opened above its end at its reading place or a search hit, and the reader has not reached the end since
    /// (true), or it stands there now (false): the host keeps the newest reply unread meanwhile (decision 455). Only a
    /// feed with a `readingPlace` calls it, and only on a change; a new chat's opening tells its own.
    public var onReadHold: ((Bool) -> Void)?
    /// Where this chat's reading place is kept; nil keeps none, and the feed opens at its end.
    public var readingPlace: ChatReadingPlace?
    /// Loads the page before the first loaded message, for a reading place further back (the host's
    /// `ChatConversationModel.loadEarlier`); nil: the feed cannot page, and a place not loaded keeps its record. Nobody
    /// asked for it, so the host shows nothing of its failure.
    public var loadEarlierPage: (@MainActor () async -> ChatEarlierOutcome)?
    /// There is an earlier page whose last read failed. The host offers no row for it once the reader is told
    /// (`hasEarlier` is false), and still offers one after a failure nobody was told of. For a reading place it is there
    /// either way: the opening asks for it again, and a place not found keeps its record.
    public var earlierPageFailed = false
    /// Whether the reader can see the feed. Out of sight a feed with a `readingPlace` moves and keeps nothing; back in
    /// sight it goes to its place as if it had just opened.
    public var isInSight = true
    /// The row name (`m<message id>`) the answer drawn as the footer's first view will have once it is a message: the
    /// reading place outlives the change. Nil while the footer holds no answer.
    public var liveReplyName: String?
    /// The line under a message, after its actions (the Mac's embedded chats: "model · time"; Workchat: the time and
    /// "via Watchtower"); nil draws none.
    public var caption: ((ChatFeed.Message) -> String?)?
    /// Draws the line under a message instead of `caption` (Workchat's "via Watchtower" and time).
    public var captionView: ((ChatFeed.Message) -> AnyView?)?
    /// What sits in the owner's bubble over the text (Workchat: the ask an answer went to).
    public var ownerHeader: ((ChatFeed.Message) -> AnyView?)?
    /// The newest message when it is drawn outside `messages` (an embedded chat's streaming reply, in the footer); it,
    /// not the last of `messages`, keeps a hover-only actions row shown.
    public var lastMessageID: Int64?
    /// The column's margins; nil keeps the feed's own.
    public var margins: EdgeInsets?
    /// How a `system` message is drawn (Workchat's notices, subagent cards and Watchtower's own lines); nil draws its
    /// text as one centred caption line.
    public var systemRow: ((ChatFeed.Message) -> AnyView)?
    /// Tighter rows and margins for a narrow chat (a dock, a popover, a side panel).
    public var compact = false
    /// The widest the message column grows (centred); nil fills the width.
    public var columnMaxWidth: CGFloat?
    /// What the feed follows: the newest content while the reader is at the bottom; it stops when they scroll up and
    /// offers "Jump to latest" (`ChatFollowTracker`). Nil follows `conversationID`, a short feed at the bottom.
    public var follow: ChatFeedFollow?
    /// Colours the agent's refs, hashes, commands, dates and, with a resolver, file paths as an IDE colours code
    /// (Workchat, spec 2026-11-24-workchat-polish §2, spec 2026-11-26-chat-text-highlights); nil keeps the agent's
    /// text plain (the AI chat, the phone).
    public var agentTextHighlighting: AgentTextHighlighting?
    /// The conversation shown, for a feed without `follow` (the blank probe, #2543: a snapshot that slides past its
    /// oldest message is not a switch); nil falls back to the first message's id.
    public var conversationID: Int64?

    var shownConversationID: Int64? { follow?.conversationID ?? conversationID }

    public init(
        provider: String? = nil,
        artifacts: [ChatFeed.Artifact] = [],
        actions: [ChatFeed.Action] = [],
        isTurnRunning: Bool = false,
        hasEarlier: Bool = false,
        staleLine: String? = nil,
        notice: String? = nil,
        partActions: ChatPartActions = ChatPartActions(),
        rowActions: ChatRowActions = ChatRowActions(),
        messageAccessory: ((ChatFeed.Message) -> AnyView?)? = nil,
        footer: AnyView? = nil,
        focusMessageID: Int64? = nil,
        runningTurnID: String? = nil
    ) {
        self.provider = provider
        self.artifacts = artifacts
        self.actions = actions
        self.isTurnRunning = isTurnRunning
        self.hasEarlier = hasEarlier
        self.staleLine = staleLine
        self.notice = notice
        self.partActions = partActions
        self.rowActions = rowActions
        self.messageAccessory = messageAccessory
        self.footer = footer
        self.focusMessageID = focusMessageID
        self.runningTurnID = runningTurnID
    }
}

/// A provisional owner bubble as the feed draws it (`ChatFeedContext.provisional`).
public struct ChatFeedProvisional: Equatable {
    public let turn: ChatProvisionalTurn
    /// The send's stage: "Sending…", "Received", or the shell's waiting line.
    public let caption: String

    public init(turn: ChatProvisionalTurn, caption: String) {
        self.turn = turn
        self.caption = caption
    }
}

/// An owner message the host has taken and not started yet, as the feed draws it (`ChatFeedContext.waiting`). It is not a
/// message: it has no row of its own until its turn starts.
public struct ChatFeedWaiting: Identifiable {
    /// The host's name for it (its turn id).
    public let id: String
    public let text: String
    /// Under the bubble ("Received").
    public let caption: String
    /// A quiet line under the caption, in the shell's words; nil draws none.
    public let line: String?
    /// The button beside the caption; nil shows none.
    public let action: Action?

    public struct Action {
        public let title: String
        public let run: @MainActor () -> Void

        public init(title: String, run: @escaping @MainActor () -> Void) {
            self.title = title
            self.run = run
        }
    }

    public init(id: String, text: String, caption: String, line: String? = nil, action: Action? = nil) {
        self.id = id
        self.text = text
        self.caption = caption
        self.line = line
        self.action = action
    }
}

/// What the feed follows (`ChatFeedContext.follow`): the conversation (a switch lands at the bottom) and the message a
/// running turn streams into (a reader at the bottom stays there as it starts).
public struct ChatFeedFollow {
    public var conversationID: Int64?
    public var liveMessageID: Int64?
    /// Short content sits at the bottom of the viewport (Workchat); off, it starts at the top (embedded chats).
    public var anchorsBottom = false
    /// Scrolling to the top loads earlier messages by itself (Workchat's window), as the "Load earlier" row would.
    public var loadsEarlierAtTop = false
    /// The reader came back to the newest content (or left it): Workchat lets its window go when it follows again.
    public var onFollowingChange: ((Bool) -> Void)?
    /// `ChatFeedContext.focusMessageID` is the pager's, which holds the text while a page loads, and no search hit: an
    /// opening feed goes to its reading place all the same.
    public var focusIsPager = false
    /// Message ids grow with time. Off (a session's entries are named by a hash), a loaded id says nothing of how far
    /// back the feed reaches.
    public var hasOrderedIDs = true

    public init(conversationID: Int64?, liveMessageID: Int64? = nil) {
        self.conversationID = conversationID
        self.liveMessageID = liveMessageID
    }
}

/// What the reader does on this screen, as counters the host's models raise. The feed notes the values it opened with
/// and acts on a change.
public struct ChatReaderSignals: Sendable {
    /// Presses that send: a send, a retry, a regeneration, an edit. A change takes the feed to the end.
    public var ownSends: Int
    /// Changes the reader made to the composer's text by hand. A view that reads it runs again on every letter, so only
    /// a small view of its own reads it: never the host's body or the feed's.
    public let edits: @MainActor @Sendable () -> Int

    /// A feed with no composer.
    public static let none = Self(ownSends: 0) { 0 }

    public init(ownSends: Int, edits: @escaping @MainActor @Sendable () -> Int) {
        self.ownSends = ownSends
        self.edits = edits
    }
}

/// The scrolling feed, driven by messages alone (ruling F19): the main chat passes its conversation model's messages,
/// embedded chats and Workchat pass theirs. It follows the newest message while the reader is at the bottom.
public struct ChatFeedView: View {
    let messages: [ChatFeed.Message]
    let context: ChatFeedContext
    let reader: ChatReaderSignals
    /// The messages' parts from the last pass: a streaming update re-derives only the message it changed.
    @State private var partsCache = ChatMessagePartsCache()

    /// `reader` has no default: a chat whose composer is not wired would stop going to the reader's own send.
    public init(messages: [ChatFeed.Message], context: ChatFeedContext, reader: ChatReaderSignals) {
        self.messages = messages
        self.context = context
        self.reader = reader
    }

    public var body: some View {
        let rows = ChatFeedLayout.rows(messages: messages, actions: context.actions, cache: partsCache)
        let follow = follow
        ChatFollowingScroll(rows: rows, messages: messages, context: context, follow: follow, reader: reader)
            .modifier(ChatFeedBlankProbe(
                conversation: context.shownConversationID ?? messages.first?.id,
                itemsConversation: context.shownConversationID,
                messageCount: messages.count,
                follows: true, anchorsBottom: follow.anchorsBottom,
                compact: context.compact
            ))
            .modifier(ChatFeedQuoteSupport(onQuote: context.rowActions.quote))
            .modifier(ChatFeedMenuGate())
            .accessibilityIdentifier("chat.feed")
    }

    private var follow: ChatFeedFollow {
        if let follow = context.follow { return follow }
        var follow = ChatFeedFollow(conversationID: context.conversationID)
        follow.anchorsBottom = true
        return follow
    }
}

/// The feed's column in a `BottomUpScroll`: the rows' spacing and margins (which swap ends there), at most
/// `columnMaxWidth` wide and centred. The newest rows (`NewestRows`) stand outside the lazy stack of the older ones.
struct ChatFeedColumn<Newest: View, Older: View>: View {
    let context: ChatFeedContext
    /// There are rows for the lazy stack.
    let hasOlder: Bool
    /// Added under the newest row.
    var extraBottom: CGFloat = 0
    @ViewBuilder let newest: () -> Newest
    @ViewBuilder let older: () -> Older

    var body: some View {
        let spacing = context.compact ? Spacing.cozy : Spacing.large
        let margins = context.margins ?? EdgeInsets(
            top: context.compact ? Spacing.regular : Spacing.medium,
            leading: context.compact ? Spacing.cozy : Spacing.large,
            bottom: context.compact ? Spacing.regular : Spacing.medium,
            trailing: context.compact ? Spacing.cozy : Spacing.large
        )
        VStack(alignment: .leading, spacing: spacing) {
            newest()
            // An empty stack would still take its spacing.
            if hasOlder || context.hasEarlier || context.earlierLine != nil || context.header != nil {
                LazyVStack(alignment: .leading, spacing: spacing) { older() }
            }
        }
        .padding(EdgeInsets(top: margins.bottom + extraBottom, leading: margins.leading,
                            bottom: margins.top, trailing: margins.trailing))
        .frame(maxWidth: context.columnMaxWidth ?? .infinity)
        .frame(maxWidth: .infinity)
    }
}

/// The feed's rows with no scroll of their own: for a chat that sits inside its pane's own scroll view (an idea's
/// Discuss section, the tuning panel). `ChatFeedView` draws the same rows in its scroll view.
public struct ChatFeedRows: View {
    /// The rows `ChatFeedView` already built; nil builds them here, over this view's own parts cache.
    private let builtRows: [ChatFeedLayout.Row]?
    let messages: [ChatFeed.Message]
    let context: ChatFeedContext
    /// What to list. All but `all` list newest first and upside down, for a `BottomUpScroll`.
    enum Part {
        case all
        /// The newest rows, this many, and what stands below the messages.
        case newest(Int)
        /// The rows before those, and what stands above the messages.
        case older(than: Int)
    }

    private let part: Part
    private var newestFirst: Bool { if case .all = part { false } else { true } }
    private var isNewestPart: Bool { if case .newest = part { true } else { false } }
    @State private var partsCache = ChatMessagePartsCache()

    public init(messages: [ChatFeed.Message], context: ChatFeedContext) {
        self.part = .all
        self.builtRows = nil
        self.messages = messages
        self.context = context
    }

    init(rows: [ChatFeedLayout.Row], messages: [ChatFeed.Message], context: ChatFeedContext, part: Part) {
        self.part = part
        self.builtRows = rows
        self.messages = messages
        self.context = context
    }

    private var rows: [ChatFeedLayout.Row] {
        builtRows ?? ChatFeedLayout.rows(messages: messages, actions: context.actions, cache: partsCache)
    }

    public var body: some View {
        switch part {
        case .all:
            leadingItems
            messageRows(rows)
            trailingItems
        case let .newest(count):
            trailingItems
            messageRows(rows.suffix(count).reversed())
        case let .older(count):
            messageRows(rows.dropLast(count).reversed())
            leadingItems
        }
    }

    // Every item publishes its frame to the feed's blank probe (`chatFeedItemFrame`; only inside a ChatFeedView).

    /// Above the messages.
    @ViewBuilder private var leadingItems: some View {
        if newestFirst {
            headerItem
            earlierItem
        } else {
            earlierItem
            headerItem
        }
    }

    @ViewBuilder private var earlierItem: some View {
        if context.hasEarlier {
            item(SystemRow(kind: .earlier(onLoad: context.rowActions.loadEarlier)))
        } else if let line = context.earlierLine {
            item(SystemRow(kind: .line(line)))
        }
    }

    @ViewBuilder private var headerItem: some View {
        if let header = context.header { items(header) }
    }

    @ViewBuilder private func framedRow(_ row: ChatFeedLayout.Row) -> some View {
        if case let .message(message, _) = row, let framed = context.messageFrame?(message, AnyView(rowView(row))) {
            framed
        } else {
            rowView(row)
        }
    }

    private func messageRows(_ rows: [ChatFeedLayout.Row]) -> some View {
        // One view per row: a ForEach element that yields a varying number of views makes the lazy stack build and
        // measure rows off screen on every scroll step (about 30% of the feed's scroll cost).
        ForEach(rows) { row in
            VStack(alignment: .leading, spacing: context.compact ? Spacing.cozy : Spacing.large) {
                if case let .message(message, _) = row, let heading = context.messageHeader?(message) {
                    heading
                }
                framedRow(row)
                if case let .message(_, parts) = row, let approveAll = context.partActions.approvals.approveAll,
                   let turn = ApproveAllRow.turn(of: approvalActions(parts)) {
                    ApproveAllRow(turnID: turn, approveAll: approveAll)
                }
                if case let .message(message, _) = row, let accessory = context.messageAccessory?(message) {
                    accessory
                }
            }
            .bottomUpItem(newestFirst, name: row.id)
            .id(row.id)
            .chatFeedItemFrame(of: context.shownConversationID)
        }
    }

    /// Below the messages.
    @ViewBuilder private var trailingItems: some View {
        if newestFirst {
            noticeItem
            staleItem
            footerItem
            provisionalItem
            waitingItems(context.waiting.reversed())
        } else {
            waitingItems(context.waiting)
            provisionalItem
            footerItem
            staleItem
            noticeItem
        }
    }

    @ViewBuilder private var provisionalItem: some View {
        if let provisional = context.provisional {
            item(ChatProvisionalBubble(text: provisional.turn.text, caption: provisional.caption,
                                       context: partContext(Self.pendingMessage(provisional.turn.text)))
                .id(ChatProvisionalBubble.rowID))
        }
    }

    private func waitingItems(_ waiting: [ChatFeedWaiting]) -> some View {
        ForEach(waiting) { message in
            item(ChatProvisionalBubble(text: message.text, caption: message.caption, line: message.line,
                                       action: message.action, context: partContext(Self.pendingMessage(message.text))))
        }
    }

    @ViewBuilder private var footerItem: some View {
        if let footer = context.footer { items(footer, firstName: context.liveReplyName) }
    }

    @ViewBuilder private var staleItem: some View {
        if let staleLine = context.staleLine { item(SystemRow(kind: .line(staleLine))) }
    }

    @ViewBuilder private var noticeItem: some View {
        if let notice = context.notice { item(SystemRow(kind: .notice(notice))) }
    }

    private func item(_ view: some View, name: String? = nil) -> some View {
        view.bottomUpItem(newestFirst, name: name, isBelowRows: isNewestPart).chatFeedItemFrame(of: context.shownConversationID)
    }

    /// A caller's header or footer may be several views: each is an item, and newest first they go in reverse.
    @ViewBuilder
    private func items(_ view: AnyView, firstName: String? = nil) -> some View {
        if newestFirst {
            BottomUpItems(content: view) { view, isFirst in item(view, name: isFirst ? firstName : nil) }
        } else {
            item(view)
        }
    }

    @ViewBuilder
    private func rowView(_ row: ChatFeedLayout.Row) -> some View {
        switch row {
        case let .message(message, _) where message.role == ChatMessageRow.systemRole:
            if let systemRow = context.systemRow {
                systemRow(message)
            } else {
                SystemRow(kind: .line(message.text))
            }
        case let .message(message, parts):
            messageRow(message, parts: parts)
        case .approvals(let actions):
            VStack(alignment: .leading, spacing: Spacing.regular) {
                ForEach(actions) { action in
                    ApprovalPartView(payload: ChatApprovalPayload(action: action),
                                     context: partContext(messages.last ?? Self.placeholder))
                }
            }
        }
    }

    /// The row of an owner's message or a reply.
    private func messageRow(_ message: ChatFeed.Message, parts: [ChatPart]) -> ChatMessageRow {
        let folded = ChatFeedLayout.fold(parts, of: message, services: context.partActions.approvals)
        return ChatMessageRow(message: message, parts: folded.parts, context: partContext(message, settled: folded.settled),
                              rowActions: context.rowActions,
                              isTurnRunning: context.locksControls, caption: context.caption?(message),
                              captionView: context.captionView?(message), ownerHeader: context.ownerHeader?(message),
                              isLast: message.id == (context.lastMessageID ?? messages.last?.id))
    }

    /// The row of the message with this id as it is now, for the open menu; nil when the message is gone.
    func messageRow(id: Int64) -> ChatMessageRow? {
        messages.first { $0.id == id }.map { messageRow($0, parts: ChatMessageParts.parts(for: $0)) }
    }

    /// The one reply of `messages` that may show "Thinking…": the newest message, an assistant reply that follows the
    /// last owner message, while a turn runs and is not waiting for a slot. A reply before the owner's latest message
    /// (a stopped one) never; none when the live reply is drawn outside `messages` (`liveOutsideID` names a message
    /// not in them). Messages carry no turn id, so position decides. Pure.
    static func thinkingMessageID(
        messages: [ChatFeed.Message],
        isTurnRunning: Bool,
        isWaitingForSlot: Bool,
        liveOutsideID: Int64?
    ) -> Int64? {
        guard isTurnRunning, !isWaitingForSlot, let newest = messages.last, newest.role == "assistant" else { return nil }
        if let liveOutsideID, liveOutsideID != newest.id { return nil }
        return newest.id
    }

    func partContext(_ message: ChatFeed.Message, settled: [ChatFeedLayout.SettledAction] = []) -> ChatPartContext {
        var partContext = ChatPartContext(
            message: message,
            provider: context.provider,
            artifacts: context.artifacts,
            isAnswerable: ChatFeedLayout.isAnswerable(message.id, in: messages, isTurnRunning: context.locksControls),
            answerText: ChatFeedLayout.ownerReply(after: message.id, in: messages),
            runningTurnID: context.runningTurnID,
            actions: context.partActions,
            agentTextHighlighting: context.agentTextHighlighting
        )
        partContext.settledActions = settled
        let thinkingID = Self.thinkingMessageID(messages: messages, isTurnRunning: context.isTurnRunning,
                                                isWaitingForSlot: context.isWaitingForSlot,
                                                liveOutsideID: context.lastMessageID)
        partContext.isTurnRunning = message.id == thinkingID
        return partContext
    }

    /// A reply's approval parts as the cards draw them (the screen's row, else the payload).
    private func approvalActions(_ parts: [ChatPart]) -> [ChatAgentAction] {
        let services = context.partActions.approvals
        return parts.compactMap { part in
            guard part.kind == ChatPartKind.approval,
                  let payload = try? part.decodePayload(ChatApprovalPayload.self) else { return nil }
            return services.resolve?(payload) ?? ChatAgentAction(payload: payload)
        }
    }

    private static let placeholder = ChatFeed.Message(id: 0, role: "assistant", text: "", createdAt: .distantPast)

    /// A send with no row yet as a message, for its text part's context only (never put in `messages`; the context
    /// reads no date).
    private static func pendingMessage(_ text: String) -> ChatFeed.Message {
        ChatFeed.Message(id: 0, role: "user", text: text, createdAt: .distantPast)
    }
}
