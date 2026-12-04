import SwiftUI

/// One row of Home's H2 page (Inbox redesign spec §5, D9): its children side
/// by side across the whole width, each taking its share of it (Waiting for
/// you and Brief of the day at 3 : 2; the tiles in equal shares), every
/// child as tall as the tallest one, from `HomeContent.twoColumnWidth` up.
/// Narrower, the children stack in their order, each as tall as its own
/// content, `spacing` apart. A child with no share given takes 1.
struct HomeRowsLayout: Layout {
    /// Each child's share of the row's width, in order.
    var shares: [CGFloat] = []
    var spacing: CGFloat

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        let width = HomeColumnsLayout.layoutWidth(proposal.width)
        let frames = frames(width: width, count: subviews.count) { index, childWidth in
            subviews[index].sizeThatFits(ProposedViewSize(width: childWidth, height: nil)).height
        }
        return CGSize(width: width, height: frames.map(\.maxY).max() ?? 0)
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        let frames = frames(width: bounds.width, count: subviews.count) { index, childWidth in
            subviews[index].sizeThatFits(ProposedViewSize(width: childWidth, height: nil)).height
        }
        for (subview, frame) in zip(subviews, frames) {
            subview.place(
                at: CGPoint(x: bounds.minX + frame.minX, y: bounds.minY + frame.minY), anchor: .topLeading,
                proposal: ProposedViewSize(width: frame.width, height: frame.height))
        }
    }

    /// Each child's frame within `width`, from its height at the width it is
    /// offered: one row of equal heights (the tallest) from the breakpoint
    /// up, else stacked. Pure, so the arrangement is testable without a
    /// layout pass.
    func frames(width: CGFloat, count: Int, height: (Int, CGFloat) -> CGFloat) -> [CGRect] {
        guard HomeColumnsLayout.isTwoColumn(width) else {
            var y: CGFloat = 0
            return (0..<count).map { index in
                let childHeight = height(index, width)
                defer { y += childHeight + spacing }
                return CGRect(x: 0, y: y, width: width, height: childHeight)
            }
        }
        let widths = childWidths(width, count: count)
        let rowHeight = widths.enumerated().map { height($0.offset, $0.element) }.max() ?? 0
        var x: CGFloat = 0
        return widths.map { childWidth in
            defer { x += childWidth + spacing }
            return CGRect(x: x, y: 0, width: childWidth, height: rowHeight)
        }
    }

    /// The children's widths in one row: the width less the gaps, split by
    /// share; the last child takes what rounding left.
    func childWidths(_ width: CGFloat, count: Int) -> [CGFloat] {
        guard count > 0 else { return [] }
        let available = width - spacing * CGFloat(count - 1)
        let parts = (0..<count).map { $0 < shares.count ? shares[$0] : 1 }
        let total = parts.reduce(0, +)
        var widths = parts.dropLast().map { (available * $0 / total).rounded() }
        widths.append(available - widths.reduce(0, +))
        return widths
    }
}
