import SwiftUI
import UniformTypeIdentifiers
import WatchtowerCore
import WatchtowerInterface

/// The list panel's header (Inbox redesign, mockup §1 and §3), the Workbench
/// switcher's pattern: "Inbox ⌄" with the filter's name opens the menu of
/// filters and folders; `?` opens the reaction commands, "+" a new
/// automation.
struct InboxListSwitcher: View {
    let vm: ActionStripViewModel
    var showsCheatSheetButton = true
    var onCheatSheet: () -> Void = {}
    var onNewAutomation: () -> Void = {}
    var onOpenAux: (InboxAuxPane) -> Void = { _ in }
    @State private var showsMenu = false
    /// A list row dragged over the header: the menu opens, so its folders
    /// can take the drop.
    @State private var dragHovers = false

    var body: some View {
        HStack(spacing: Spacing.compact) {
            Button { showsMenu.toggle() } label: {
                HStack(spacing: Spacing.small) {
                    Text("Inbox").font(.headline)
                    Image(systemName: "chevron.down")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    Text(vm.listModel?.title ?? "All")
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                    Spacer(minLength: 0)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("Show a folder")
            .accessibilityLabel("Inbox, \(vm.listModel?.title ?? "All")")
            .onDrop(of: [.inboxCard], isTargeted: $dragHovers) { _ in false }
            .onChange(of: dragHovers) { _, hovers in
                if hovers { showsMenu = true }
            }
            .popover(isPresented: $showsMenu, arrowEdge: .bottom) {
                InboxListSwitcherMenu(vm: vm, onOpenAux: { pane in
                    showsMenu = false
                    onOpenAux(pane)
                }, onPicked: { showsMenu = false })
                .popoverSurface()
            }
            if showsCheatSheetButton {
                Button(action: onCheatSheet) {
                    Image(systemName: "questionmark.circle")
                }
                .buttonStyle(.kitIcon(isOn: false))
                .help("Reaction commands")
                .accessibilityLabel("Reaction commands")
                .accessibilityIdentifier("actionStrip.cheatSheetButton")
            }
            Button(action: onNewAutomation) {
                Image(systemName: "plus")
            }
            .buttonStyle(.kitIcon(isOn: false))
            .help("New Automation")
            .accessibilityLabel("New Automation")
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
    }
}

/// The "Inbox ⌄" menu (mockup §3): All, Needs approval, Waiting for me with
/// their waiting counts; the owner folders (`InboxFolderMenu`, so a folder
/// is renamed, moved, hidden or deleted here as before, and a list row
/// dropped on one moves its automation there); then New Folder…, Learned
/// Rules, Assistant Profile and Show Hidden Folders (INBOX-05).
struct InboxListSwitcherMenu: View {
    let vm: ActionStripViewModel
    var onOpenAux: (InboxAuxPane) -> Void = { _ in }
    /// A filter or folder was picked: the menu closes.
    var onPicked: () -> Void = {}

    /// The menu's width (the mockup's).
    private static let width: CGFloat = 280

    var body: some View {
        let menu = vm.folderMenu
        VStack(alignment: .leading, spacing: Spacing.tight) {
            ForEach(InboxSwitcherFilters.entries(vm)) { entry in
                filterRow(entry)
            }
            Divider().padding(.vertical, Spacing.small)
            InboxFolderMenu(content: menu.content, ownerFoldersOnly: true, onAction: handle)
                .frame(maxHeight: 320)
                .fixedSize(horizontal: false, vertical: true)
            Divider().padding(.vertical, Spacing.small)
            Group {
                footerButton("New Folder…") { menu.beginCreate(parent: nil) }
                    .disabled(menu.isReadOnly)
                footerButton("Learned Rules") { onOpenAux(.learnedRules) }
                footerButton("Assistant Profile") { onOpenAux(.profile) }
                footerButton(menu.showsHidden ? "Hide Hidden Folders" : "Show Hidden Folders") {
                    menu.showsHidden.toggle()
                }
            }
        }
        .padding(Spacing.regular)
        .frame(width: Self.width)
    }

    private func filterRow(_ entry: InboxSwitcherFilters.Entry) -> some View {
        let current = vm.listFilter == entry.filter
        return Button {
            vm.setListFilter(entry.filter)
            onPicked()
        } label: {
            HStack(spacing: Spacing.compact) {
                Image(systemName: entry.symbol)
                    .foregroundStyle(Color.accentColor)
                    .frame(width: IconSize.header)
                    .accessibilityHidden(true)
                Text(entry.title).font(.callout.weight(current ? .semibold : .regular))
                Spacer(minLength: Spacing.small)
                if entry.count >= 1 {
                    Text("\(entry.count)")
                        .font(.caption.weight(.semibold))
                        .monospacedDigit()
                        .foregroundStyle(Color.accentColor)
                        .accessibilityLabel("\(entry.count) waiting")
                }
            }
            .kitRow(isSelected: current)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(current ? .isSelected : [])
    }

    private func footerButton(_ title: String, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            Text(title).frame(maxWidth: .infinity, alignment: .leading)
        }
        .buttonStyle(.kitQuiet)
    }

    /// The folder rows' presses: a pick is the list's filter; the rest is
    /// the folder menu's own (fields, writes, drags), as the old column did.
    private func handle(_ action: InboxFolderMenuAction) {
        let menu = vm.folderMenu
        switch action {
        case let .select(id):
            vm.setListFilter(vm.listFilter(forFolder: id))
            onPicked()
        case let .toggleExpanded(id): menu.toggleExpanded(id)
        case .newFolder: menu.beginCreate(parent: nil)
        case .newArtifact: break
        case let .draftChanged(title): menu.editDraft(title)
        case .commitDraft: Task { await menu.commitDraft() }
        case .cancelDraft: menu.cancelDraft()
        case let .confirmDelete(id): Task { await menu.delete(id) }
        case .cancelDelete: menu.cancelDelete()
        case let .menu(folderID, command): Task { _ = await menu.perform(command, folderID: folderID) }
        case let .beginDrag(id): menu.beginDrag(id)
        case let .dragOver(drop): menu.dragOver(drop)
        case let .drop(dragged, drop): Task { await menu.drop(dragged, onto: drop) }
        case .endDrag: menu.endDrag()
        case let .dropCard(cardID, folderID): Task { await vm.moveCard(cardID, to: folderID) }
        }
    }
}

/// The menu's three filters and their waiting counts: All's is the badge
/// (Go's `waiting` over the shown folders), Needs approval's its folder's,
/// Waiting for me's the waiting rows its list holds.
enum InboxSwitcherFilters {
    struct Entry: Identifiable, Equatable {
        let filter: InboxListFilter
        let title: String
        let symbol: String
        /// What waits under the filter (drawn in the accent).
        let count: Int
        var id: String { title }
    }

    @MainActor
    static func entries(_ vm: ActionStripViewModel) -> [Entry] {
        let feed = vm.towerFeed
        let badge = feed.map { InboxRootModel(feed: $0, platform: .mac).badge } ?? 0
        let approvals = feed?.folders.first { $0.kind == .approvals }?.waiting ?? 0
        let waitingForMe = feed.map { feed in
            InboxListModel(feed: feed, filter: .waitingForMe, platform: .mac, hidden: InboxHiddenRows(), now: Date())
                .groups.first { $0.group == .waiting }?.count ?? 0
        } ?? 0
        return [
            Entry(filter: .all, title: "All", symbol: "tray", count: badge),
            Entry(filter: .needsApproval, title: "Needs approval", symbol: "checkmark.circle", count: approvals),
            Entry(filter: .waitingForMe, title: "Waiting for me", symbol: "quote.bubble", count: waitingForMe)
        ]
    }
}

/// The in-process type a dragged list row travels as (its card id), dropped
/// on a folder of the "Inbox ⌄" menu.
extension UTType {
    static let inboxCard = UTType(exportedAs: "com.watchtower.inbox-card", conformingTo: .data)
}

/// A list row's drag: its card id out, and back from a drop's data.
enum InboxCardDrop {
    static func provider(_ cardID: String) -> NSItemProvider {
        let provider = NSItemProvider()
        provider.registerDataRepresentation(
            forTypeIdentifier: UTType.inboxCard.identifier, visibility: .ownProcess
        ) { completion in
            completion(Data(cardID.utf8), nil)
            return nil
        }
        return provider
    }

    /// The card id a drop carried; nil for no data or not text.
    nonisolated static func cardID(from data: Data?) -> String? {
        guard let data, let text = String(bytes: data, encoding: .utf8), !text.isEmpty else { return nil }
        return text
    }
}
