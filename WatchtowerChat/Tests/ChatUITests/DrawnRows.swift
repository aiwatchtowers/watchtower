#if os(macOS)
import AppKit

/// What a hosted feed really draws, read from its layers. The frames its rows report are not enough on macOS 26: a
/// lazy stack there keeps the rows it has dropped, hidden, and they go on reporting the last frame they had, over the
/// rows that took their place.
@MainActor
enum DrawnRows {
    /// The frames of what is drawn inside the scrolled content, from `view`'s top. A hidden layer, or one under a
    /// transparent one, is not drawn; one as wide as the content is its backing, not a row.
    static func frames(in view: NSView, of scroll: NSScrollView) -> [CGRect] {
        guard let root = view.layer, let document = scroll.documentView?.layer else { return [] }
        var found: [CGRect] = []
        func walk(_ layer: CALayer) {
            guard !layer.isHidden, layer.opacity > 0 else { return }
            if let children = layer.sublayers, !children.isEmpty { return children.forEach(walk) }
            let frame = layer.convert(layer.bounds, to: root)
            if frame.height > 1, frame.width < document.bounds.width - 1, frame.intersects(root.bounds) { found.append(frame) }
        }
        walk(document)
        return found
    }

    /// Whether a row that reports `frame` is drawn there: a row draws something at its very top. `sameWidth`: only
    /// what is as wide counts, for rows that each have a width of their own. A dropped row may have stopped just where
    /// another one now passes.
    static func draws(_ frame: CGRect, drawn: [CGRect], viewTop: CGFloat, sameWidth: Bool = false) -> Bool {
        drawn.contains { abs($0.minY + viewTop - frame.minY) < 0.6 && (!sameWidth || abs($0.width - frame.width) < 0.4) }
    }
}
#endif
