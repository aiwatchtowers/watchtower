#if os(macOS)
import AppKit

/// Text macOS is still composing (dictation, an input method) is in the field but not in its binding.
public enum ComposedText {
    /// Call before a button or a window shortcut takes a field's text: a click leaves the field focused and composing,
    /// so its binding lacks the phrase. The phrase becomes ordinary text and the field writes its binding; read the
    /// text after this call, not from what the view's `body` captured.
    @MainActor
    public static func commit() {
        for window in NSApplication.shared.windows {
            (window.firstResponder as? NSTextView)?.endComposition()
        }
    }
}

extension NSTextView {
    /// Ends the composition on both sides: macOS forgets it, the text stays as ordinary text.
    public func endComposition() {
        guard hasMarkedText() else { return }
        inputContext?.discardMarkedText()
        unmarkText()
    }
}
#endif
