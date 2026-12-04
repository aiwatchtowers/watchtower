import SwiftUI

/// The selected row's fill in a panel list, as the Workbench's ask stack
/// draws it, shared by `PanelAskRow` and `PanelSessionRow` (no kit token has
/// these values). An unselected row draws no layer at all.
enum PanelRowSelection {
    static var radius: CGFloat { 5 }
    static var opacity: Double { 0.15 }
    static var fill: Color { Color.accentColor.opacity(opacity) }
}

extension View {
    /// The panel row's selection fill behind the row while `isSelected`.
    @ViewBuilder
    func panelRowSelection(_ isSelected: Bool) -> some View {
        if isSelected {
            background(PanelRowSelection.fill, in: RoundedRectangle(cornerRadius: PanelRowSelection.radius))
        } else {
            self
        }
    }
}
