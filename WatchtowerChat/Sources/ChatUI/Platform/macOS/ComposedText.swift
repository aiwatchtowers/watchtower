#if os(macOS)
import AppKit

/// Text macOS is still composing (dictation, an input method) is in the field but not in its binding.
public enum ComposedText {
    /// Call before a button or a window shortcut takes a field's text: a click leaves the field focused and composing,
    /// so its binding lacks the phrase. The phrase becomes ordinary text and the field writes its binding; read the
    /// text after this call, not from what the view's `body` captured. SwiftUI's own `TextEditor` needs `commit(then:)`.
    ///
    /// Taking the text also ends macOS dictation, or it types on into the emptied field. `keepsDictation` is for a
    /// button that only copies the text.
    @MainActor
    public static func commit(keepsDictation: Bool = false) {
        focusedTextViews.forEach { $0.endComposition() }
        if !keepsDictation { DictationSession.shared.stop() }
    }

    /// The same for a SwiftUI `TextEditor`: inside a button's action it writes nothing to its binding and drops the
    /// phrase, so the phrase becomes text on the next main-loop turn, and `work` reads the binding then. With nothing
    /// composed, `work` runs at once. A second press before that turn is dropped: the first has not yet marked its
    /// view as busy.
    @MainActor
    public static func commit(keepsDictation: Bool = false, then work: @escaping @MainActor () -> Void) {
        guard isComposing else {
            commit(keepsDictation: keepsDictation)
            return work()
        }
        guard !isWaiting else { return }
        isWaiting = true
        DispatchQueue.main.async {
            isWaiting = false
            commit(keepsDictation: keepsDictation)
            work()
        }
    }

    /// A focused text view of any of the app's windows holds a phrase macOS is still composing. SwiftUI's own
    /// `TextEditor` has not written that phrase to its binding yet.
    @MainActor public static var isComposing: Bool { focusedTextViews.contains { $0.hasMarkedText() } }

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
