import AppKit
import SwiftUI

/// Behind a pane, in its background: tells `PaneKeyboard` where the pane is.
struct PaneKeyboardProbe: NSViewRepresentable {
    let keyboard: PaneKeyboard

    func makeNSView(context: Context) -> NSView {
        let view = NSView()
        keyboard.pane = view
        return view
    }

    func updateNSView(_ view: NSView, context: Context) { keyboard.pane = view }
}

/// Who has the keyboard while a pane closes. The check is by place, as in
/// `WorkchatFocusProbe`: the text of a closing pane has it until the pane is
/// gone, and that is no reason to leave it there.
@MainActor
final class PaneKeyboard {
    fileprivate(set) weak var pane: NSView?

    /// The owner types in `window` at a text that is not in the pane.
    func isInATextOutsideThePane(in window: NSWindow) -> Bool {
        guard let holder = window.firstResponder as? NSView, holder is NSTextInputClient else { return false }
        if let text = holder as? NSText, !text.isEditable { return false }
        // The view that hosts all of SwiftUI can take text input too, but it
        // has the keyboard for buttons and lists.
        if holder === window.contentView || pane?.isDescendant(of: holder) == true { return false }
        guard let pane, pane.window === window else { return true }
        let place = holder.convert(holder.visibleRect, to: nil)
        return !pane.convert(pane.bounds, to: nil).contains(CGPoint(x: place.midX, y: place.midY))
    }
}
