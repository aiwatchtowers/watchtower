import SwiftUI

/// The slim bar on top of a pane's working area, as the Workbench session
/// strip draws it (`WorkbenchSessionStrip`): the leading slot (a live dot,
/// a menu, crumbs), a gap, and the trailing slot (`KitStripToggle`s and
/// buttons), in caption text at the small control size. It draws no
/// divider: the pane puts a `Divider()` under it, as the Workbench does.
public struct KitPaneStrip<Leading: View, Trailing: View>: View {
    let leading: Leading
    let trailing: Trailing

    public init(@ViewBuilder leading: () -> Leading, @ViewBuilder trailing: () -> Trailing) {
        self.leading = leading()
        self.trailing = trailing()
    }

    public var body: some View {
        HStack(spacing: Spacing.regular) {
            leading
            Spacer(minLength: Spacing.small)
            trailing
        }
        .font(.caption)
        .controlSize(.small)
        .padding(.horizontal, Spacing.regular)
        .padding(.vertical, Spacing.tight)
    }
}

/// One view toggle drawn by `SegmentedToggleStyle`, with its own hover
/// highlight: the Workbench header's Session | Board | Files tabs and the
/// session strip's Terminal / Report / Review. It draws no capsule, so a
/// row of them shares one: put `.segmentCapsule()` around the row, or
/// around a single toggle that stands alone (the strip's). Without
/// `systemImage` it is a title-only segment. `width` is the button's whole
/// width with the capsule of a toggle that stands alone (`StripButton.width`
/// in the session strip); without it the button is as wide as its title.
public struct KitStripToggle: View {
    let title: String
    let systemImage: String?
    @Binding var isOn: Bool
    let help: String
    let width: CGFloat?
    @State private var isHovered = false

    public init(_ title: String, systemImage: String? = nil, isOn: Binding<Bool>, help: String, width: CGFloat? = nil) {
        self.title = title
        self.systemImage = systemImage
        _isOn = isOn
        self.help = help
        self.width = width
    }

    public var body: some View {
        Toggle(isOn: $isOn) {
            if let systemImage {
                Label(title, systemImage: systemImage)
            } else {
                Label { Text(title) } icon: { EmptyView() }
            }
        }
        .toggleStyle(SegmentedToggleStyle(
            showsIcon: systemImage != nil, width: width.map { $0 - 2 * Spacing.tight }, isHovered: isHovered
        ) { isHovered = $0 })
        .help(help)
    }
}
