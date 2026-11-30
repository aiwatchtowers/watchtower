import SwiftUI
import WatchtowerCore

/// The Inbox list panel's keys (Inbox redesign spec §2 "Keys"), while the
/// panel has the keyboard (a row click or the list's first appearance gives it):
/// - ↑/↓ select the row above or below as the owner's pick
///   (`selectListEntry(byOwner: true)`), so its card is marked read once, as
///   a click does; rows folded away are skipped;
/// - ⌘↩ presses the primary button drawn for the selected row, as drawn
///   (`ShownPrimary`): the waiting row's own (`InboxRowActions.primaryPress`,
///   an Approve only where the row offers it, STRIP-03, at the digest shown),
///   else the card pane's primary for its card;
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
            return vm.selectAdjacentListEntry(key == .down ? 1 : -1)
        case .primary:
            // The button as drawn, never one rebuilt from a newer feed (STRIP-03).
            guard let shown = vm.selectedShownPrimary else { return nil }
            return Task { await shown.perform() }
        case .markRead:
            guard let entry = vm.selectedListEntry, let card = vm.feedCard(entry.cardID),
                  vm.canMarkRead(card) else { return nil }
            return Task { await vm.markCardRead(card) }
        }
    }
}

/// Keeps a drawn primary button in `ActionStripViewModel.shownPrimaries`
/// while it is on screen, at the press it was drawn with: ⌘↩ runs that.
/// A nil press (none drawn, or disabled) leaves nothing to press.
struct ShowsPrimary: ViewModifier {
    let vm: ActionStripViewModel?
    let key: String
    let press: ShownPrimary?

    func body(content: Content) -> some View {
        content
            .onAppear { vm?.showPrimary(key, press) }
            .onChange(of: press?.id) { vm?.showPrimary(key, press) }
            // The same view now draws another card or row: the old one's
            // press leaves with it, so ⌘↩ on it presses nothing.
            .onChange(of: key) { old, new in
                vm?.showPrimary(old, nil)
                vm?.showPrimary(new, press)
            }
            .onDisappear { vm?.hidePrimary(key, id: press?.id) }
    }
}

extension EnvironmentValues {
    /// The Inbox whose ⌘↩ the card pane's primary button answers
    /// (`ShowsPrimary`); nil outside the Inbox (Automations, shots).
    @Entry var inboxShownPrimaries: ActionStripViewModel?
}

extension InboxCardAction {
    /// A card's ⌘↩ button (`ShowsPrimary`): its first prominent action that
    /// is not a target proposal, as `InboxCardButtons` and the blocks draw it.
    static func shownPrimary(
        _ actions: [Self], card: AutomationOutputCard, isDisabled: (Self) -> Bool, press: @escaping (Self) -> Void
    ) -> ShownPrimary? {
        guard let action = actions.first(where: { action in
            if case .target = action.kind { return false }
            return action.primary
        }), !isDisabled(action) else { return nil }
        return ShownPrimary(id: "card:o\(card.id):\(action.index):\(card.contentHash)") { press(action) }
    }
}
