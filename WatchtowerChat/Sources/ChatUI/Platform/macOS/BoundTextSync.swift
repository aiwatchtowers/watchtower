#if os(macOS)
import AppKit

/// Decides whether a redraw may replace a text view's text. Text macOS is still composing (dictation, an input
/// method) is in the view but not in the binding, so a difference between the two is not always a new text.
public struct BoundTextSync {
    /// What the editor last read from its binding or wrote to it.
    private var last: String?

    public init() {}

    /// The delegate is writing `text` to the binding.
    public mutating func wrote(_ text: String) { last = text }

    /// Call at every redraw. True: `text` must go into `view` through its `string`, which also discards a composed
    /// phrase in the input context. False: nothing new came from outside, so a composed phrase stays.
    @MainActor
    public mutating func replaces(_ view: NSTextView, with text: String) -> Bool {
        let isNew = text != last
        last = text
        return view.string != text && (isNew || !view.hasMarkedText())
    }
}
#endif
