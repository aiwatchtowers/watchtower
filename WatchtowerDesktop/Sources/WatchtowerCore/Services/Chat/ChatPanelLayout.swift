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

    /// What a finished drag writes; nil keeps the stored width: the drawn one did not change, or the stored one does
    /// not fit the room and the drag ended at the room's edge, which says nothing about the width the owner wants.
    package static func widthToStore(draggedTo dragged: Double, stored: Double, available: Double) -> Double? {
        let room = dragRange(available: available)
        let chosen = min(max(dragged, room.lowerBound), room.upperBound)
        guard chosen != width(stored: stored, available: available) else { return nil }
        let storedFits = width(stored: stored, available: .infinity) <= room.upperBound
        return storedFits || chosen < room.upperBound ? chosen : nil
    }

    package static func showsProject(width: Double) -> Bool { width >= projectMinimum }
}
