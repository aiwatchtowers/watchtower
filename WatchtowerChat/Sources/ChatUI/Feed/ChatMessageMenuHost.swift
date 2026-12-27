import ChatWire
import SwiftUI

private struct ChatMessageMenuKey: EnvironmentKey {
    static let defaultValue: ChatMessageMenuModel? = nil
}

extension EnvironmentValues {
    /// The menu of the screen's messages; nil without a host, and then a row keeps its buttons.
    var chatMessageMenu: ChatMessageMenuModel? {
        get { self[ChatMessageMenuKey.self] }
        set { self[ChatMessageMenuKey.self] = newValue }
    }
}

extension View {
    /// Shows the menu of a long-pressed message over this view, which holds the feed and its composer. `messages` and
    /// `context` are the feed's own. It does nothing where the style keeps the actions in the row
    /// (`ChatUIStyle.actionsInMenu`).
    public func chatMessageMenuHost(messages: [ChatFeed.Message], context: ChatFeedContext) -> some View {
        modifier(ChatMessageMenuHost(messages: messages, context: context))
    }
}

private struct ChatMessageMenuHost: ViewModifier {
    let messages: [ChatFeed.Message]
    let context: ChatFeedContext
    @State private var menu = ChatMessageMenuModel()
    @Environment(\.chatUIStyle) private var style

    func body(content: Content) -> some View {
        if style.actionsInMenu {
            let open = open
            content
                .environment(\.chatMessageMenu, menu)
                .onGeometryChange(for: CGSize.self) { $0.size } action: { menu.sizeChanged($0) }
                .overlay {
                    if let open {
                        ChatMessageMenuLayer(lifted: open.lifted, piece: open.piece, inset: open.inset, label: open.label,
                                             items: open.items, isOwner: open.isOwner, onClose: menu.close, onChoose: choose)
                    }
                }
                .onChange(of: messages.map(\.id)) { menu.messagesChanged(messages) }
                // The message is here, but what was pressed or every item is not.
                .onChange(of: menu.lifted != nil && open == nil) { _, isLost in if isLost { menu.close() } }
                // Another screen came over the chat.
                .onDisappear { menu.close() }
                .chatPassageSheet(text: Binding(get: { menu.passage }, set: { menu.passage = $0 })) { quote in
                    context.rowActions.quote?(quote)
                }
        } else {
            content
        }
    }

    private struct Open {
        let lifted: ChatMessageMenuModel.Lifted
        let piece: AnyView
        let inset: CGFloat
        let label: String
        let items: [ChatMessageMenuItem]
        let isOwner: Bool
    }

    /// The open menu over the message as it is now.
    private var open: Open? {
        guard let lifted = menu.lifted,
              let row = ChatFeedRows(messages: messages, context: context).messageRow(id: lifted.messageID),
              let piece = lifted.title.map({ (view: style.replyBubble(AnyView(Text($0))), kind: .bubble) })
                ?? row.piece(lifted.pieceID, style: style)
        else { return nil }
        let items = row.menuItems
        guard !items.isEmpty else { return nil }
        return Open(lifted: lifted, piece: piece.view, inset: piece.kind == .bubble ? style.bubbleInset : 0,
                    label: lifted.title ?? ChatMessageMenu.copyText(row.message), items: items, isOwner: row.message.role == "user")
    }

    /// The menu is closed first: what the choice opens (the passage sheet) must not find it there.
    private func choose(_ item: ChatMessageMenuItem) {
        guard let id = menu.lifted?.messageID else { return }
        menu.close()
        _ = ChatMessageMenu.perform(item, messageID: id, messages: messages, rowActions: context.rowActions,
                                    isTurnRunning: context.locksControls) { menu.passage = $0 }
    }
}

/// The feed under an open menu takes no touch and opens no link. It is not switched off as a whole: a card's text field
/// would lose its focus, the keyboard would go, the screen would change its size and the menu would close at once. The
/// press target switches off its own controls (`chatOffUnderMenu`).
struct ChatFeedMenuGate: ViewModifier {
    private static let opensNothing = OpenURLAction { _ in .handled }
    @Environment(\.chatMessageMenu) private var menu

    func body(content: Content) -> some View {
        let isUp = menu?.lifted != nil
        content
            .allowsHitTesting(!isUp)
            .transformEnvironment(\.openURL) { if isUp { $0 = Self.opensNothing } }
    }
}

extension View {
    /// Switches the view's controls off while the menu is up, so the lift of the finger that opened it presses nothing.
    func chatOffUnderMenu() -> some View {
        modifier(ChatOffUnderMenu())
    }
}

private struct ChatOffUnderMenu: ViewModifier {
    @Environment(\.chatMessageMenu) private var menu

    func body(content: Content) -> some View {
        content.disabled(menu?.lifted != nil)
    }
}
