#if os(macOS)
import AppKit

/// Text macOS is still composing (dictation, an input method) is in the field but not in its binding.
public enum ComposedText {
    /// Call before a button or a window shortcut takes a field's text: a click leaves the field focused and composing,
    /// so its binding lacks the phrase. The phrase becomes ordinary text and the field writes its binding; read the
    /// text after this call, not from what the view's `body` captured. SwiftUI's own `TextEditor` needs `commit(then:)`.
    @MainActor
    public static func commit() {
        focusedTextViews.forEach { $0.endComposition() }
    }

    /// The same for a SwiftUI `TextEditor`: inside a button's action it writes nothing to its binding and drops the
    /// phrase, so the phrase becomes text on the next main-loop turn, and `work` reads the binding then. With nothing
    /// composed, `work` runs at once. A second press before that turn is dropped: the first has not yet marked its
    /// view as busy.
    @MainActor
    public static func commit(then work: @escaping @MainActor () -> Void) {
        guard focusedTextViews.contains(where: { $0.hasMarkedText() }) else { return work() }
        guard !isWaiting else { return }
        isWaiting = true
        DispatchQueue.main.async {
            isWaiting = false
            commit()
            work()
        }
    }

    @MainActor private static var isWaiting = false

    @MainActor private static var focusedTextViews: [NSTextView] {
        NSApplication.shared.windows.compactMap { $0.firstResponder as? NSTextView }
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
