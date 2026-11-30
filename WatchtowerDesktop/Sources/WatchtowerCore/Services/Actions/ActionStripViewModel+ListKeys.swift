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
