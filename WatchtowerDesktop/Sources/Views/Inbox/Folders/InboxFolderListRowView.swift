import SwiftUI
import WatchtowerCore

/// One list row: the unread dot, the title with its summary, the "updated …"
/// line under it.
struct InboxFolderListRowView: View {
    let row: InboxFolderListRow
    /// The context menu when the row has no ⋯ of its own (an artifact's ⋯).
    var contextEntries: [InboxMenuEntry] = []
    /// A press in the row's own ⋯ (`row.menu`) or its context menu.
    var onMenu: (InboxMenuCommand) -> Void = { _ in }

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Circle()
                .fill(row.unread ? Color.accentColor : .clear)
                .frame(width: IconSize.stateDot, height: IconSize.stateDot)
                .accessibilityHidden(!row.unread)
                .accessibilityLabel("Unread")
            VStack(alignment: .leading, spacing: Spacing.tight) {
                HStack(alignment: .firstTextBaseline, spacing: Spacing.small) {
                    Text(row.title)
                        .font(.callout.weight(row.unread ? .semibold : .regular))
                        .lineLimit(1)
                    if !row.summary.isEmpty {
                        Text("· \(row.summary)")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                if !row.detail.isEmpty {
                    Text(row.detail)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
            }
            if !row.menu.isEmpty {
                Spacer(minLength: Spacing.small)
                InboxMoreMenu(entries: row.menu, help: "More for \(row.title)", onCommand: onMenu)
            }
        }
        .padding(.vertical, Spacing.small)
        .accessibilityElement(children: row.menu.isEmpty ? .combine : .contain)
        .contextMenu {
            let entries = row.menu.isEmpty ? contextEntries : row.menu
            if !entries.isEmpty { InboxMenuItems(entries: entries, onCommand: onMenu) }
        }
    }
}
