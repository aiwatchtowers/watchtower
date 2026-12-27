import Foundation
import WatchtowerDesign

/// Where the lifted bubble and the menu under it stand.
enum ChatMenuPlacement {
    /// The bubble stays where it was pressed if the menu fits under it; else it moves up or down just enough. One too
    /// tall for that is cut at the bottom; the menu keeps its size, and is itself cut to the area (it scrolls) only when
    /// it is higher than all of it. The menu never touches the area's bottom. `trailing`: the menu lines up with the
    /// bubble's right edge (an owner's message), else with its left one. Every frame is in the space of `area`.
    static func place(bubble: CGRect, menu: CGSize, area: CGRect, trailing: Bool) -> (bubble: CGRect, menu: CGRect) {
        let gap = Spacing.compact
        let bottom = max(area.minY, area.maxY - Spacing.regular)
        let menuHeight = min(menu.height, bottom - area.minY)
        let height = max(0, min(bubble.height, bottom - area.minY - menuHeight - gap))
        // No room for even the gap: the bubble is gone and the menu starts at the area's top.
        let menuY = max(area.minY, min(max(bubble.minY, area.minY) + height + gap, bottom - menuHeight))
        let y = max(area.minY, menuY - gap - height)
        let placed = CGRect(x: inside(bubble.minX, width: bubble.width, area), y: y, width: bubble.width, height: height)
        let menuX = inside(trailing ? placed.maxX - menu.width : placed.minX, width: menu.width, area)
        return (placed, CGRect(origin: CGPoint(x: menuX, y: menuY), size: CGSize(width: menu.width, height: menuHeight)))
    }

    /// `x` moved so that `width` fits between the area's edges.
    private static func inside(_ x: CGFloat, width: CGFloat, _ area: CGRect) -> CGFloat {
        max(min(x, area.maxX - width), area.minX)
    }
}
