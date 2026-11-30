import Foundation
import WatchtowerInterface

/// The list panel's ↑/↓ (Inbox redesign spec §2 "Keys", Task 11): the row
/// above or below among the rows the list draws. A folded Earlier's rows and
/// the threads behind a "▸ N more threads" fold are not drawn, so the keys
/// skip them; the folds themselves are not rows.
extension ActionStripViewModel {
    /// The rows the list draws, in its order.
    package var shownListEntries: [InboxListEntry] {
        (listModel?.groups ?? []).filter { $0.group != .earlier || showsEarlier }.flatMap(\.entries)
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
