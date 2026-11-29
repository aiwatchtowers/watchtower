import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// One item of a list row's context menu; `children` make a submenu.
struct InboxRowMenuItem: Equatable {
    let title: String
    /// nil: a line that is not a choice (the move's "Moves … and its N cards").
    var command: InboxRowMenuCommand?
    var children: [Self] = []
}

enum InboxRowMenuCommand: Hashable {
    /// The row's own first action: Approve, Done, or Open.
    case primary
    case markRead
    /// Move Automation to Folder ▸ (`ActionStripViewModel.moveCard`).
    case moveTo(folderID: Int64)
    /// The card's own Done (an artifact).
    case done
}

/// A list row's context menu (Inbox redesign Task 9), in order:
/// 1. the primary action — Approve only where the row may decide
///    (`canDecideInline`), never for an approval whose content must be
///    seen; Done for a reminder or a thread that is done in the list; else Open;
/// 2. Mark as Read while the card is unread and has a read mark (Go has no
///    unread verb, so nothing offers Mark as Unread);
/// 3. Move Automation to Folder ▸ for an artifact with an automation: its
///    first line says what moves ("Moves “<automation>” and its N cards"),
///    then the root and each shown owner folder;
/// 4. Done on an artifact's own row.
enum InboxRowContextMenu {
    @MainActor
    static func items(for entry: InboxListEntry, vm: ActionStripViewModel) -> [InboxRowMenuItem] {
        guard let card = vm.feedCard(entry.cardID) else { return [] }
        let isApproval = card.approval != nil || card.cardKind == .approvalNative
        var items: [InboxRowMenuItem] = []
        if let title = primaryTitle(entry, card: card, isApproval: isApproval) {
            items.append(InboxRowMenuItem(title: title, command: .primary))
        }
        if !isApproval, vm.canMarkRead(card.id) {
            items.append(InboxRowMenuItem(title: "Mark as Read", command: .markRead))
        }
        if ActionStripViewModel.isMovable(card), let automation = card.automation {
            let cards = vm.towerFeed?.cards.filter { $0.automation?.id == automation.id }.count ?? 1
            let folders = vm.folderMenu.content.rows.filter { $0.kind != .approvals && !$0.hidden }
            items.append(InboxRowMenuItem(
                title: "Move Automation to Folder",
                children: [InboxRowMenuItem(title: "Moves “\(automation.name)” and its \(cards) cards")]
                    + folders.map { InboxRowMenuItem(title: $0.title, command: .moveTo(folderID: $0.id)) }))
        }
        if entry.refKey == nil, card.cardKind == .artifact, card.id.first == "o", !isApproval {
            items.append(InboxRowMenuItem(title: "Done", command: .done))
        }
        return items
    }

    private static func primaryTitle(_ entry: InboxListEntry, card: Card, isApproval: Bool) -> String? {
        if isApproval { return entry.canDecideInline ? "Approve" : nil }
        if entry.refKey == nil, card.cardKind == .reminder { return "Done" }
        if entry.refKey != nil, entry.nextStep == "Done" { return "Done" }
        return "Open"
    }

    /// Carries out `command` on the row `entry`.
    @MainActor
    static func perform(_ command: InboxRowMenuCommand, on entry: InboxListEntry, vm: ActionStripViewModel) async {
        guard let card = vm.feedCard(entry.cardID) else { return }
        switch command {
        case .primary:
            await primary(entry, card: card, vm: vm)
        case .markRead:
            await vm.markCardRead(card.id)
        case let .moveTo(folderID):
            await vm.moveCard(card.id, to: folderID)
        case .done:
            guard let id = Int64(card.id.dropFirst()) else { return }
            await vm.markOutputDone(id)
        }
    }

    @MainActor
    private static func primary(_ entry: InboxListEntry, card: Card, vm: ActionStripViewModel) async {
        if card.approval != nil || card.cardKind == .approvalNative {
            guard entry.canDecideInline, let id = InboxRowActions.actionID(card),
                  let record = vm.actionRows.first(where: { $0.id == id }) else { return }
            await vm.approve(id, shownArgs: record.argsJSON)
        } else if entry.refKey == nil, card.cardKind == .reminder, let id = Int64(card.id.dropFirst()) {
            await vm.markReminderDone(id)
        } else if entry.refKey != nil, entry.nextStep == "Done",
                  let facts = card.refFacts.first(where: { InboxRefRowModel.key($0) == entry.refKey }) {
            let model = InboxRefRowModel(facts: facts, platform: .mac, grants: Grants(permissions: true, typing: true))
            guard let done = InboxRowActions.threadPresses(model).first(where: { $0.label == "Done" }) else { return }
            await vm.pressThread(entry.id, verb: done.verb)
        } else {
            await vm.selectListEntry(entry.id, byOwner: true)
        }
    }
}

/// The context menu and the drag of a list row: the drag carries its card,
/// which a folder of the "Inbox ⌄" menu takes (`InboxCardDrop`).
struct InboxRowMenuModifier: ViewModifier {
    let vm: ActionStripViewModel
    let entry: InboxListEntry
    var onCardAction: (InboxCardCommand) -> Void = { _ in }

    @ViewBuilder
    func body(content: Content) -> some View {
        let menu = content.contextMenu {
            InboxRowMenuItems(items: InboxRowContextMenu.items(for: entry, vm: vm)) { command in
                Task { await InboxRowContextMenu.perform(command, on: entry, vm: vm) }
            }
        }
        // Only a row whose automation can move lifts a drag.
        if vm.feedCard(entry.cardID).map(ActionStripViewModel.isMovable) ?? false {
            menu.onDrag { InboxCardDrop.provider(entry.cardID) }
        } else {
            menu
        }
    }
}

/// `InboxRowMenuItem`s as menu items.
struct InboxRowMenuItems: View {
    let items: [InboxRowMenuItem]
    let onCommand: (InboxRowMenuCommand) -> Void

    var body: some View {
        ForEach(Array(items.enumerated()), id: \.offset) { _, item in
            if item.children.isEmpty {
                Button(item.title) {
                    if let command = item.command { onCommand(command) }
                }
                .disabled(item.command == nil)
            } else {
                Menu(item.title) {
                    Self(items: item.children, onCommand: onCommand)
                }
            }
        }
    }
}
