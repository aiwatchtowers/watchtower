#if os(macOS)
import AppKit

/// Decides whether a redraw may replace a text view's text. Text macOS is still composing (dictation, an input
/// method) is in the view but not in the binding, so a difference between the two is not always a new text.
public struct BoundTextSync {
    /// What the editor last read from its binding or wrote to it.
    private var last: String?
    private var lastDraft: AnyHashable?

    public init() {}

    /// The delegate is writing `text` to the binding.
    public mutating func wrote(_ text: String) { last = text }

    /// Call at every redraw. True: `text` must go into `view`; through `string` that also discards a composed phrase
    /// in the input context, any other edit must end the composition itself (`endComposition`). False: nothing new
    /// came from outside, so a composed phrase stays. `draft` names the draft `text` belongs to where one field serves
    /// several: another draft is new even with an equal text. Without it a draft with an equal text looks like a redraw.
    @MainActor
    public mutating func replaces(_ view: NSTextView, with text: String, draft: AnyHashable? = nil) -> Bool {
        let isNew = text != last || draft != lastDraft
        (last, lastDraft) = (text, draft)
        return view.hasMarkedText() ? isNew : view.string != text
    }
}
#endif
