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
    @State private var hovering = false
    /// The menu's "Ask about this" opened the passage picker (`rowActions.inMenu`).
    @State private var pickingQuote = false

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
            menued {
                if isOwner {
                    ownerBubble
                } else {
                    VStack(alignment: .leading, spacing: Spacing.regular) {
                        let reply = replyParts
                        ForEach(Array(zip(Self.partIDs(reply), reply)), id: \.0) { _, part in
                            ChatPartRegistry.view(for: part, context: context)
                        }
                        ForEach(Self.editedCards(of: message).map { (Self.editedCardID($0), $0) }, id: \.0) { _, artifact in
                            EditedArtifactCard(artifact: artifact, stopped: isStopped, context: context)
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
            }
            actionsRow
                .opacity(!style.actionsOnHover || hovering || isLast ? 1 : 0)
        }
        .frame(maxWidth: .infinity, alignment: isOwner ? .trailing : .leading)
        .onHover { hovering = $0 }
        .accessibilityIdentifier("chat.message.\(message.id)")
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
    /// stay under it also where they are `inMenu`. Pure.
    static func isBlank(_ message: ChatFeed.Message, parts: [ChatPart], isTurnRunning: Bool) -> Bool {
        message.role != "user" && parts.isEmpty && editedCards(of: message).isEmpty
            && !showsThinking(status: message.status, parts: parts, isTurnRunning: isTurnRunning, role: message.role)
    }

    private var actionsInMenu: Bool {
        rowActions.inMenu && !Self.isBlank(message, parts: parts, isTurnRunning: context.isTurnRunning)
    }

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

    /// The owner's own words: the stored text's skill and REFERENCED lines (the engine composes them) show as chips.
    private var owner: ChatOwnerTextParts { ChatOwnerText.displayParts(message.text) }

    private var ownerBubble: some View {
        let owner = owner
        let shown = (owner.body.isEmpty ? [] : [ChatMessageParts.textPart(owner.body, cut: false)])
            + parts.filter { $0.kind != ChatPartKind.text }
        let content = VStack(alignment: ownerHeader == nil ? .trailing : .leading, spacing: Spacing.small) {
            if let ownerHeader {
                ownerHeader
            }
            ForEach(Array(shown.enumerated()), id: \.offset) { _, part in
                ChatPartRegistry.view(for: part, context: context)
            }
            if owner.skill != nil || !owner.references.isEmpty {
                HStack(spacing: Spacing.compact) {
                    if let skill = owner.skill { style.chip("/\(skill)") }
                    ForEach(owner.references, id: \.token) { style.chip("@\($0.label)") }
                }
            }
        }
        return style.ownerBubble(AnyView(content))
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

    private var actionsShown: ActionsShown {
        Self.actionsShown(for: message, completeOnly: style.actionsOnCompleteRepliesOnly,
                          isTurnRunning: isTurnRunning, allowsRegenerate: rowActions.allowsRegenerate)
    }

    private var offersEdit: Bool {
        !isTurnRunning && isOwner && rowActions.allowsEdit && rowActions.canEdit?(message) ?? true
    }

    private var offersRegenerate: Bool {
        !isTurnRunning && !isOwner && rowActions.allowsRegenerate && rowActions.canRegenerate?(message) ?? true
    }

    private func copy() {
        rowActions.copy(isOwner ? owner.body : ChatQuestionParser.readableText(message.text))
    }

    /// The message with its actions on a long press where the row's actions are `inMenu`, and as VoiceOver's actions. A
    /// text selection takes the long press for itself, so it is off there.
    @ViewBuilder private func menued(@ViewBuilder _ content: () -> some View) -> some View {
        if actionsInMenu {
            content()
                .environment(\.chatTextSelectable, false)
                .contentShape(Rectangle())
                .contextMenu { if actionsShown == .all { menuActions } }
                .accessibilityActions { if actionsShown == .all { menuActions } }
                .modifier(ChatQuotePicker(isPresented: $pickingQuote, text: message.text, onQuote: rowActions.quote))
        } else {
            content()
        }
    }

    @ViewBuilder private var menuActions: some View {
        if rowActions.allowsCopy { Button(Self.copyLabel, systemImage: "doc.on.doc", action: copy) }
        if !isOwner, rowActions.quote != nil, let label = ChatQuotePicker.label {
            Button(label, systemImage: "text.quote") { pickingQuote = true }
        }
        if offersEdit { Button(Self.editLabel, systemImage: "pencil") { rowActions.edit(message) } }
        if offersRegenerate {
            Button(Self.regenerateLabel, systemImage: "arrow.clockwise") { rowActions.regenerate(message.id) }
        }
    }

    @ViewBuilder private var actionsRow: some View {
        switch actionsShown {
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
        case .all where actionsInMenu && message.siblings.count < 2 && captionView == nil && caption == nil:
            EmptyView()
        case .all:
            HStack(spacing: style.actionsSpacing) {
                if message.siblings.count > 1 {
                    branchSwitcher
                }
                if !actionsInMenu {
                    if rowActions.allowsCopy { style.copyButton(copy) }
                    if !isOwner, let quote = rowActions.quote {
                        ChatQuoteRowAction(text: message.text, onQuote: quote)
                    }
                    if offersEdit {
                        style.secondaryButton(Self.editLabel) { rowActions.edit(message) }
                    } else if offersRegenerate {
                        style.secondaryButton(Self.regenerateLabel) { rowActions.regenerate(message.id) }
                    }
                }
                if let captionView {
                    captionView
                } else if let caption {
                    Text(caption).font(.caption2).foregroundStyle(.tertiary)
                }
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
}

private struct ChatTextSelectableKey: EnvironmentKey {
    static let defaultValue = true
}

extension EnvironmentValues {
    /// Whether the phone's message text can be selected with a long press; off where the long press opens a menu.
    var chatTextSelectable: Bool {
        get { self[ChatTextSelectableKey.self] }
        set { self[ChatTextSelectableKey.self] = newValue }
    }
}
