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
/// 1. the primary action — Approve only where the row's inline Approve is
///   offered (`InboxRowActions.approveDigest`, STRIP-03); Done for a
///   reminder (on the reminder) or a thread that is done in the list; else Open;
/// 2. Mark as Read while the card is unread and has a read mark (Go has no
///   unread verb, so nothing offers Mark as Unread);
/// 3. Move Automation to Folder ▸ for an artifact with an automation: its
///   first line says what moves ("Moves “<automation>” and its N cards"),
///   then the root and each folder shown (none under a hidden one);
/// 4. Done on an artifact's own row, at the version the row showed.
/// Needs approval's own recipe card is never marked read, moved or closed here.
enum InboxRowContextMenu {
    @MainActor
    static func items(for entry: InboxListEntry, vm: ActionStripViewModel) -> [InboxRowMenuItem] {
        guard let card = vm.feedCard(entry.cardID), let feed = vm.towerFeed else { return [] }
        let isApproval = card.approval != nil || card.cardKind == .approvalNative
        var items: [InboxRowMenuItem] = []
        if let title = primaryTitle(entry, card: card, isApproval: isApproval, vm: vm) {
            items.append(InboxRowMenuItem(title: title, command: .primary))
        }
        if !isApproval, vm.canMarkRead(card) {
            items.append(InboxRowMenuItem(title: "Mark as Read", command: .markRead))
        }
        if ActionStripViewModel.isMovable(card), let automation = card.automation {
            let cards = feed.cards.filter { $0.automation?.id == automation.id }.count
            items.append(InboxRowMenuItem(
                title: "Move Automation to Folder",
                children: [InboxRowMenuItem(title: movesLine(automation.name, cards: cards))]
                    + vm.moveDestinations.map { InboxRowMenuItem(title: $0.title, command: .moveTo(folderID: $0.id)) }))
        }
        if entry.refKey == nil, card.cardKind == .artifact, card.id.first == "o", !isApproval,
           !ActionStripViewModel.isReserved(card) {
            items.append(InboxRowMenuItem(title: "Done", command: .done))
        }
        return items
    }

    /// "Moves “Weekly mail roundup” and its 1 card" / "… its 9 cards".
    static func movesLine(_ automation: String, cards: Int) -> String {
        "Moves “\(automation)” and its \(cards) \(cards == 1 ? "card" : "cards")"
    }

    @MainActor
    private static func primaryTitle(
        _ entry: InboxListEntry, card: Card, isApproval: Bool, vm: ActionStripViewModel
    ) -> String? {
        if isApproval { return approveTarget(entry, card: card, vm: vm) == nil ? nil : "Approve" }
        if entry.refKey == nil, ActionStripViewModel.isReminder(card) {
            return ActionStripViewModel.reminderID(card) == nil ? "Open" : "Done"
        }
        if entry.refKey != nil, entry.nextStep == "Done" { return "Done" }
        return "Open"
    }

    @MainActor
    private static func approveTarget(
        _ entry: InboxListEntry, card: Card, vm: ActionStripViewModel
    ) -> (id: Int64, digest: String)? {
        guard let id = InboxRowActions.actionID(card),
              let digest = InboxRowActions.approveDigest(
                entry, card: card, record: vm.actionRows.first { $0.id == id }) else { return nil }
        return (id, digest)
    }

    /// Carries out `command` on row `entry`; `card` is the card as the menu
    /// showed it (its version for Done and Mark as Read).
    @MainActor
    static func perform(
        _ command: InboxRowMenuCommand, on entry: InboxListEntry, card: Card, vm: ActionStripViewModel
    ) async {
        switch command {
        case .primary:
            await primary(entry, card: card, vm: vm)
        case .markRead:
            await vm.markCardRead(card)
        case let .moveTo(folderID):
            await vm.moveCard(card.id, to: folderID)
        case .done:
            guard let id = Int64(card.id.dropFirst()) else { return }
            await vm.markOutputDone(id, contentHash: card.contentHash)
        }
    }

    @MainActor
    private static func primary(_ entry: InboxListEntry, card: Card, vm: ActionStripViewModel) async {
        if card.approval != nil || card.cardKind == .approvalNative {
            guard let target = approveTarget(entry, card: card, vm: vm) else { return }
            await vm.approve(target.id, digest: target.digest)
        } else if entry.refKey == nil, ActionStripViewModel.isReminder(card),
                  let id = ActionStripViewModel.reminderID(card) {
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

    @ViewBuilder
    func body(content: Content) -> some View {
        let card = vm.feedCard(entry.cardID)
        let menu = content.contextMenu {
            if let card {
                InboxRowMenuItems(items: InboxRowContextMenu.items(for: entry, vm: vm)) { command in
                    Task { await InboxRowContextMenu.perform(command, on: entry, card: card, vm: vm) }
                }
            }
        }
        // Only a row whose automation can move lifts a drag.
        if card.map(ActionStripViewModel.isMovable) ?? false {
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
