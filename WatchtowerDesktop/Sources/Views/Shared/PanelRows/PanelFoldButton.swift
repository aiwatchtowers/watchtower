import SwiftUI

/// A fold in a panel list, as the Workbench's "▸ N closed" draws it, shared
/// with the Inbox list (#2427): a secondary title ("Earlier", "Outside the
/// app"; empty draws none), then a quiet button "▸ N" with an optional unit
/// ("▸ 3 more threads", "▸ 12 closed"); ▾ while unfolded.
struct PanelFoldButton: View {
    let title: String
    let count: Int
    var unit: String?
    let isFolded: Bool
    /// The tooltip, over the whole fold (title and button); nil draws none.
    var help: String?
    let toggle: () -> Void

    init(
        title: String,
        count: Int,
        unit: String? = nil,
        isFolded: Bool,
        help: String? = nil,
        toggle: @escaping () -> Void
    ) {
        self.title = title
        self.count = count
        self.unit = unit
        self.isFolded = isFolded
        self.help = help
        self.toggle = toggle
    }

    /// The button's text: "▸ 9", "▸ 3 more threads".
    static func label(count: Int, unit: String?, isFolded: Bool) -> String {
        let arrow = isFolded ? "▸" : "▾"
        guard let unit, !unit.isEmpty else { return "\(arrow) \(count)" }
        return "\(arrow) \(count) \(unit)"
    }

    var body: some View {
        if let help {
            fold.help(help)
        } else {
            fold
        }
    }

    @ViewBuilder private var fold: some View {
        if title.isEmpty {
            button
        } else {
            HStack(spacing: Spacing.small) {
                Text(title).font(.caption2).foregroundStyle(.secondary)
                button
            }
        }
    }

    private var button: some View {
        Button(action: toggle) {
            Text(Self.label(count: count, unit: unit, isFolded: isFolded)).font(.caption2)
        }
        .buttonStyle(.kitQuiet)
        .foregroundStyle(.secondary)
    }
}
