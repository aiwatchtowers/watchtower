import SwiftUI

/// What a long press on a piece of the message does, and the same menu as VoiceOver's actions. The row sets it; a view
/// under no action has no press target and no such actions.
struct ChatPressAction {
    /// The piece's id, its title when only the title is lifted, and its frame in the global space.
    let press: (_ pieceID: String, _ title: String?, _ frame: CGRect) -> Void
    let items: [ChatMessageMenuItem]
    let perform: (ChatMessageMenuItem) -> Void
}

/// A press target as it is drawn now: what a press on it reports.
struct ChatPressPlace: Equatable {
    let id: String
    let title: String?
    let frame: CGRect
}

private struct ChatPressActionKey: EnvironmentKey {
    static let defaultValue: ChatPressAction? = nil
}

private struct ChatTextSelectableKey: EnvironmentKey {
    static let defaultValue = true
}

private struct ChatPressPlacedKey: EnvironmentKey {
    static let defaultValue: ((ChatPressPlace) -> Void)? = nil
}

private struct ChatSelectionDrawnKey: EnvironmentKey {
    static let defaultValue: ((Bool) -> Void)? = nil
}

extension EnvironmentValues {
    /// Nil (the default): no press targets and no VoiceOver menu actions.
    var chatPressAction: ChatPressAction? {
        get { self[ChatPressActionKey.self] }
        set { self[ChatPressActionKey.self] = newValue }
    }

    /// Whether the text of a message can be selected in place. False where a long press opens the menu.
    var chatTextSelectable: Bool {
        get { self[ChatTextSelectableKey.self] }
        set { self[ChatTextSelectableKey.self] = newValue }
    }

    /// Told where each press target stands, when it is drawn and when it moves (tests).
    var chatPressPlaced: ((ChatPressPlace) -> Void)? {
        get { self[ChatPressPlacedKey.self] }
        set { self[ChatPressPlacedKey.self] = newValue }
    }

    /// Told by each `chatSelectableText` whether it is drawn selectable (tests).
    var chatSelectionDrawn: ((Bool) -> Void)? {
        get { self[ChatSelectionDrawnKey.self] }
        set { self[ChatSelectionDrawnKey.self] = newValue }
    }
}

extension View {
    /// A long press on the view reports `id`, `title` and the view's frame to `chatPressAction`; with a title the view
    /// has the menu's VoiceOver actions too. Without an action, or with no items, the view is as it is. A title in a
    /// button passes the button's own `tap`: a gesture on a label takes the touch from the button around it.
    func chatPressTarget(_ title: String?, id: String, tap: (() -> Void)? = nil) -> some View {
        modifier(ChatPressTargetModifier(title: title, id: id, tap: tap))
    }

    /// The menu's items as named VoiceOver actions of a text; without an action the view is as it is.
    func chatVoiceOverActions() -> some View {
        modifier(ChatVoiceOverActionsModifier())
    }

    /// Text selection where `chatTextSelectable` allows it.
    func chatSelectableText() -> some View {
        modifier(ChatSelectableTextModifier())
    }
}

private struct ChatPressTargetModifier: ViewModifier {
    /// The frame, held outside the view's state: it changes on every step of a scroll, and nothing is drawn from it.
    @MainActor
    private final class Place {
        var frame = CGRect.zero
    }

    /// As long as the system's own context menu.
    private static let pressDuration = 0.4

    let title: String?
    let id: String
    let tap: (() -> Void)?
    @State private var place = Place()
    @Environment(\.chatPressAction) private var action
    @Environment(\.chatPressPlaced) private var placed

    func body(content: Content) -> some View {
        if let action, !action.items.isEmpty {
            target(content, action)
        } else {
            content
        }
    }

    @ViewBuilder
    private func target(_ content: Content, _ action: ChatPressAction) -> some View {
        let pressable = content
            .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { frame in
                place.frame = frame
                placed?(ChatPressPlace(id: id, title: title, frame: frame))
            }
            // One or the other, so the lift that ends a long press is no tap.
            .simultaneousGesture(
                LongPressGesture(minimumDuration: Self.pressDuration)
                    .onEnded { _ in action.press(id, title, place.frame) }
                    .exclusively(before: TapGesture().onEnded { tap?() })
            )
        if title == nil {
            pressable
        } else {
            pressable.chatVoiceOverActions()
        }
    }
}

private struct ChatVoiceOverActionsModifier: ViewModifier {
    @Environment(\.chatPressAction) private var action

    func body(content: Content) -> some View {
        if let action, !action.items.isEmpty {
            content.accessibilityActions {
                ForEach(action.items, id: \.self) { item in
                    Button(item.title) { action.perform(item) }
                }
            }
        } else {
            content
        }
    }
}

private struct ChatSelectableTextModifier: ViewModifier {
    @Environment(\.chatTextSelectable) private var selectable
    @Environment(\.chatSelectionDrawn) private var drawn

    func body(content: Content) -> some View {
        // Two types, so a branch.
        if selectable {
            content.textSelection(.enabled).onAppear { drawn?(true) }
        } else {
            content.textSelection(.disabled).onAppear { drawn?(false) }
        }
    }
}
