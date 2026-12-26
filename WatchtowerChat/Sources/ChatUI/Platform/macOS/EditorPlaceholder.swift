#if os(macOS)
import AppKit
import SwiftUI

/// A placeholder drawn over (or under) a text field. Use it instead of `if text.isEmpty { Text(…) }`: text macOS is
/// still composing (dictation, an input method) is in the field but not in its binding, so a placeholder that asks only
/// the binding stays under the phrase. A `TextField`'s own prompt needs none of this, but it ignores the tertiary style.
public struct EditorPlaceholder<Label: View>: View {
    private let isEmpty: Bool
    private let label: Label

    /// `isEmpty`: whether the editor's binding is. `label` lies where the text starts, padding included.
    public init(isEmpty: Bool, @ViewBuilder label: () -> Label) {
        self.isEmpty = isEmpty
        self.label = label()
    }

    public var body: some View {
        if isEmpty { ComposedTextHides(label: label) }
    }
}

extension EditorPlaceholder where Label == Text {
    public init(_ placeholder: String, isEmpty: Bool) {
        self.init(isEmpty: isEmpty) { Text(placeholder) }
    }
}

/// Lives only while the binding is empty, so each time starts from what the field shows.
private struct ComposedTextHides<Label: View>: View {
    let label: Label
    @State private var isComposing = false

    var body: some View {
        label
            .opacity(isComposing ? 0 : 1)
            .accessibilityHidden(isComposing)
            .background(ComposedTextProbe(isComposing: $isComposing))
            .allowsHitTesting(false)
    }
}

/// Stands where the placeholder does and watches the text of the field under it.
private struct ComposedTextProbe: NSViewRepresentable {
    @Binding var isComposing: Bool

    func makeNSView(context: Context) -> ProbeView { ProbeView() }

    func updateNSView(_ view: ProbeView, context: Context) {
        view.onChange = { if isComposing != $0 { isComposing = $0 } }
    }

    final class ProbeView: NSView {
        var onChange: (Bool) -> Void = { _ in }
        private var observer: (any NSObjectProtocol)?
        private var isScheduled = false

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            observer.map(NotificationCenter.default.removeObserver)
            observer = nil
            guard window != nil else { return }
            // Composed text sends no `textDidChange`; the storage tells of every edit.
            observer = NotificationCenter.default.addObserver(
                forName: NSTextStorage.didProcessEditingNotification, object: nil, queue: nil
            ) { [weak self] notification in
                guard Thread.isMainThread else { return }
                let storage = notification.object as AnyObject?
                MainActor.assumeIsolated {
                    guard let self, let field = self.focusedField, field.textStorage === storage else { return }
                    self.schedule()
                }
            }
            schedule()
        }

        deinit { observer.map(NotificationCenter.default.removeObserver) }

        /// On the next turn: an edit may come in the middle of a SwiftUI update.
        private func schedule() {
            guard !isScheduled else { return }
            isScheduled = true
            DispatchQueue.main.async { [weak self] in
                guard let self else { return }
                isScheduled = false
                onChange(focusedField.map { !$0.string.isEmpty } ?? false)
            }
        }

        /// The focused text view this placeholder lies on; only a focused one can hold composed text.
        private var focusedField: NSTextView? {
            guard let view = window?.firstResponder as? NSTextView,
                  view.convert(view.visibleRect, to: nil).intersects(convert(bounds, to: nil)) else { return nil }
            return view
        }
    }
}
#endif
