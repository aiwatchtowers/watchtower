import AppKit

/// Where a text view draws its text, so the mic is never put on it.
@MainActor
enum DictationTextRects {
    /// The lines and the caret in screen coordinates, the visible part only.
    static func rects(of textView: NSTextView) -> [CGRect] {
        guard let window = textView.window else { return [] }
        let visible = textView.visibleRect
        guard !visible.isEmpty else { return [] }
        let origin = textView.textContainerOrigin
        // `layoutManager` is read only when there is no TextKit 2 layout:
        // reading it moves a TextKit 2 view to TextKit 1 for good.
        let lines = if let layout = textView.textLayoutManager {
            lineRects(in: layout, bounds: visible.offsetBy(dx: -origin.x, dy: -origin.y))
        } else {
            lineRects(in: textView, bounds: visible.offsetBy(dx: -origin.x, dy: -origin.y))
        }
        func onScreen(_ rect: CGRect) -> CGRect { window.convertToScreen(textView.convert(rect, to: nil)) }
        let shown = onScreen(visible)
        let text = lines.map { onScreen($0.offsetBy(dx: origin.x, dy: origin.y)) } + [caret(of: textView)]
        return text.map { $0.intersection(shown) }.filter { !$0.isEmpty }
    }

    private static func lineRects(in layout: NSTextLayoutManager, bounds: CGRect) -> [CGRect] {
        layout.ensureLayout(for: bounds)
        let top = layout.textLayoutFragment(for: CGPoint(x: max(0, bounds.minX), y: max(0, bounds.minY)))
        var lines: [CGRect] = []
        layout.enumerateTextLayoutFragments(
            from: top?.rangeInElement.location ?? layout.documentRange.location, options: [.ensuresLayout]
        ) { fragment in
            let frame = fragment.layoutFragmentFrame
            guard frame.minY < bounds.maxY else { return false }
            lines += fragment.textLineFragments.map { $0.typographicBounds.offsetBy(dx: frame.minX, dy: frame.minY) }
            return true
        }
        return lines.filter { $0.minY < bounds.maxY && $0.maxY > bounds.minY }
    }

    private static func lineRects(in textView: NSTextView, bounds: CGRect) -> [CGRect] {
        guard let layout = textView.layoutManager, let container = textView.textContainer else { return [] }
        var lines: [CGRect] = []
        layout.enumerateLineFragments(forGlyphRange: layout.glyphRange(forBoundingRect: bounds, in: container)) { _, used, _, _, _ in
            lines.append(used)
        }
        return lines
    }

    private static func caret(of textView: NSTextView) -> CGRect {
        let end = NSRange(location: textView.selectedRange().upperBound, length: 0)
        var rect = textView.firstRect(forCharacterRange: end, actualRange: nil)
        rect.size.width = max(1, rect.width)
        return rect
    }
}
