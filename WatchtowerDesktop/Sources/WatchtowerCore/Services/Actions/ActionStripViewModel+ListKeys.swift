import Foundation
import WatchtowerInterface

/// The list panel's ↑/↓ (Inbox redesign spec §2 "Keys", Task 11): the row
/// above or below among the rows the list draws. A folded Earlier's rows,
/// the threads behind a "▸ N more threads" fold and the rows of a closed
/// Older fold (Home switches §8) are not drawn, so the keys skip them; the
/// folds themselves are not rows.
extension ActionStripViewModel {
    /// Every listed row, in the list's order (Earlier's, the Older
    /// fold's and the rules' folded rows included, open or not).
    package var listEntries: [InboxListEntry] {
        listModel?.listedEntries ?? []
    }

    func isListed(entryID: String?) -> Bool {
        guard let entryID else { return false }
        return listEntries.contains { $0.id == entryID }
    }

    package var selectedListEntry: InboxListEntry? {
        guard let selectedEntryID else { return nil }
        return listEntries.first { $0.id == selectedEntryID }
    }

    /// The rows the list draws, in its order: an open Older fold's rows
    /// after Waiting for you's New rows, open folded rows last.
    package var shownListEntries: [InboxListEntry] {
        (listModel?.groups ?? []).filter { $0.group != .earlier || showsEarlier }.flatMap { group in
            group.entries + (group.olderFold.flatMap { $0.isOpen ? $0.entries : nil } ?? [])
        } + (foldedOpen ? listModel?.folded?.entries ?? [] : [])
    }

    /// Selects the row `offset` rows from the selected one as the owner's
    /// pick (↑/↓). The selection moves now, before the read mark is
    /// written, so a held arrow never picks the same row twice. The task
    /// writes the read mark (it does nothing for a read card); nil: past
    /// either end, nothing moved.
    package func selectAdjacentListEntry(_ offset: Int) -> Task<Void, Never>? {
        guard let id = adjacentListEntryID(offset) else { return nil }
        return selectListEntryNow(id, byOwner: true) ?? Task {}
    }

    /// The row `offset` rows from the selected one among the shown rows: the
    /// first row while none of them is selected, nil past either end.
    package func adjacentListEntryID(_ offset: Int) -> String? {
        let rows = shownListEntries
        guard let current = selectedEntryID.flatMap({ id in rows.firstIndex { $0.id == id } }) else {
            return rows.first?.id
        }
        let next = current + offset
        return rows.indices.contains(next) ? rows[next].id : nil
    }
}

/// The list's folds: Earlier's, and Waiting for you's Older fold on the Mac
/// (Home switches §8, D13), opened and closed by the owner and opened for a
/// selected older row, so a selection is never inside a closed fold.
extension ActionStripViewModel {
    /// The list's Waiting for you group; nil when nothing waits or before a feed.
    package var waitingGroup: InboxListGroup? {
        listModel?.groups.first { $0.group == .waiting }
    }

    /// The first waiting row the list draws: the first New row, else, while
    /// the Older fold is open, its first row; nil when none is drawn.
    var firstShownWaitingID: String? {
        guard let group = waitingGroup else { return nil }
        return group.entries.first?.id ?? group.olderFold.flatMap { $0.isOpen ? $0.entries.first?.id : nil }
    }

    /// The selected row is one of the Older fold's rows (open or not).
    var selectionInOlderFold: Bool {
        guard let selectedEntryID, let fold = waitingGroup?.olderFold else { return false }
        return fold.entries.contains { $0.id == selectedEntryID }
    }

    /// Runs `change` (a selection, a feed, a filter); when it moved the
    /// selection into the Older fold (another row selected there, or the
    /// selected row moved in by a read or a filter), the fold opens and the
    /// panel scrolls the row into view (`olderScrollRequests`). A selection that was already inside
    /// opens nothing, so this is never a standing condition.
    func openOlderFoldOnSelection(_ change: () -> Void) {
        let before = (id: selectedEntryID, inFold: selectionInOlderFold)
        change()
        guard selectionInOlderFold, before.id != selectedEntryID || !before.inFold else { return }
        olderOpen = true
        olderScrollRequests += 1
    }

