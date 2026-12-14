import SwiftUI

/// A block's place in Home's grid (`HomeGridLayout`).
enum HomeGridSlot: Hashable {
    case waiting, workbench, day, learn, watchman, numbers
}

private struct HomeGridSlotKey: LayoutValueKey {
    static let defaultValue: HomeGridSlot? = nil
}

extension View {
    /// Tags a block with its place in `HomeGridLayout`.
    func homeGridSlot(_ slot: HomeGridSlot) -> some View {
        layoutValue(key: HomeGridSlotKey.self, value: slot)
    }
}

/// The blocks' measured heights at their column widths; nil: the block is
/// absent. Day comes twice: its floor (measured at height 0) and its
/// natural height (unconstrained).
struct HomeGridHeights: Equatable {
    var waiting: CGFloat
    var workbench: CGFloat?
    var dayFloor: CGFloat
    var dayNatural: CGFloat
    var learn: CGFloat?
    var watchman: CGFloat
    var numbers: CGFloat?
}

/// Home's grid (spec "Layout", D2, D14, D15, C9). From
/// `HomeContent.twoColumnWidth` up: two columns at 3 : 2 with aligned edges.
/// Rows 1–2 are Waiting for you over Workbench on the left and Day on the
/// right; the left column sets their height, Day fills it (its floor only
/// raises it when the left column is shorter, and then the last left block
/// takes the difference). Row 3 is Learn on the left and Watchman over
/// Numbers on the right, as tall as the taller side (Numbers takes the
/// difference, Watchman never stretches); with Learn hidden, Numbers left and
/// Watchman right. Narrower: one column, each block its natural height.
struct HomeGridLayout: Layout {
    var spacing: CGFloat

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        let width = HomeColumnsLayout.layoutWidth(proposal.width)
        let frames = frames(width: width, subviews: subviews)
        return CGSize(width: width, height: frames.values.map(\.maxY).max() ?? 0)
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        let frames = frames(width: bounds.width, subviews: subviews)
        for subview in subviews {
            guard let slot = subview[HomeGridSlotKey.self], let frame = frames[slot] else {
                subview.place(at: bounds.origin, proposal: .zero)
                continue
            }
            subview.place(
                at: CGPoint(x: bounds.minX + frame.minX, y: bounds.minY + frame.minY), anchor: .topLeading,
                proposal: ProposedViewSize(width: frame.width, height: frame.height))
        }
    }

    /// Measures each tagged subview at its column's width and lays the grid out.
    private func frames(width: CGFloat, subviews: Subviews) -> [HomeGridSlot: CGRect] {
        var bySlot: [HomeGridSlot: LayoutSubview] = [:]
        for subview in subviews {
            if let slot = subview[HomeGridSlotKey.self] { bySlot[slot] = subview }
        }
        let widths = Self.columnWidths(width: width, spacing: spacing, hasLearn: bySlot[.learn] != nil)
        func height(_ slot: HomeGridSlot, proposed: CGFloat? = nil) -> CGFloat? {
            bySlot[slot].map { $0.sizeThatFits(ProposedViewSize(width: widths[slot], height: proposed)).height }
        }
        let heights = HomeGridHeights(
            waiting: height(.waiting) ?? 0, workbench: height(.workbench),
            dayFloor: height(.day, proposed: 0) ?? 0, dayNatural: height(.day) ?? 0,
            learn: height(.learn), watchman: height(.watchman) ?? 0, numbers: height(.numbers))
        return Self.frames(width: width, spacing: spacing, heights: heights)
    }

    /// The width each block is measured at: its column's in two columns
    /// (Numbers on the left when Learn is hidden), the whole width in one.
    static func columnWidths(width: CGFloat, spacing: CGFloat, hasLearn: Bool) -> [HomeGridSlot: CGFloat] {
        guard HomeColumnsLayout.isTwoColumn(width) else {
            return [.waiting: width, .workbench: width, .day: width, .learn: width, .watchman: width, .numbers: width]
        }
        let (left, right) = split(width: width, spacing: spacing)
        return [.waiting: left, .workbench: left, .day: right, .learn: left, .watchman: right,
                .numbers: hasLearn ? right : left]
    }

    /// The left (3 fr) and right (2 fr) column widths.
    static func split(width: CGFloat, spacing: CGFloat) -> (left: CGFloat, right: CGFloat) {
        let left = ((width - spacing) * 3 / 5).rounded()
        return (left, width - spacing - left)
    }

    /// Each present block's frame within `width`. Pure, so the arrangement
    /// is testable without a layout pass.
    static func frames(width: CGFloat, spacing: CGFloat, heights: HomeGridHeights) -> [HomeGridSlot: CGRect] {
        guard HomeColumnsLayout.isTwoColumn(width) else {
            return narrowFrames(width: width, spacing: spacing, heights: heights)
        }
        let (left, right) = split(width: width, spacing: spacing)
        let rightX = left + spacing
        var frames: [HomeGridSlot: CGRect] = [:]

        // Rows 1–2: the left column sets the height; Day's natural height never enters.
        let leftNatural = heights.waiting + (heights.workbench.map { spacing + $0 } ?? 0)
        let rows = max(leftNatural, heights.dayFloor)
        let extra = rows - leftNatural
        if let workbench = heights.workbench {
            frames[.waiting] = CGRect(x: 0, y: 0, width: left, height: heights.waiting)
            frames[.workbench] = CGRect(x: 0, y: heights.waiting + spacing, width: left, height: workbench + extra)
        } else {
            frames[.waiting] = CGRect(x: 0, y: 0, width: left, height: heights.waiting + extra)
        }
        frames[.day] = CGRect(x: rightX, y: 0, width: right, height: rows)

        // Row 3.
        let y3 = rows + spacing
        if let learn = heights.learn {
            let rightSide = heights.watchman + (heights.numbers.map { spacing + $0 } ?? 0)
            let h3 = max(learn, rightSide)
            frames[.learn] = CGRect(x: 0, y: y3, width: left, height: h3)
            frames[.watchman] = CGRect(x: rightX, y: y3, width: right, height: heights.watchman)
            if heights.numbers != nil {
                let numbersY = y3 + heights.watchman + spacing
                frames[.numbers] = CGRect(x: rightX, y: numbersY, width: right, height: h3 - heights.watchman - spacing)
            }
        } else {
            let h3 = max(heights.numbers ?? 0, heights.watchman)
            if heights.numbers != nil {
                frames[.numbers] = CGRect(x: 0, y: y3, width: left, height: h3)
            }
            frames[.watchman] = CGRect(x: rightX, y: y3, width: right, height: h3)
        }
        return frames
    }

    /// One column: Waiting for you, Day (its floor or more), Workbench,
    /// Learn, Watchman, Numbers, each its natural height.
    private static func narrowFrames(width: CGFloat, spacing: CGFloat, heights: HomeGridHeights) -> [HomeGridSlot: CGRect] {
        let order: [(HomeGridSlot, CGFloat?)] = [
            (.waiting, heights.waiting), (.day, max(heights.dayFloor, heights.dayNatural)),
            (.workbench, heights.workbench), (.learn, heights.learn), (.watchman, heights.watchman),
            (.numbers, heights.numbers)
        ]
        var frames: [HomeGridSlot: CGRect] = [:]
        var y: CGFloat = 0
        for case let (slot, height?) in order {
            frames[slot] = CGRect(x: 0, y: y, width: width, height: height)
            y += height + spacing
        }
        return frames
    }
}
