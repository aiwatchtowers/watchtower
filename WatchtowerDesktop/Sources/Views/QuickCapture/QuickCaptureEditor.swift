import AppKit
import SwiftUI

/// Quick Capture's plain text field. SwiftUI's `TextEditor` leaves text macOS
/// is still composing (dictation, an input method) out of its binding and
/// drops it at a redraw; here `text` is always what the field shows.
struct QuickCaptureEditor: NSViewRepresentable {
    /// `NSTextView`'s own space before a line, where a placeholder starts.
    static let linePadding: CGFloat = 5

    @Binding var text: String
    let label: String
    /// A new value is a new opening of the window: ⌘Z must not reach the last one.
    let opening: Int
    /// Each new value puts the keyboard in the field, the first one too.
    let focusRequest: Int
    let onEscape: () -> Void

    func makeCoordinator() -> Coordinator { Coordinator(parent: self) }

    func makeNSView(context: Context) -> NSScrollView {
        let view = QuickCaptureTextView(frame: .zero)
        view.minSize = .zero
        view.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        view.isVerticallyResizable = true
        view.isHorizontallyResizable = false
        view.autoresizingMask = [.width]
        view.textContainer?.widthTracksTextView = true
        view.textContainer?.lineFragmentPadding = Self.linePadding
        view.textContainerInset = .zero
        view.font = .preferredFont(forTextStyle: .body)
        view.isRichText = false
        view.allowsUndo = true
        view.drawsBackground = false
        view.setAccessibilityLabel(label)
        view.delegate = context.coordinator

        let scroll = NSScrollView()
        scroll.documentView = view
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        scroll.drawsBackground = false
        scroll.borderType = .noBorder
        return scroll
    }

    func updateNSView(_ scroll: NSScrollView, context: Context) {
        let coordinator = context.coordinator
        coordinator.parent = self
        guard let view = scroll.documentView as? QuickCaptureTextView else { return }
        view.isEditable = context.environment.isEnabled
        if coordinator.opening != opening || view.string != text {
            // Never the user's own edit: `text` holds even composed text. A new
            // opening or a failed save set it, and that wins; ⌘Z must not bring
            // the replaced text back.
            coordinator.opening = opening
            // Setting `string` also ends a composition. `endComposition` here would
            // write the old phrase over `text` first.
            view.string = text
            view.breakUndoCoalescing()
            coordinator.undoManager.removeAllActions()
        }
        if coordinator.focusRequest != focusRequest {
            coordinator.focusRequest = focusRequest
            // Not inside the SwiftUI update; by then a new field is in its window.
            DispatchQueue.main.async { [weak view] in
                guard let view else { return }
                view.window?.makeFirstResponder(view)
            }
        }
    }

    final class Coordinator: NSObject, NSTextViewDelegate {
        var parent: QuickCaptureEditor
        var opening: Int?
        var focusRequest: Int?
        /// The field's own, so replaced text can take its undo steps with it.
        let undoManager = UndoManager()

        init(parent: QuickCaptureEditor) {
            self.parent = parent
        }

        func undoManager(for view: NSTextView) -> UndoManager? { undoManager }

        func textDidChange(_ notification: Notification) {
            guard let view = notification.object as? NSTextView else { return }
            parent.text = view.string
        }

        func textView(_ textView: NSTextView, doCommandBy selector: Selector) -> Bool {
            guard selector == #selector(NSResponder.cancelOperation) else { return false }
            parent.onEscape()
            return true
        }
    }
}

final class QuickCaptureTextView: NSTextView {
    /// AppKit posts no change while text is composed. The delegate and the
    /// mic's controller both listen: a phrase still composed when the field
    /// loses the keyboard is Learn's only sign that dictation was used.
    override func setMarkedText(_ string: Any, selectedRange: NSRange, replacementRange: NSRange) {
        super.setMarkedText(string, selectedRange: selectedRange, replacementRange: replacementRange)
        NotificationCenter.default.post(name: NSText.didChangeNotification, object: self)
    }

    /// Ends the composition on both sides: macOS forgets it, the text stays as ordinary text.
    func endComposition() {
        guard hasMarkedText() else { return }
        inputContext?.discardMarkedText()
        unmarkText()
    }
}
