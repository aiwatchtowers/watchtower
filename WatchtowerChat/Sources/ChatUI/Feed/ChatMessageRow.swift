import ChatWire
import SwiftUI
import WatchtowerChatText
import WatchtowerDesign

/// One message: the owner's as a bubble on the right, a reply as its parts in reading order, with the row's actions
/// (copy, regenerate, edit, the branch switcher) under it.
public struct ChatMessageRow: View {
    static let copyLabel = "Copy"
    static let regenerateLabel = "Regenerate"
    static let editLabel = "Edit"
    /// The role of a line that is neither the owner's nor an answer (Workchat's notices, subagent markers and
    /// Watchtower's own lines): `ChatFeedContext.systemRow` draws it.
    public static let systemRole = "system"

    let message: ChatFeed.Message
    let parts: [ChatPart]
    let context: ChatPartContext
    let rowActions: ChatRowActions
    let isTurnRunning: Bool
    let caption: String?
    let captionView: AnyView?
    let ownerHeader: AnyView?
    let isLast: Bool
    @Environment(\.chatUIStyle) private var style
    @Environment(\.chatMessageMenu) private var menu
    @State private var hovering = false

    /// `caption` is a line after the actions; `captionView` draws it instead (the Mac's Workchat); `ownerHeader` sits
    /// in the owner's bubble over the text (an ask answer's ask); `isLast` keeps a hover-only actions row visible.
    public init(
        message: ChatFeed.Message,
        parts: [ChatPart],
        context: ChatPartContext,
        rowActions: ChatRowActions,
        isTurnRunning: Bool,
        caption: String? = nil,
        captionView: AnyView? = nil,
        ownerHeader: AnyView? = nil,
        isLast: Bool = false
    ) {
        self.message = message
        self.parts = parts
        self.context = context
        self.rowActions = rowActions
        self.isTurnRunning = isTurnRunning
        self.caption = caption
        self.captionView = captionView
        self.ownerHeader = ownerHeader
        self.isLast = isLast
    }

    private var isOwner: Bool { message.role == "user" }

    public var body: some View {
        VStack(alignment: isOwner ? .trailing : .leading, spacing: style.rowSpacing) {
            // The id is each child's, not the stack's: a stack's id takes the place of the version line's own.
            Group {
                Group {
                    if isOwner {
                        ownerBubble.chatPressTarget(nil, id: Self.ownPieceID)
                    } else {
                        reply
                    }
                }
                .modifier(ChatRowPress(action: pressAction))
                if pressAction == nil || isBlank {
                    actionsRow
                        .opacity(!style.actionsOnHover || hovering || isLast ? 1 : 0)
                }
            }
            .accessibilityIdentifier("chat.message.\(message.id)")
            if pressAction != nil, !isBlank {
                menuRowLine
            }
        }
        .frame(maxWidth: .infinity, alignment: isOwner ? .trailing : .leading)
        .onHover { hovering = $0 }
    }

