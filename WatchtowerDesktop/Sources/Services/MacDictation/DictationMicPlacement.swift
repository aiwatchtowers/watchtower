import ChatUI
import CoreGraphics

/// Where the mic stands at a field. It is never on the field's text: it
/// stands in room the field keeps for it, else in the lower right corner,
/// else just outside the field, else it hides.
enum DictationMicPlacement {
    /// A field and what is around it, in screen coordinates: y grows upwards.
    struct Field {
        var anchor: CGRect
        /// The part of the anchor its ancestors do not clip.
        var visible: CGRect
        var window: CGRect
        /// The usable area of each display; the window may stand across two, or partly off them.
        var displays: [CGRect]
        /// Points the field's host keeps free right of the anchor.
        var room: CGFloat
        /// A search field's clear button.
        var clearButton: CGRect?
        /// The visible lines of text, and the caret.
        var text: [CGRect]
    }

    struct Result: Equatable {
        var frame: CGRect
        var isOutside: Bool
    }

    private static let smallestSide: CGFloat = 16
    private static let narrowestField: CGFloat = 80
    private static let gap: CGFloat = 4

    /// nil hides the mic. A mic that `wasOutside` comes back only once the
    /// text is clear of it by one mic width, so it does not jump on each letter.
    static func place(_ field: Field, wasOutside: Bool) -> Result? {
        // What the user sees of the field: a long editor may be half scrolled away.
        let inWindow = field.anchor.intersection(field.visible).intersection(field.window)
        // The mic stays on one display, the one that shows most of the field.
        guard let display = field.displays.max(by: { area($0.intersection(inWindow)) < area($1.intersection(inWindow)) }) else { return nil }
        let shown = inWindow.intersection(display)
        let bounds = field.window.intersection(display)
        guard !shown.isEmpty else { return nil }
        let side = min(DictationMicMetrics.size, max(smallestSide, shown.height - gap))
        let bottom = shown.minY + max(0, min(DictationMicMetrics.inset, (shown.height - side) / 2))
        func mic(minX: CGFloat, minY: CGFloat) -> CGRect { CGRect(x: minX, y: minY, width: side, height: side) }

        if field.room > 0 {
            guard shown.height >= smallestSide else { return nil }
            let frame = mic(minX: field.anchor.maxX + field.room - DictationMicMetrics.inset - side, minY: bottom)
            return bounds.contains(frame) ? Result(frame: frame, isOutside: false) : nil
        }

        if shown.height >= smallestSide, field.anchor.width >= narrowestField {
            let right = min(shown.maxX - DictationMicMetrics.inset, field.clearButton.map { $0.minX - 2 } ?? .infinity)
            let frame = mic(minX: right - side, minY: bottom)
            var clear = frame
            if wasOutside {
                clear.origin.x -= side
                clear.size.width += side
            }
            if frame.minX >= shown.minX, !field.text.contains(where: { overlaps($0, clear) }) {
                return Result(frame: frame, isOutside: false)
            }
        }

        let outside = [
            mic(minX: shown.maxX + gap, minY: bottom),
            mic(minX: shown.maxX - side, minY: shown.maxY + gap),
            mic(minX: shown.maxX - side, minY: shown.minY - gap - side)
        ]
        return outside.first(where: bounds.contains).map { Result(frame: $0, isOutside: true) }
    }

    private static func area(_ rect: CGRect) -> CGFloat { rect.isNull ? 0 : rect.width * rect.height }

    /// Rects that only share an edge do not overlap.
    private static func overlaps(_ one: CGRect, _ other: CGRect) -> Bool {
        one.minX < other.maxX && other.minX < one.maxX && one.minY < other.maxY && other.minY < one.maxY
    }
}
