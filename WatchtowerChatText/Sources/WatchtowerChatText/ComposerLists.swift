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
        if line.substring(from: item.prefixLength).trimmingCharacters(in: .whitespaces).isEmpty {
            lines[index] = ""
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
        let (index, start) = line(at: selection.location, in: lines)
        guard let item = Item(lines[index]) else { return nil }
        let level = max(0, item.indent + delta)
        guard level != item.indent else { return nil }
        let line = lines[index] as NSString
        lines[index] = String(repeating: " ", count: level) + line.substring(from: item.indent)
        if let number = item.number { renumber(&lines, after: index, level: level, from: number + 1) }
        let location = max(start, selection.location + level - item.indent)
        return ComposerTextEdit(text: lines.joined(separator: "\n"),
                                selection: NSRange(location: location, length: selection.length))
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
    private static func renumber(_ lines: inout [String], after index: Int, level: Int, from number: Int) {
        var next = number
        for current in lines.indices.dropFirst(index + 1) {
            let line = lines[current]
            if line.trimmingCharacters(in: .whitespaces).isEmpty { return }
            let indent = line.prefix { $0 == " " }.count
            if indent > level { continue }
            guard indent == level, let item = Item(line), let delimiter = item.delimiter else { return }
            lines[current] = String(repeating: " ", count: level) + "\(next)\(delimiter) "
                + (line as NSString).substring(from: item.prefixLength)
            next += 1
        }
    }

    /// A line's list marker.
    private struct Item {
        private static let marker = try? NSRegularExpression(pattern: #"^( *)(?:(- \[[ xX]\] )|([-*•] )|([0-9]{1,9})([.)]) )"#)

        let indent: Int
        /// The UTF-16 length of the indent and the marker.
        let prefixLength: Int
        let number: Int?
        let delimiter: String?
        private let nextMarker: String

        init?(_ line: String) {
            let text = line as NSString
            guard let match = Self.marker?.firstMatch(in: line, range: NSRange(location: 0, length: text.length))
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
