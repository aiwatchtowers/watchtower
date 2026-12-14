import SwiftUI

public extension View {
    /// Opens a scroll view at its content's bottom, keeps the bottom in place while the content grows and sits
    /// content shorter than the view at its bottom: what `.defaultScrollAnchor(.bottom)` does, without its scroll cost.
    ///
    /// The plain anchor's initial-offset role, live while the content overflows the view, makes every scroll step of a
    /// lazy stack cost about four times as much (a 200-message feed: ~15 bn instructions a pass of 150 steps against
    /// ~3.5 bn; `ChatFeedScrollCostTests`). Here the plain anchor holds only while the content fits the view (an empty
    /// or short chat, and the open of a long one); then only the size-change role stays, and a view that sat at the
    /// bottom is scrolled to the new bottom when the content grows (the size-change role alone does not hold it in a
    /// lazy stack). Before macOS 15 / iOS 18 the roles cannot be set apart and the plain anchor stays.
    ///
    /// `followsGrowth` false leaves the growth to the caller: a feed with its own follow logic, or one showing a
    /// focused row that a growth must not pull away from.
    func bottomAnchoredScroll(_ enabled: Bool = true, followsGrowth: Bool = true) -> some View {
        modifier(BottomAnchoredScroll(enabled: enabled, followsGrowth: followsGrowth))
    }
}

private struct BottomAnchoredScroll: ViewModifier {
    let enabled: Bool
    let followsGrowth: Bool

    func body(content: Content) -> some View {
        if !enabled {
            content
        } else if #available(macOS 15, iOS 18, *) {
            content.modifier(SplitRoles(followsGrowth: followsGrowth))
        } else {
            content.defaultScrollAnchor(.bottom)
        }
    }
}

@available(macOS 15, iOS 18, *)
private struct SplitRoles: ViewModifier {
    let followsGrowth: Bool
    /// The content is taller than the view: read after a layout, so the initial offset is applied by then.
    @State private var overflows = false
    @State private var position = ScrollPosition()
    /// The offset the view had while the content last fitted (negative: a short chat drawn at the bottom).
    @State private var fitOffset: CGFloat?

    /// What the modifier reads off the scroll view's geometry. The container already leaves out a bottom inset (a
    /// composer laid over the bottom: measured, a 400 pt view with a 108 pt inset reports a 292 pt container).
    private struct Metrics: Equatable {
        var content: CGFloat
        var offset: CGFloat
        /// The offset at which the content's bottom shows; at or below 0 the content fits the view.
        var bottomOffset: CGFloat

        init(_ geometry: ScrollGeometry) {
            content = geometry.contentSize.height
            offset = geometry.contentOffset.y
            bottomOffset = geometry.contentSize.height - geometry.containerSize.height
        }

        var overflows: Bool { bottomOffset > 0 }
        /// Within the following feed's own tolerance (`ChatFeedFollowTracker`'s epsilon).
        var atBottom: Bool { bottomOffset - offset <= 1 }
    }

    func body(content: Content) -> some View {
        let whileFits: UnitPoint? = overflows ? nil : .bottom
        content
            // While the content fits, the other two roles too: a short chat sits at the bottom.
            .defaultScrollAnchor(whileFits, for: .initialOffset)
            .defaultScrollAnchor(whileFits, for: .alignment)
            .defaultScrollAnchor(.bottom, for: .sizeChanges)
            .scrollPosition($position)
            .onScrollGeometryChange(for: Metrics.self, of: Metrics.init) { old, new in
                if overflows != new.overflows { overflows = new.overflows }
                if !new.overflows {
                    fitOffset = new.offset
                } else if let shift = fitOffset, old.overflows, new.content == old.content, new.offset != old.offset {
                    // macOS 26 moves a feed that just grew from fitting to overflowing once more, by the offset it
                    // had while it fitted (measured: -776 pt in an 800 pt view), leaving the open of a chat whose
                    // messages arrived late short of its bottom. Undo that one move; any other scroll ends the watch.
                    fitOffset = nil
                    if shift < -1, old.atBottom, abs(new.offset - old.offset - shift) <= 1 {
                        position.scrollTo(edge: .bottom)
                        return
                    }
                }
                // A lazy stack's size-change role alone lets a growing last row push the bottom out of view (it is
                // the initial-offset role that held it): a view that sat at the bottom follows the growth. Only
                // when the view itself did not move in the same update, so a reader's scroll (or a jump to a row)
                // that lands together with a height change is never undone.
                if followsGrowth, old.overflows, old.atBottom, new.content > old.content, new.offset == old.offset {
                    position.scrollTo(edge: .bottom)
                } else if position.edge != nil {
                    // The pull has landed: drop its target, or a later jump to a row would snap back to the bottom
                    // on the next content change.
                    position = ScrollPosition()
                }
            }
    }
}
