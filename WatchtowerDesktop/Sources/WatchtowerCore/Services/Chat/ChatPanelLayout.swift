import Foundation

/// The Chats panel's width and visibility. The width is the owner's (`widthKey`, written when a drag ends); a value
/// outside `range` is held to it, and a window without the room draws the panel narrower without touching the stored
/// value.
package enum ChatPanelLayout {
    package static let widthKey = "chat.historyWidth"
    package static let visibleKey = "chat.historyVisible"
    /// A panel the owner never showed or hid is open.
    package static let visibleByDefault = true

    package static let defaultWidth = 300.0
    package static let range = 200.0...480.0
    /// What the conversation beside the panel keeps before the panel gives way (the Workbench detail's minimum).
    package static let conversationMinimum = 480.0
    /// Under this width a row drops its project's name.
    package static let projectMinimum = 240.0

    /// The width to draw: the stored one within `range` (a value that is no width, as a broken one reads, is the
    /// default), no wider than the room there is, never under the minimum.
    package static func width(stored: Double, available: Double) -> Double {
        let wanted = stored.isFinite && stored > 0 ? min(max(stored, range.lowerBound), range.upperBound) : defaultWidth
        return min(wanted, max(available, range.lowerBound))
    }

    /// How far an edge drag goes: `range`, bounded by the room there is.
    package static func dragRange(available: Double) -> ClosedRange<Double> {
        range.lowerBound...min(range.upperBound, max(available, range.lowerBound))
    }

    /// What a finished drag writes; nil keeps the stored width. A drag that ends at the room's edge, or where it
    /// started, says nothing about a width the window has no room for; a narrower one is the owner's choice.
    package static func widthToStore(draggedTo dragged: Double, stored: Double, available: Double) -> Double? {
        let wanted = min(max(dragged, range.lowerBound), range.upperBound)
        let isAtTheRoom = available < range.upperBound && wanted >= available
        return isAtTheRoom || wanted == width(stored: stored, available: available) ? nil : wanted
    }

    package static func showsProject(width: Double) -> Bool { width >= projectMinimum }
}
