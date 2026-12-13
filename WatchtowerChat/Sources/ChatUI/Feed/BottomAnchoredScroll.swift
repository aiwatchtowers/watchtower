import SwiftUI

public extension View {
    /// Opens a scroll view at its content's bottom and keeps the bottom in place while the content grows: what
    /// `.defaultScrollAnchor(.bottom)` does, without its scroll cost.
    ///
    /// The plain anchor's initial-offset role stays live after the open, and with it every scroll step of a lazy
    /// stack costs about four times as much (a 200-message feed: ~15 bn instructions a pass of 150 steps against
    /// ~3.5 bn; `ChatFeedScrollCostTests`). Here that role holds only until the view first appears; the size-change
    /// role stays. Before macOS 15 / iOS 18 the roles cannot be set apart and the plain anchor stays.
    ///
    /// `hasContent` false keeps the initial-offset role on: a view that appears empty and gets its rows later still
    /// opens on them at the very bottom.
    func bottomAnchoredScroll(_ enabled: Bool = true, hasContent: Bool = true) -> some View {
        modifier(BottomAnchoredScroll(enabled: enabled, hasContent: hasContent))
    }
}

private struct BottomAnchoredScroll: ViewModifier {
    let enabled: Bool
    let hasContent: Bool
    /// Set once the view has laid out its first content at the initial offset.
    @State private var opened = false

    func body(content: Content) -> some View {
        let anchor: UnitPoint? = enabled ? .bottom : nil
        if #available(macOS 15, iOS 18, *) {
            content
                .defaultScrollAnchor(opened ? nil : anchor, for: .initialOffset)
                .defaultScrollAnchor(anchor, for: .sizeChanges)
                // A task runs after its update's layout: the initial offset is applied by then.
                .task(id: hasContent) {
                    if hasContent { opened = true }
                }
        } else {
            content.defaultScrollAnchor(anchor)
        }
    }
}
