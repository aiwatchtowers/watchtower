import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// A Today or Earlier row (mockup §1): the sessions panel's row
/// (`PanelSessionRow`) — the dot (unread blue, read hollow), the title, the
/// coloured status, one description line, and at the end the time and the
/// history link ("▸ 30 days", which opens the brief).
struct InboxSessionRow: View {
    let vm: ActionStripViewModel
    let entry: InboxListEntry
    let isSelected: Bool
    var onCardAction: (InboxCardCommand) -> Void = { _ in }
    let open: () -> Void

    var body: some View {
        Button(action: open) {
            PanelSessionRow(
                dot: entry.dot == .unread ? .filled(InboxTone.blue.color) : .hollow,
                title: entry.title,
                status: entry.status,
                statusSymbol: nil,
                statusTint: entry.statusTone.color,
                detail: entry.detail.isEmpty ? nil : entry.detail,
                isSelected: isSelected,
                dotLabel: entry.dot == .unread ? "Unread" : nil,
                selectionInset: Spacing.small
            ) {
                trailing
            }
            .padding(.horizontal, Spacing.small)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .modifier(InboxRowMenuModifier(vm: vm, entry: entry, onCardAction: onCardAction))
        .help(entry.title)
        .accessibilityAddTraits(isSelected ? .isSelected : [])
    }

    private var trailing: some View {
        HStack(spacing: Spacing.small) {
            if !entry.meta.isEmpty {
                Text(entry.meta).font(.caption2).foregroundStyle(.secondary).lineLimit(1).fixedSize()
            }
            if let link = entry.historyLink {
                Button("▸ \(link)", action: open)
                    .buttonStyle(.kitQuiet)
                    .font(.caption2)
                    .help("Past days")
            }
        }
    }
}
