import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The card pane's title row (Inbox redesign mockup §1, §2, §7), the
/// Workbench session view's (`KitPaneHeader`, as `WorkbenchTitleRow`): the
/// list toggle, the card's title, its segments (Card | Automation, or Today
/// | History | Automation for the brief; no tab row for a single one), then
/// the icons: Tune and ⋯. There is no Go to… here (C14).
struct InboxCardHeader: View {
    let vm: ActionStripViewModel
    let title: String
    /// The Tune panel's toggle and whether it is open; nil draws no Tune
    /// icon (Task 19 builds the panel and passes it).
    var tune: (isOpen: Bool, toggle: () -> Void)?
    /// A card is on screen: segments and ⋯. Off while the list's header
    /// opened Learned Rules, Assistant Profile or the cheat sheet.
    var showsCardControls = true

    var body: some View {
        KitPaneHeader {
            Button { vm.listPanelHidden.toggle() } label: {
                Image(systemName: "sidebar.leading")
            }
            .help(vm.listPanelHidden ? "Show List Panel (⌥⌘S)" : "Hide List Panel (⌥⌘S)")
            .accessibilityLabel(vm.listPanelHidden ? "Show List Panel" : "Hide List Panel")
            Text(title)
                .font(.headline)
                .lineLimit(1)
                .help(title)
        } center: {
            let segments = showsCardControls ? vm.cardSegments : []
            if segments.count > 1 {
                KitSegmentedPicker(
                    title: "Card view",
                    selection: Binding(get: { vm.shownSegment }, set: { vm.cardSegment = $0 }),
                    segments: segments.map { KitSegment(value: $0, title: $0.title) })
            }
        } trailing: {
            HStack(spacing: Spacing.small) {
                if let tune {
                    Button(action: tune.toggle) { Image(systemName: "slider.horizontal.3") }
                        .buttonStyle(.kitIcon(isOn: tune.isOpen))
                        .help("Tune the Inbox")
                        .accessibilityLabel("Tune")
                }
                if showsCardControls { moreMenu }
            }
        }
        .buttonStyle(.borderless)
    }

    /// ⋯: the row menu's card items (Mark as Read, Move Automation to
    /// Folder ▸, Done) on the card shown; none while nothing can be done.
    @ViewBuilder
    private var moreMenu: some View {
        let items = Self.menuItems(vm: vm)
        if !items.isEmpty, let entry = vm.selectedListEntry, let card = vm.selectedCard {
            Menu {
                InboxRowMenuItems(items: items) { command in
                    Task { await InboxRowContextMenu.perform(command, on: entry, card: card, vm: vm) }
                }
            } label: {
                Image(systemName: "ellipsis")
            }
            .menuStyle(.button)
            .buttonStyle(.kitIcon(isOn: false))
            .menuIndicator(.hidden)
            .fixedSize()
            .help("Card actions")
            .accessibilityLabel("Card actions")
        }
    }

    /// The selected row's menu without its primary press, which the status
    /// bar carries (Task 9's `InboxRowContextMenu`, so the words and the
    /// conflict copy are the row's).
    static func menuItems(vm: ActionStripViewModel) -> [InboxRowMenuItem] {
        guard !vm.selectedCardGone, let entry = vm.selectedListEntry else { return [] }
        return InboxRowContextMenu.items(for: entry, vm: vm).filter { $0.command != .primary }
    }
}
