import Foundation

/// A composer edit: the new text and selection (UTF-16).
public struct ComposerTextEdit: Equatable, Sendable {
    public let text: String
    public let selection: NSRange
}

/// List editing in the composer (#2833 §4.1, G1): the next item on ⇧Enter (Mac) or Return (iPhone), nesting on Tab
/// and ⇧Tab. Markers: `- `, `* `, `• `, `N. `, `N) `, `- [ ] ` and `- [x] `; leading spaces are the nesting level.
/// After each edit the numbered items of the caret line's level that follow it are renumbered (D9). nil → not a list
/// edit; the caller does the plain thing.
public enum ComposerLists {
    /// On a marker line with content: a line break plus the same indent and the next marker (a non-empty selection is
    /// replaced first). On a bare marker: the marker goes and the line is left empty.
    public static func newline(text: String, selection: NSRange) -> ComposerTextEdit? {
        let base = (text as NSString).replacingCharacters(in: selection, with: "")
        var lines = base.components(separatedBy: "\n")
        let (index, start) = line(at: selection.location, in: lines)
        let line = lines[index] as NSString
        let column = selection.location - start
        guard let item = Item(lines[index]), column >= item.prefixLength else { return nil }
        if line.substring(from: item.prefixLength).trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            lines[index] = line.hasSuffix("\r") ? "\r" : ""  // a CRLF line end stays
            // The emptied item leaves the list: the items after it take its number.
            if let number = item.number { renumber(&lines, after: index, level: item.indent, from: number) }
            return ComposerTextEdit(text: lines.joined(separator: "\n"), selection: NSRange(location: start, length: 0))
        }
        let next = item.nextPrefix
        lines[index] = line.substring(to: column)
        lines.insert(next + line.substring(from: column), at: index + 1)
        if let number = item.number { renumber(&lines, after: index + 1, level: item.indent, from: number + 2) }
        let caret = selection.location + 1 + (next as NSString).length
        return ComposerTextEdit(text: lines.joined(separator: "\n"), selection: NSRange(location: caret, length: 0))
    }

    /// Two more leading spaces on the caret's marker line.
    public static func indent(text: String, selection: NSRange) -> ComposerTextEdit? {
        shift(text: text, selection: selection, by: 2)
    }

    /// Up to two leading spaces fewer on the caret's marker line; nil at level 0.
    public static func outdent(text: String, selection: NSRange) -> ComposerTextEdit? {
        shift(text: text, selection: selection, by: -2)
    }

    private static func shift(text: String, selection: NSRange, by delta: Int) -> ComposerTextEdit? {
        var lines = text.components(separatedBy: "\n")
        let index = line(at: selection.location, in: lines).index
        guard let item = Item(lines[index]) else { return nil }
        let level = max(0, item.indent + delta)
        guard level != item.indent else { return nil }
        let old = lines
        lines[index] = String(repeating: " ", count: level) + (lines[index] as NSString).substring(from: item.indent)
        var edits = [index: PrefixEdit(old: item.indent, new: level)]
        if let number = item.number {
            edits.merge(renumber(&lines, after: index, level: level, from: number + 1)) { first, _ in first }
        }
        let location = map(selection.location, from: old, to: lines, edits: edits, keepsLineStart: false)
        let end = map(NSMaxRange(selection), from: old, to: lines, edits: edits, keepsLineStart: selection.length > 0)
        return ComposerTextEdit(text: lines.joined(separator: "\n"),
                                selection: NSRange(location: location, length: end - location))
    }

    /// A line whose first `old` UTF-16 units were replaced by `new` ones (an indent or a renumbered marker).
    private struct PrefixEdit {
        let old: Int
        let new: Int
    }

    /// Where UTF-16 `offset` of `old` lands in `new` after `edits` (keyed by line): after an edited prefix it moves
    /// with the text, inside one it stays inside, clamped to the line start. With `keepsLineStart` (the end of a
    /// non-empty selection) the line start itself stays put, so the selection does not grow into the next line; a
    /// caret or a selection start there moves with the text.
    private static func map(
        _ offset: Int,
        from old: [String],
        to new: [String],
        edits: [Int: PrefixEdit],
        keepsLineStart: Bool
    ) -> Int {
        let (index, start) = line(at: offset, in: old)
        let newStart = new.prefix(index).reduce(0) { $0 + ($1 as NSString).length + 1 }
        let column = offset - start
        guard column > 0 || !keepsLineStart, let edit = edits[index] else { return newStart + column }
        return newStart + max(0, column + edit.new - edit.old)
    }

    /// The index of the line holding UTF-16 `offset`, and that line's start offset.
    private static func line(at offset: Int, in lines: [String]) -> (index: Int, start: Int) {
        var start = 0
        for (index, line) in lines.enumerated() {
            let end = start + (line as NSString).length
            if offset <= end || index == lines.count - 1 { return (index, start) }
            start = end + 1
        }
        return (0, 0)
    }

    /// Renumbers the numbered items of `level` after line `index`, from `number`, keeping each item's `.` or `)`.
    /// Deeper lines are skipped; a blank line, a shallower line or anything else at `level` ends the run.
    /// Returns the prefix edit of each renumbered line.
    @discardableResult
    private static func renumber(_ lines: inout [String], after index: Int, level: Int, from number: Int) -> [Int: PrefixEdit] {
        var next = number
        var edits: [Int: PrefixEdit] = [:]
        for current in lines.indices.dropFirst(index + 1) {
            let line = lines[current]
            if line.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { break }
            let indent = line.prefix { $0 == " " }.count
            if indent > level { continue }
            guard indent == level, let item = Item(line), let delimiter = item.delimiter else { break }
            let prefix = String(repeating: " ", count: level) + "\(next)\(delimiter) "
            lines[current] = prefix + (line as NSString).substring(from: item.prefixLength)
            edits[current] = PrefixEdit(old: item.prefixLength, new: (prefix as NSString).length)
            next += 1
        }
        return edits
    }

    /// A line's list marker.
    private struct Item {
        // A constant pattern: a failure here is a programming error, never a runtime condition to hide.
        // swiftlint:disable:next force_try
        private static let marker = try! NSRegularExpression(pattern: #"^( *)(?:(- \[[ xX]\] )|([-*•] )|([0-9]{1,9})([.)]) )"#)

        let indent: Int
        /// The UTF-16 length of the indent and the marker.
        let prefixLength: Int
        let number: Int?
        let delimiter: String?
        private let nextMarker: String

        init?(_ line: String) {
            let text = line as NSString
            guard let match = Self.marker.firstMatch(in: line, range: NSRange(location: 0, length: text.length))
            else { return nil }
            indent = match.range(at: 1).length
            prefixLength = match.range.length
            if match.range(at: 2).location != NSNotFound {
                (number, delimiter, nextMarker) = (nil, nil, "- [ ] ")
            } else if match.range(at: 3).location != NSNotFound {
                (number, delimiter, nextMarker) = (nil, nil, text.substring(with: match.range(at: 3)))
            } else {
                guard let value = Int(text.substring(with: match.range(at: 4))) else { return nil }
                let mark = text.substring(with: match.range(at: 5))
                (number, delimiter, nextMarker) = (value, mark, "\(value + 1)\(mark) ")
            }
        }

        /// The indent and marker of the item after this one.
        var nextPrefix: String { String(repeating: " ", count: indent) + nextMarker }
    }
}