    /// Earlier's fold pressed: shown rows fold (the owner's pick, saved), folded ones open.
    package func toggleEarlier() {
        if showsEarlier {
            earlierOpenedByRoute = false
            earlierFolded = true
        } else {
            earlierFolded = false
        }
    }

    /// The Older fold line pressed. Closing it with the selection inside moves
    /// the selection to the last New row (none when there is none), with
    /// no read mark, so a selection is never hidden and the fold does not
    /// reopen for it.
    package func toggleOlderFold() {
        guard olderOpen else {
            olderOpen = true
            return
        }
        let selectionInside = selectionInOlderFold
        olderOpen = false
        if selectionInside { _ = showListEntry(waitingGroup?.entries.last?.id) }
    }

    /// "Folded by your rules · N" pressed. Closing it with the selection
    /// inside gives way to the first waiting row, with no read mark, so a
    /// selection is never hidden.
    package func toggleFolded() {
        foldedOpen.toggle()
        guard !foldedOpen, let selectedEntryID,
              listModel?.folded?.entries.contains(where: { $0.id == selectedEntryID }) == true else { return }
        _ = showListEntry(firstShownWaitingID)
    }

    /// **Show 200 More**: the feed is read again for 200 rows past the ones
    /// it carries, and every later read asks for as many. A second press
    /// before the answer asks for the same.
    package func showMoreFolded() {
        guard let folded = listModel?.folded, folded.more > 0 else { return }
        foldedLimit = max(foldedLimit ?? 0, folded.received + Self.foldedStep)
        feedLoader?.reload()
    }

    nonisolated static let foldedStep = 200
}

extension InboxListModel {
    /// Every row of the list, in its order, folds open or not.
    package var listedEntries: [InboxListEntry] {
        groups.flatMap(\.listedEntries) + (folded?.entries ?? [])
    }
}

extension InboxListGroup {
    /// Every row the group lists, in its order: its own, then the Older
    /// fold's, open or not.
    package var listedEntries: [InboxListEntry] {
        entries + (olderFold?.entries ?? [])
    }
}

/// A primary button as the screen drew it (Inbox redesign spec §2 "Keys"):
/// its identity (what it presses, with the digest or version shown) and its
/// press, captured when it was drawn. ⌘↩ runs exactly this, so a feed that
/// landed after the draw can never be pressed unseen (STRIP-03).
package struct ShownPrimary {
    package let id: String
    package let perform: @MainActor () async -> Void

    package init(id: String, perform: @escaping @MainActor () async -> Void) {
        self.id = id
        self.perform = perform
    }

    /// The selected waiting row's inline button (`row:<entry id>`) and the
    /// card pane's (`card:<card id>`).
    package static func rowKey(_ entryID: String) -> String { "row:\(entryID)" }
    package static func cardKey(_ cardID: String) -> String { "card:\(cardID)" }
}

extension ActionStripViewModel {
    /// A primary button was drawn under `key`; nil: none there (or it is disabled).
    package func showPrimary(_ key: String, _ press: ShownPrimary?) {
        shownPrimaries[key] = press
    }

    /// The button drawn under `key` as `id` left the screen.
    package func hidePrimary(_ key: String, id: String?) {
        if shownPrimaries[key]?.id == id { shownPrimaries[key] = nil }
    }

    /// What ⌘↩ presses for the selected row: its own inline button when the
    /// row draws one, else the card pane's primary for the card the pane
    /// shows (`paneEntry`, also when another filter lists it).
    package var selectedShownPrimary: ShownPrimary? {
        guard let entry = paneEntry else { return nil }
        return shownPrimaries[ShownPrimary.rowKey(entry.id)] ?? shownPrimaries[ShownPrimary.cardKey(entry.cardID)]
    }
}
