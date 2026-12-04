import SwiftUI

/// The title row on top of a pane, as the Workbench draws it
/// (`WorkbenchTitleRow`): what leads it (a panel toggle, the name), the
/// controls after the name, and what sits at the trailing edge. The
/// controls take a lower layout priority than the name and spread to the
/// trailing slot, so the name takes what it needs of what they leave; with
/// fixed-size tabs and icons inside, a narrow pane truncates the name first
/// and never a tab. It draws no divider and sets no button style: the pane
/// under it and the caller decide those.
public struct KitPaneHeader<Leading: View, Center: View, Trailing: View>: View {
    let leading: Leading
    let center: Center
    let trailing: Trailing

    public init(
        @ViewBuilder leading: () -> Leading,
        @ViewBuilder center: () -> Center,
        @ViewBuilder trailing: () -> Trailing
    ) {
        self.leading = leading()
        self.center = center()
        self.trailing = trailing()
    }

    public var body: some View {
        HStack(spacing: Spacing.cozy) {
            leading
            HStack(spacing: Spacing.cozy) { center }
                .frame(maxWidth: .infinity, alignment: .leading)
                .layoutPriority(-1)
            trailing
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
    }
}
