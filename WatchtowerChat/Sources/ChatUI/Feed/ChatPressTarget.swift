import SwiftUI
import WatchtowerDesign

/// What a long press on a piece of the message does, and the same menu as VoiceOver's actions. The row sets it; a view
/// under no action has no press target and no such actions.
struct ChatPressAction {
    /// The piece's id, its title when only the title is lifted, and its frame in the global space.
    let press: (_ pieceID: String, _ title: String?, _ frame: CGRect) -> Void
    let items: [ChatMessageMenuItem]
    let perform: (ChatMessageMenuItem) -> Void
}

/// A press target as it is drawn now: what a press on it reports, and to what.
struct ChatPressPlace {
    let id: String
    let title: String?
    let frame: CGRect
    let action: ChatPressAction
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

    /// Told by each `chatSelectableText` which way it is drawn (tests). It says only that the text has the modifier and
    /// what the place allows: on the phone a selectable text looks the same as any other to a test. Unset, it adds nothing.
    var chatSelectionDrawn: ((Bool) -> Void)? {
        get { self[ChatSelectionDrawnKey.self] }
        set { self[ChatSelectionDrawnKey.self] = newValue }
    }
}

extension View {
    /// A long press on the view reports `id`, `title` and the view's frame to `chatPressAction`; with a title the view
    /// has the menu's VoiceOver actions too. Without an action the view is as it is; an action with no items takes no
    /// press. A title in a button passes the button's own `tap`: a gesture on a label takes the touch from the button
    /// around it. `fillsLine`: the title is the whole of its line, so a press beside it counts.
    func chatPressTarget(_ title: String?, id: String, fillsLine: Bool = false, tap: (() -> Void)? = nil) -> some View {
        modifier(ChatPressTargetModifier(title: title, id: id, fillsLine: fillsLine, tap: tap))
    }

    /// The long-press menu's items as named VoiceOver actions of a text, for a card that a `ChatUIStyle` draws itself.
    /// Where no menu is set the view is as it is.
    public func chatVoiceOverActions() -> some View {
        modifier(ChatVoiceOverActionsModifier())
    }

    /// Text that can be selected in place, except where a long press opens the message's menu. A card that a
    /// `ChatUIStyle` draws itself uses it in place of `.textSelection(.enabled)`.
    public func chatSelectableText() -> some View {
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
    let fillsLine: Bool
    let tap: (() -> Void)?
    @State private var place = Place()
    @Environment(\.chatPressAction) private var action
    @Environment(\.chatPressPlaced) private var placed

    // Branches only on what stays the same while a message is drawn: the items come when a reply ends, and a rebuilt
    // text would lose its sideways scroll and VoiceOver's focus.
    @ViewBuilder
    func body(content: Content) -> some View {
        if let action {
            if title == nil {
                target(content, action)
            } else {
                target(content, action).chatVoiceOverActions()
            }
        } else {
            content
        }
    }

    @ViewBuilder
    private func target(_ content: Content, _ action: ChatPressAction) -> some View {
        let shaped = content
            .chatOffUnderMenu()
            .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { frame in
                place.frame = frame
                placed?(ChatPressPlace(id: id, title: title, frame: frame, action: action))
            }
            .frame(maxWidth: fillsLine ? .infinity : nil, alignment: .leading)
            // The empty middle of a header takes a press too. A line that is a button is one small text: it takes one
            // in the gaps over and under it as well.
            .contentShape(PressShape(margin: tap == nil ? 0 : Spacing.small))
        let press = LongPressGesture(minimumDuration: Self.pressDuration)
            .onEnded { _ in action.press(id, title, place.frame) }
        // With no items the touch goes on to the button around the title.
        let mask: GestureMask = action.items.isEmpty ? .subviews : .all
        if let tap {
            // One or the other, so the lift that ends a long press is no tap.
            shaped.simultaneousGesture(press.exclusively(before: TapGesture().onEnded(tap)), including: mask)
        } else {
            shaped.simultaneousGesture(press, including: mask)
        }
    }
}

/// The view's bounds and `margin` over and under them.
private struct PressShape: Shape {
    let margin: CGFloat

    func path(in rect: CGRect) -> Path { Path(rect.insetBy(dx: 0, dy: -margin)) }
}

private struct ChatVoiceOverActionsModifier: ViewModifier {
    @Environment(\.chatPressAction) private var action

    // As the press target: no branch on the items.
    func body(content: Content) -> some View {
        if let action {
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
            reporting(content.textSelection(.enabled), true)
        } else {
            reporting(content.textSelection(.disabled), false)
        }
    }

    @ViewBuilder
    private func reporting(_ text: some View, _ isSelectable: Bool) -> some View {
        if let drawn {
            text.onAppear { drawn(isSelectable) }
        } else {
            text
        }
    }
}
