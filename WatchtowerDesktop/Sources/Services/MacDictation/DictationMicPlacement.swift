import ChatUI
import CoreGraphics

/// The Mac's displays, for the mic to stay whole on one that draws it.
struct DictationMicDisplays {
    struct Display {
        var frame: CGRect
        /// Without what the menu bar and the Dock take.
        var usable: CGRect
    }

    var all: [Display]
    /// Each display has its own Spaces: a window across two is drawn on one of them only.
    var haveSeparateSpaces: Bool

    /// Where a mic beside `window` can stand. A full-screen window also
    /// covers what the menu bar and the Dock take.
    func rects(for window: CGRect, isFullScreen: Bool) -> [CGRect] {
        let drawing = haveSeparateSpaces ? all.max { $0.frame.shared(with: window) < $1.frame.shared(with: window) }.map { [$0] } ?? [] : all
        return drawing.map { isFullScreen ? $0.frame : $0.usable }
    }
}

/// Where the mic stands at a field. It is never on the field's text: it
/// stands in room the field keeps for it, else in the lower right corner,
/// else just outside the field, else it hides.
enum DictationMicPlacement {
    /// A field and what is around it, in screen coordinates: y grows upwards.
    struct Field {
        var anchor: CGRect
        /// The part of the anchor without its visible scrollers.
        var content: CGRect
        /// The part of the anchor its ancestors do not clip.
        var visible: CGRect
        var window: CGRect
        /// The usable area of each display that draws the window; it may stand across two, or partly off them.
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
        guard let display = field.displays.max(by: { $0.shared(with: inWindow) < $1.shared(with: inWindow) }) else { return nil }
        let shown = inWindow.intersection(display)
        let bounds = field.window.intersection(display)
        guard !shown.isEmpty else { return nil }
        /// The mic at the height it has in this part of the field.
        func mic(in part: CGRect, minX: (_ side: CGFloat) -> CGFloat) -> CGRect {
            let side = min(DictationMicMetrics.size, max(smallestSide, part.height - gap))
            let bottom = part.minY + max(0, min(DictationMicMetrics.inset, (part.height - side) / 2))
            return CGRect(x: minX(side), y: bottom, width: side, height: side)
        }

        if field.room > 0 {
            guard shown.height >= smallestSide else { return nil }
            let frame = mic(in: shown) { field.anchor.maxX + field.room - DictationMicMetrics.inset - $0 }
            // The room may be on the next display.
            let isWhole = field.window.contains(frame) && field.displays.contains { $0.contains(frame) }
            return isWhole ? Result(frame: frame, isOutside: false) : nil
        }

        let inside = shown.intersection(field.content)
        if inside.height >= smallestSide, field.anchor.width >= narrowestField {
            let right = min(inside.maxX - DictationMicMetrics.inset, field.clearButton.map { $0.minX - 2 } ?? .infinity)
            let frame = mic(in: inside) { right - $0 }
            var clear = frame
            if wasOutside {
                clear.origin.x -= frame.width
                clear.size.width += frame.width
            }
            if frame.minX >= inside.minX, !field.text.contains(where: { overlaps($0, clear) }) {
                return Result(frame: frame, isOutside: false)
            }
        }

        let right = mic(in: shown) { _ in shown.maxX + gap }
        let endX = shown.maxX - right.width
        let outside = [
            right,
            CGRect(origin: CGPoint(x: endX, y: shown.maxY + gap), size: right.size),
            CGRect(origin: CGPoint(x: endX, y: shown.minY - gap - right.height), size: right.size)
        ]
        return outside.first(where: bounds.contains).map { Result(frame: $0, isOutside: true) }
    }

    /// Rects that only share an edge do not overlap.
    private static func overlaps(_ one: CGRect, _ other: CGRect) -> Bool {
        one.minX < other.maxX && other.minX < one.maxX && one.minY < other.maxY && other.minY < one.maxY
    }
}

private extension CGRect {
    /// The area two rects share.
    func shared(with other: CGRect) -> CGFloat {
        let both = intersection(other)
        return both.isNull ? 0 : both.width * both.height
    }
}
