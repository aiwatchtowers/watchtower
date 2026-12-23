#if os(macOS)
import AppKit

/// The room kept for the dictation mic, right of a field's scrolled text. It looks like part of the field, so it
/// acts as the text: a click puts the caret at the end of that line, and the wheel scrolls.
public final class DictationMicStrip: NSView {
    /// The field's scroll view, asked at each event.
    public var scroll: () -> NSScrollView?
    private var text: NSTextView? { scroll()?.documentView as? NSTextView }
    /// A disabled field takes no click.
    private var takesClick: Bool { text.map { $0.isEditable && $0.acceptsFirstResponder } ?? false }

    public init(scroll: @escaping () -> NSScrollView?) {
        self.scroll = scroll
        super.init(frame: .zero)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) is not supported")
    }

    override public func mouseDown(with event: NSEvent) {
        guard takesClick, let text, let window, window.makeFirstResponder(text) else { return }
        text.mouseDown(with: event)
    }

    /// The scroll view's next responder is not this view, so nothing comes back.
    override public func scrollWheel(with event: NSEvent) {
        scroll()?.scrollWheel(with: event)
    }

    override public func updateTrackingAreas() {
        super.updateTrackingAreas()
        trackingAreas.filter { $0.owner === self }.forEach(removeTrackingArea)
        addTrackingArea(NSTrackingArea(rect: bounds, options: [.cursorUpdate, .activeInKeyWindow], owner: self))
    }

    override public func cursorUpdate(with event: NSEvent) {
        guard takesClick else { return super.cursorUpdate(with: event) }
        NSCursor.iBeam.set()
    }
}
#endif
