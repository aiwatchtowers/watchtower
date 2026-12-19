import Foundation

/// Which rows a `BottomUpScroll` feed draws outside its lazy stack: the newest one and the rows before it that are
/// still on screen (#3251).
///
/// A lazy stack guesses the height of the rows it has not laid out from the rows it shows. A long reply that grows in
/// it changes that guess at every step, and each new guess lays the feed out again. Outside, it changes nothing.
///
/// A row that goes into the lazy stack is built anew and loses its state (a half-typed card edit, picked answers), so
/// it goes only once it is off screen, where a lazy stack drops a row's state anyway. Each row outside costs a little
/// at every step, so rows do not stay there longer.
@MainActor
final class NewestRows {
    /// More rows than this at once are a loaded page or a catch-up, not a talk: only the newest one stays outside.
    static let most = 24

    /// The oldest row outside the lazy stack, and the newest row it was chosen for.
    private var first: String?
    private var last: String?

    /// How many of the newest `ids` (oldest first) stand outside the lazy stack. The choice changes only with the
    /// newest row, so asking again in the same pass gives the same answer.
    func count(of ids: [String], isOnScreen: (String) -> Bool) -> Int {
        guard let newest = ids.last else {
            first = nil
            last = nil
            return 0
        }
        var start = first.flatMap { ids.lastIndex(of: $0) } ?? ids.count - 1
        if ids.count - start > Self.most { start = ids.count - 1 }
        if newest != last {
            while start < ids.count - 1, !isOnScreen(ids[start]) { start += 1 }
        }
        first = ids[start]
        last = newest
        return ids.count - start
    }
}
