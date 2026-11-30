import SwiftUI
import WatchtowerCore

/// The Inbox list panel's keys (Inbox redesign spec §2 "Keys"), while the
/// panel has the keyboard (a row click or entering the Inbox gives it):
/// - ↑/↓ select the row above or below as the owner's pick
///   (`selectListEntry(byOwner: true)`), so its card is marked read once, as
///   a click does; rows folded away are skipped;
/// - ⌘↩ presses the selected waiting row's prominent button through that
///   button's own action (`InboxRowActions.primaryPress`): an Approve only
///   where the row offers it (STRIP-03), at the digest shown;
/// - Space marks the selected card read, as the row menu's Mark as Read
///   does. Go has no unread verb, so a read card stays read.
@MainActor
struct InboxListKeys {
    enum Key: Equatable {
        case up, down, primary, markRead
    }

    let vm: ActionStripViewModel

    /// The key `key` with `modifiers` is; nil for any other key or chord.
    /// A held arrow keeps moving; a held ⌘↩ or Space acts once.
    static func key(_ key: KeyEquivalent, modifiers: EventModifiers, isRepeat: Bool) -> Key? {
        let chord = modifiers.intersection([.command, .option, .control, .shift])
        switch (key, chord) {
        case (.upArrow, []): return .up
        case (.downArrow, []): return .down
        case (.return, .command): return isRepeat ? nil : .primary
        case (.space, []): return isRepeat ? nil : .markRead
        default: return nil
        }
    }

    /// Runs `key`; nil when it does nothing here (the key is not taken).
    func press(_ key: Key) -> Task<Void, Never>? {
        switch key {
        case .up, .down:
            guard let id = vm.adjacentListEntryID(key == .down ? 1 : -1) else { return nil }
            return Task { await vm.selectListEntry(id, byOwner: true) }
        case .primary:
            guard let entry = vm.selectedListEntry, entry.style == .ask,
                  let press = InboxRowActions.primaryPress(entry, card: vm.feedCard(entry.cardID), vm: vm),
                  !press.isBusy else { return nil }
            return Task { await press.perform() }
        case .markRead:
            guard let entry = vm.selectedListEntry, let card = vm.feedCard(entry.cardID),
                  vm.canMarkRead(card) else { return nil }
            return Task { await vm.markCardRead(card) }
        }
    }
}
