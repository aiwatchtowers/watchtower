import ChatWire
import Foundation
import WatchtowerChatText

/// What changed between two versions of an artifact, by lines or by table rows. Pure; call it off the main actor.
package enum ArtifactDiff {
    /// One line of the comparison: a changed line is the old one, removed, then the new one, added.
    package struct Line: Equatable, Sendable {
        package enum Kind: Sendable { case same, added, removed }

        package let kind: Kind
        package let text: String
        /// The changed words, as character offsets in `text`; empty where the whole line is the change.
        package var changed: [Range<Int>] = []
    }

    package struct Row: Equatable, Sendable {
        package struct Cell: Equatable, Sendable {
            package let text: String
            package var isChanged = false
        }

        package let kind: Line.Kind
        package var cells: [Cell]
    }

    /// Above this many lines (or rows) whole lines are marked; with more than this many left between the equal head and
    /// tail, that part is one removed and one added block.
    package static let maxWordLines = 20_000
    /// A part of the two texts is compared line by line up to this many pairs, such as 2,000 lines with 2,000: under a
    /// tenth of a second where every line changed (optimised build), and the time grows with their square.
    private static let maxPairs = 4_000_000

    package static func isAvailable(kind: String, hasPrevious: Bool, isEditing: Bool) -> Bool {
        hasPrevious && !isEditing && kind != "html" && kind != "event"
    }

    package static func lines(old: String, new: String) -> [Line] {
        let (old, new) = (split(old), split(new))
        let marksWords = max(old.count, new.count) <= maxWordLines
        return merge(old, new, line: { Line(kind: $0, text: $1) }, pair: marksWords ? markWords : { ($0, $1) })
    }

    package static func table(oldCSV: String, newCSV: String) -> [Row] {
        let (old, new) = (CSVTable.parse(oldCSV), CSVTable.parse(newCSV))
        let marksCells = max(old.count, new.count) <= maxWordLines
        let columns = marksCells ? Columns(old: old.first ?? [], new: new.first ?? []) : nil
        return merge(old, new, line: { kind, cells in Row(kind: kind, cells: cells.map { Row.Cell(text: $0) }) },
                     pair: { old, new in columns.map { $0.mark(old, new) } ?? (old, new) })
    }

    /// The reader takes any text; one that ends inside a quoted field is no table.
    package static func isTable(_ csv: String) -> Bool {
        csv.utf8.reduce(into: 0) { if $1 == UInt8(ascii: "\"") { $0 += 1 } }.isMultiple(of: 2)
    }

    // MARK: - Lines and words

    private static func split(_ text: String) -> [String] {
        var lines = text.split(omittingEmptySubsequences: false) { $0 == "\n" || $0 == "\r\n" || $0 == "\r" }.map(String.init)
        // The end of the last line is not one more line.
        if lines.last?.isEmpty == true { lines.removeLast() }
        return lines
    }

    private static func markWords(_ old: Line, _ new: Line) -> (Line, Line) {
        let segments = WordDiff.diff(before: old.text, after: new.text)
        // Nothing in common: two other lines, not one line with other words.
        guard segments.contains(where: { $0.kind == .same && !$0.text.allSatisfy(\.isWhitespace) }) else { return (old, new) }
        var (old, new) = (old, new)
        var (oldEnd, newEnd) = (0, 0)
        for segment in segments {
            let count = segment.text.count
            switch segment.kind {
            case .same: (oldEnd, newEnd) = (oldEnd + count, newEnd + count)
            case .removed:
                old.changed.append(oldEnd..<(oldEnd + count))
                oldEnd += count
            case .added:
                new.changed.append(newEnd..<(newEnd + count))
                newEnd += count
            }
        }
        return (old, new)
    }

    /// Which column of one version is which of the other, by the two header rows. Columns of one name are taken in their
    /// order; between columns found in both, one with another name in the same place is the same column.
    private struct Columns {
        /// For each column its place in the other version; nil: only this version has it.
        private var inNew: [Int?]
        private var inOld: [Int?]

        init(old: [String], new: [String]) {
            (inNew, inOld) = (old.map { _ in nil }, new.map { _ in nil })
            var (oldNext, newNext) = (0, 0)
            for match in ArtifactDiff.matches(old, new) + [Match(old: old.count, new: new.count)] {
                for (oldColumn, newColumn) in zip(oldNext..<match.old, newNext..<match.new) { join(oldColumn, newColumn) }
                if match.old < old.count { join(match.old, match.new) }
                (oldNext, newNext) = (match.old + 1, match.new + 1)
            }
        }

        private mutating func join(_ old: Int, _ new: Int) { (inNew[old], inOld[new]) = (new, old) }

        /// A cell is changed where the other row has another text in that column, or no cell. Cells past the header have
        /// no column: they go by their place after it.
        func mark(_ old: Row, _ new: Row) -> (Row, Row) {
            func marked(_ row: Row, against other: Row, _ places: [Int?], _ otherCount: Int) -> Row {
                var row = row
                for index in row.cells.indices {
                    let place = index < places.count ? places[index] : otherCount + index - places.count
                    let text = place.flatMap { $0 < other.cells.count ? other.cells[$0].text : nil }
                    row.cells[index].isChanged = text != row.cells[index].text
                }
                return row
            }
            return (marked(old, against: new, inNew, inOld.count), marked(new, against: old, inOld, inNew.count))
        }
    }

    // MARK: - The comparison

    /// The equal elements stay; between them come the removed ones, then the added ones, paired by position.
    private static func merge<Element: Hashable, Item>(
        _ old: [Element], _ new: [Element], line: (Line.Kind, Element) -> Item, pair: (Item, Item) -> (Item, Item)
    ) -> [Item] {
        var items: [Item] = []
        items.reserveCapacity(max(old.count, new.count))
        var (oldNext, newNext) = (0, 0)
        for match in matches(old, new) + [Match(old: old.count, new: new.count)] {
            var removed = old[oldNext..<match.old].map { line(.removed, $0) }
            var added = new[newNext..<match.new].map { line(.added, $0) }
            for index in 0..<min(removed.count, added.count) {
                // The result of a cancelled comparison is not shown.
                if Task.isCancelled { return [] }
                (removed[index], added[index]) = pair(removed[index], added[index])
            }
            items += removed
            items += added
            if match.old < old.count { items.append(line(.same, old[match.old])) }
            (oldNext, newNext) = (match.old + 1, match.new + 1)
        }
        return items
    }

    private struct Match { let old: Int, new: Int }

    /// The equal elements of both, in order. The equal head and tail are cut first. What is left is compared as a whole up
    /// to `maxPairs`; above that, elements that occur once on each side split it into short parts.
    private static func matches<Element: Hashable>(_ old: [Element], _ new: [Element]) -> [Match] {
        var ids: [Element: Int] = [:]
        func id(_ element: Element) -> Int {
            if let id = ids[element] { return id }
            ids[element] = ids.count
            return ids.count - 1
        }
        let (old, new) = (old.map(id), new.map(id))
        let (head, tail) = equalEnds(old[...], new[...])
        let (oldMiddle, newMiddle) = (old[head..<(old.count - tail)], new[head..<(new.count - tail)])
        var found = (0..<head).map { Match(old: $0, new: $0) }
        if oldMiddle.count * newMiddle.count <= maxPairs {
            found += matchesBetween(oldMiddle, newMiddle)
        } else if max(oldMiddle.count, newMiddle.count) <= maxWordLines {
            var (oldStart, newStart) = (head, head)
            for anchor in anchors(oldMiddle, newMiddle) + [Match(old: oldMiddle.endIndex, new: newMiddle.endIndex)] {
                found += matchesBetween(old[oldStart..<anchor.old], new[newStart..<anchor.new])
                if anchor.old < oldMiddle.endIndex { found.append(anchor) }
                (oldStart, newStart) = (anchor.old + 1, anchor.new + 1)
                if Task.isCancelled { return [] }
            }
        }
        return found + (0..<tail).reversed().map { Match(old: old.count - 1 - $0, new: new.count - 1 - $0) }
    }

    private static func equalEnds(_ old: ArraySlice<Int>, _ new: ArraySlice<Int>) -> (head: Int, tail: Int) {
        let shorter = min(old.count, new.count)
        var (head, tail) = (0, 0)
        while head < shorter, old[old.startIndex + head] == new[new.startIndex + head] { head += 1 }
        while tail < shorter - head, old[old.endIndex - 1 - tail] == new[new.endIndex - 1 - tail] { tail += 1 }
        return (head, tail)
    }

    /// The longest run of elements that occur once on each side and keep their order.
    private static func anchors(_ old: ArraySlice<Int>, _ new: ArraySlice<Int>) -> [Match] {
        func once(_ part: ArraySlice<Int>) -> [Int: Int] {
            var places: [Int: Int?] = [:]
            for index in part.indices { places[part[index]] = .some(places[part[index]] == nil ? index : nil) }
            return places.compactMapValues { $0 }
        }
        let (oldPlaces, newPlaces) = (once(old), once(new))
        let common = old.indices.compactMap { index in
            oldPlaces[old[index]] == index ? newPlaces[old[index]].map { Match(old: index, new: $0) } : nil
        }
        // `ends[n]`: the run of n + 1 matches that ends the earliest; `before`: the match before each in its run.
        var ends: [Int] = []
        var before = [Int?](repeating: nil, count: common.count)
        for index in common.indices {
            var (low, high) = (0, ends.count)
            while low < high {
                let middle = (low + high) / 2
                if common[ends[middle]].new < common[index].new { low = middle + 1 } else { high = middle }
            }
            before[index] = low > 0 ? ends[low - 1] : nil
            if low == ends.count { ends.append(index) } else { ends[low] = index }
        }
        var run: [Match] = []
        var next = ends.last
        while let index = next {
            run.append(common[index])
            next = before[index]
        }
        return run.reversed()
    }

    private static func matchesBetween(_ old: ArraySlice<Int>, _ new: ArraySlice<Int>) -> [Match] {
        let (head, tail) = equalEnds(old, new)
        let (oldMiddle, newMiddle) = (old.dropFirst(head).dropLast(tail), new.dropFirst(head).dropLast(tail))
        var found = (0..<head).map { Match(old: old.startIndex + $0, new: new.startIndex + $0) }
        if !oldMiddle.isEmpty, !newMiddle.isEmpty, oldMiddle.count * newMiddle.count <= maxPairs {
            var (removed, added) = (Set<Int>(), Set<Int>())
            for change in newMiddle.difference(from: oldMiddle) {
                switch change {
                case .remove(let offset, _, _): removed.insert(offset)
                case .insert(let offset, _, _): added.insert(offset)
                }
            }
            let kept = zip(oldMiddle.indices.filter { !removed.contains($0 - oldMiddle.startIndex) },
                           newMiddle.indices.filter { !added.contains($0 - newMiddle.startIndex) })
            found += kept.map { Match(old: $0, new: $1) }
        }
        return found + (0..<tail).reversed().map { Match(old: old.endIndex - 1 - $0, new: new.endIndex - 1 - $0) }
    }
}
