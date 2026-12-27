import SwiftUI

/// Its one child takes its own width, but no more than `maxWidth`, also in a
/// layout that proposes no width (`.frame(maxWidth:)` with `.fixedSize()`
/// would not stop it there).
package struct CappedWidth: Layout {
    let maxWidth: CGFloat

    package init(maxWidth: CGFloat) {
        self.maxWidth = maxWidth
    }

    package func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let child = subviews.first else { return .zero }
        let width = min(proposal.width ?? .infinity, maxWidth)
        return child.sizeThatFits(ProposedViewSize(width: width, height: proposal.height))
    }

    package func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: ProposedViewSize(bounds.size))
    }
}