    private var reply: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            ForEach(ChatReplyPieces.split(replyParts, context: context)) { piece in
                if Self.reactsOnTitle(piece) {
                    pieceView(piece)
                } else {
                    pieceView(piece).chatPressTarget(nil, id: piece.id)
                }
            }
            ForEach(Self.editedCards(of: message).map { (Self.editedCardID($0), $0) }, id: \.0) { id, artifact in
                editedCard(artifact).chatPressTarget(nil, id: Self.editedPieceID(id))
            }
            if Self.showsThinking(status: message.status, parts: parts, isTurnRunning: context.isTurnRunning,
                                  role: message.role) {
                HStack(spacing: Spacing.small) {
                    ProgressView().controlSize(.small)
                    Text("Thinking…").foregroundStyle(.secondary)
                }
                .accessibilityElement(children: .combine)
            }
        }
    }

    /// A reply with no part yet shows "Thinking…": a `pending` one always, a `partial` one (the engine's running reply)
    /// while its turn runs; a stopped empty reply shows nothing. Never an owner's message. Pure.
    static func showsThinking(status: String, parts: [ChatPart], isTurnRunning: Bool, role: String = "assistant") -> Bool {
        guard role != "user", parts.isEmpty else { return false }
        return ChatConversationModel.isBeingWritten(status: status, isTurnRunning: isTurnRunning)
    }

    /// The artifacts this reply changed in passages, each a card after its parts. Never on an owner's message. Pure.
    static func editedCards(of message: ChatFeed.Message) -> [ChatFeed.EditedArtifact] {
        message.role == "user" ? [] : message.editedArtifacts
    }

    /// A card's identity in its message: the version it speaks of, not what is said of it (a further passage changes the
    /// card in place).
    static func editedCardID(_ artifact: ChatFeed.EditedArtifact) -> String {
        "\(artifact.key)#\(artifact.version)"
    }

    /// A reply that draws nothing at all (stopped before its first part): there is nothing to press, so its actions
    /// stay under it also where they are in the menu (`ChatUIStyle.actionsInMenu`). Pure.
    static func isBlank(_ message: ChatFeed.Message, parts: [ChatPart], isTurnRunning: Bool) -> Bool {
        message.role != "user" && parts.isEmpty && editedCards(of: message).isEmpty
            && !showsThinking(status: message.status, parts: parts, isTurnRunning: isTurnRunning, role: message.role)
    }

    private var isBlank: Bool { Self.isBlank(message, parts: parts, isTurnRunning: context.isTurnRunning) }

    private var isStopped: Bool {
        Self.isStopped(status: message.status, isReplyRunning: context.isTurnRunning, isTurnRunning: isTurnRunning)
    }

    /// A reply that did not reach its end and that no running turn writes. `isReplyRunning`: this one is being written;
    /// `isTurnRunning`: any turn runs, which a `pending` reply belongs to also where the screen draws its live line
    /// outside the feed. Pure.
    static func isStopped(status: String, isReplyRunning: Bool, isTurnRunning: Bool) -> Bool {
        guard status != ChatMessageStatus.complete, !isReplyRunning else { return false }
        return status != ChatMessageStatus.pending || !isTurnRunning
    }

    /// A stable identity per part, so a part keeps its view (and its state: a pending card's unsent edits) when an
    /// earlier card folds into the steps (`ChatFeedLayout.fold`): an approval part by its action's id, any other by its
    /// kind and its place among the parts of that kind. Pure.
    static func partIDs(_ parts: [ChatPart]) -> [String] {
        var seen: [String: Int] = [:]
        return parts.map { part in
            if part.kind == ChatPartKind.approval, let payload = try? part.decodePayload(ChatApprovalPayload.self) {
                return "a\(payload.id)"
            }
            let index = seen[part.kind, default: 0]
            seen[part.kind] = index + 1
            return "\(part.kind)#\(index)"
        }
    }

    /// The reply's parts in drawing order: the steps first where the style asks for it.
    private var replyParts: [ChatPart] {
        guard style.stepsFirst else { return parts }
        return parts.filter { $0.kind == ChatPartKind.steps } + parts.filter { $0.kind != ChatPartKind.steps }
    }

    private func pieceView(_ piece: ChatReplyPiece) -> AnyView {
        let view = drawn(piece, style: style)
        guard piece.kind == .bubble, style.stepsFirst else { return view }
        return AnyView(view.bottomUpBubble(row: ChatFeedLayout.rowID(message.id), piece: piece.id))
    }

    private func drawn(_ piece: ChatReplyPiece, style: any ChatUIStyle) -> AnyView {
        piece.kind == .bubble ? style.replyBubble(piece.view) : piece.view
    }

    private func editedCard(_ artifact: ChatFeed.EditedArtifact) -> EditedArtifactCard {
        EditedArtifactCard(artifact: artifact, stopped: isStopped, context: context)
    }

    private var ownerBubble: ChatOwnerMessageBubble {
        ChatOwnerMessageBubble(message: message, parts: parts, context: context, header: ownerHeader)
    }

    /// What a row's actions line shows.
    enum ActionsShown: Equatable { case none, all, switcherOnly, rerun }

    /// A row's actions show once it is no longer pending. A look that keeps the full line for complete replies
    /// (`actionsOnCompleteRepliesOnly`, the Mac's embedded chats) gives a failed or stopped reply its rerun line: the
    /// version switcher when it has siblings and Regenerate while no turn runs (a regenerate that failed is a version
    /// too, and a failed reply on an older version has no Retry: only the chat's newest does, #3014 D7b); a look
    /// without Regenerate, or a turn running, leaves it the switcher alone. A pending reply there shows only the
    /// switcher. A look that shows actions on every reply is unchanged.
    static func actionsShown(
        status: String,
        isOwner: Bool,
        completeOnly: Bool,
        hasSiblings: Bool,
        canRegenerate: Bool = false
    ) -> ActionsShown {
        if status != ChatMessageStatus.pending, isOwner || !completeOnly || status == ChatMessageStatus.complete {
            return .all
        }
        if canRegenerate, status == ChatMessageStatus.error || status == ChatMessageStatus.partial { return .rerun }
        return completeOnly && hasSiblings ? .switcherOnly : .none
    }

    /// A turn stopped by the provider's quota is never rerun (Retry, Continue or Regenerate): a resend could run its
    /// actions again on the reserve provider (provider-fallback's no-replay contract). Its switcher stays.
    static func isQuotaStopped(_ errorCode: String?) -> Bool { errorCode == "quota_exhausted" }

    /// What the row of `message` shows on its actions line: Regenerate only while no turn runs, the look allows it and
    /// the reply was not stopped by the quota (`isQuotaStopped`).
    static func actionsShown(
        for message: ChatFeed.Message,
        completeOnly: Bool,
        isTurnRunning: Bool,
        allowsRegenerate: Bool
    ) -> ActionsShown {
        actionsShown(status: message.status, isOwner: message.role == "user", completeOnly: completeOnly,
                     hasSiblings: message.siblings.count > 1,
                     canRegenerate: !isTurnRunning && allowsRegenerate && !isQuotaStopped(message.errorCode))
    }

    @ViewBuilder private var actionsRow: some View {
        switch Self.actionsShown(for: message, completeOnly: style.actionsOnCompleteRepliesOnly,
                                 isTurnRunning: isTurnRunning, allowsRegenerate: rowActions.allowsRegenerate) {
        case .none:
            EmptyView()
        case .switcherOnly:
            branchSwitcher
                .font(.caption)
                .foregroundStyle(.secondary)
        case .rerun:
            HStack(spacing: style.actionsSpacing) {
                if message.siblings.count > 1 {
                    branchSwitcher
                }
                style.secondaryButton(Self.regenerateLabel) { rowActions.regenerate(message.id) }
            }
            .font(.caption)
            .foregroundStyle(.secondary)
        case .all:
            HStack(spacing: style.actionsSpacing) {
                if message.siblings.count > 1 {
                    branchSwitcher
                }
                if rowActions.allowsCopy {
                    style.copyButton {
                        rowActions.copy(isOwner ? ChatOwnerText.displayParts(message.text).body : ChatQuestionParser.readableText(message.text))
                    }
                }
                if !isOwner, let quote = rowActions.quote {
                    ChatQuoteRowAction(text: message.text, onQuote: quote)
                }
                if !isTurnRunning {
                    if isOwner, rowActions.allowsEdit, rowActions.canEdit?(message) ?? true {
                        style.secondaryButton(Self.editLabel) { rowActions.edit(message) }
                    } else if !isOwner, rowActions.allowsRegenerate, rowActions.canRegenerate?(message) ?? true {
                        style.secondaryButton(Self.regenerateLabel) { rowActions.regenerate(message.id) }
                    }
                }
                captionLine
            }
            .font(.caption)
            .foregroundStyle(.secondary)
        }
    }

    /// The siblings' ids map the switcher's index to the message to select; without them (an older Mac's page)
    /// both arrows are off, as before.
    private var branchSwitcher: some View {
        let siblings = message.siblings
        let hasIDs = siblings.ids.count == siblings.count
        return ChatBranchSwitcher(index: siblings.index, count: siblings.count, isDisabled: isTurnRunning || !hasIDs) {
            rowActions.selectBranch(siblings.ids[$0 - 1])
        }
    }

    // MARK: - The menu on a long press

    /// The own message is one piece: its words, files and chips share a bubble.
    static let ownPieceID = "own"

    static func editedPieceID(_ cardID: String) -> String { "edited:\(cardID)" }

    /// A question, an approval and "Worked" have touches of their own (fields, options, buttons): only their titles open
    /// the menu, each with its own target. One this build cannot read is a plain fallback card, a target like any other.
    static func reactsOnTitle(_ piece: ChatReplyPiece) -> Bool {
        !piece.isFallback && [ChatPartKind.question, ChatPartKind.approval, ChatPartKind.steps].contains(piece.part.kind)
    }

    /// Nil: the actions are the row's buttons. A message without items keeps an empty action, so its views are not
    /// rebuilt when it gets some.
    private var pressAction: ChatPressAction? {
        guard style.actionsInMenu, let menu else { return nil }
        let (message, rowActions, isTurnRunning) = (message, rowActions, isTurnRunning)
        let press: (String, String?, CGRect) -> Void = { menu.press(.init(messageID: message.id, pieceID: $0, title: $1, frame: $2)) }
        let perform: (ChatMessageMenuItem) -> Void = { item in
            _ = ChatMessageMenu.perform(item, messageID: message.id, messages: [message], rowActions: rowActions,
                                        isTurnRunning: isTurnRunning) { menu.passage = $0 }
        }
        return ChatPressAction(press: press, items: menuItems, perform: perform)
    }

    var menuItems: [ChatMessageMenuItem] {
        ChatMessageMenu.items(message: message, rowActions: rowActions, siblings: message.siblings, isTurnRunning: isTurnRunning)
    }

    /// The piece with this id as the row draws it, for the open menu, and whether it is a bubble or a card; nil when the
    /// message has no such piece now.
    func piece(_ id: String, style: any ChatUIStyle) -> (view: AnyView, kind: ChatReplyPiece.Kind)? {
        if isOwner { return id == Self.ownPieceID ? (AnyView(ownerBubble), .bubble) : nil }
        if let artifact = Self.editedCards(of: message).first(where: { Self.editedPieceID(Self.editedCardID($0)) == id }) {
            return (AnyView(editedCard(artifact)), .page)
        }
        guard let piece = ChatReplyPieces.split(parts, context: context).first(where: { $0.id == id }) else { return nil }
        return (drawn(piece, style: style), piece.kind)
    }

    /// "Version 2 of 2"; nil for a message with one version.
    static func versionLine(_ siblings: ChatFeed.Siblings) -> String? {
        siblings.count > 1 ? "Version \(siblings.index) of \(siblings.count)" : nil
    }

    /// Under a message whose actions are in the menu: which version it is, and the caption.
    @ViewBuilder private var menuRowLine: some View {
        let version = Self.versionLine(message.siblings)
        if message.status != ChatMessageStatus.pending, version != nil || captionView != nil || caption != nil {
            HStack(spacing: style.actionsSpacing) {
                if let version {
                    Text(version).accessibilityIdentifier("chat.message.version")
                }
                captionLine
            }
            .font(.caption)
            .foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private var captionLine: some View {
        if let captionView {
            captionView
        } else if let caption {
            Text(caption).font(.caption2).foregroundStyle(.tertiary)
        }
    }
}

/// The row's press action over its pieces, whose text then cannot be selected: a long press opens the menu.
private struct ChatRowPress: ViewModifier {
    let action: ChatPressAction?

    func body(content: Content) -> some View {
        content
            .transformEnvironment(\.chatPressAction) { if let action { $0 = action } }
            .transformEnvironment(\.chatTextSelectable) { if action != nil { $0 = false } }
    }
}
