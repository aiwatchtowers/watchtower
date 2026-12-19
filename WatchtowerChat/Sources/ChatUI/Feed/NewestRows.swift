import SwiftUI

/// Which rows a `BottomUpScroll` feed draws outside its lazy stack: the newest one and the rows before it that are
/// still near the reader (#3251).
///
/// A lazy stack guesses the height of the rows it has not laid out from the rows it shows. A long reply that grows in
/// it changes that guess at every step, and each new guess lays the feed out again. Outside, it changes nothing.
///
/// A row that goes into the lazy stack is built anew and loses its state (a half-typed card edit, picked answers), so
/// it goes only once it is as far away as a lazy stack drops a row's state anyway (`kept`). Each row outside costs a
/// little at every step, so rows do not stay there longer.
///
/// Outside, a row is laid out however far away the reader is. So with the reader `far` from the newest row all rows
/// are in the lazy stack, which skips it. It comes out again once it is in view: its height is known then, and the
/// text being read does not move.
@MainActor
final class NewestRows {
    /// More rows than this at once are a loaded page or a catch-up, not a talk: only the newest one stays outside.
    static let most = 24

    /// How far off screen a row keeps its state, in view heights: on the Mac a lazy stack drops it at the edge, on
    /// the iPhone within a screen or two of it.
    #if os(macOS)
    static let kept: CGFloat = 0
    #else
    static let kept: CGFloat = 2
    #endif

    /// How far the newest row is from the reader when it needs no layout, in view heights.
    static let far: CGFloat = 2

    /// The oldest row outside the lazy stack, and the newest row it was chosen for.
    private var first: String?
    private var last: String?
    /// All rows are in the lazy stack.
    private var isAway = false

    /// The count for a feed at `place`. The view that asks is drawn again as soon as the newest row is back in view:
    /// later the reader may have opened something in it, and coming out of the lazy stack would close it.
    func count(of ids: [String], at place: BottomUpPlace) -> Int {
        _ = place.returns.count
        let count = count(of: ids, screensAway: place.screensAway)
        place.awaitReturn(to: isAway ? ids.last : nil)
        return count
    }

    /// How many of the newest rows stand outside the lazy stack. `ids` are oldest first; `screensAway` is nil for a
    /// row that is not laid out. Rows go into the lazy stack only with a new newest row, or all at once.
    func count(of ids: [String], screensAway: (String) -> CGFloat?) -> Int {
        guard let newest = ids.last else {
            (first, last, isAway) = (nil, nil, false)
            return 0
        }
        // None of the rows drawn last time is left: another chat.
        if let last, !ids.contains(last) { (first, isAway) = (nil, false) }
        if isAway {
            guard screensAway(newest) == 0 else {
                last = newest
                return 0
            }
            isAway = false
        } else if let last, let away = screensAway(last), away > Self.far {
            (first, self.last, isAway) = (nil, newest, true)
            return 0
        }
        var start = first.flatMap { ids.lastIndex(of: $0) } ?? ids.count - 1
        if ids.count - start > Self.most { start = ids.count - 1 }
        if newest != last {
            while start < ids.count - 1, (screensAway(ids[start]) ?? 0) > Self.kept { start += 1 }
        }
        first = ids[start]
        last = newest
        return ids.count - start
    }
}
