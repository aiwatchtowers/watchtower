import Foundation

/// Pure submit logic for the chat-first target-creation composer
/// (`CreateTargetSheet`). Lives in Core so it is testable without the app
/// target — the sheet has no tests, and new logic must not accrete on the
/// View (spec §9.5).
package enum TargetComposerLogic {
    /// Hard cap for a derived provisional title, in characters.
    package static let titleCap = 120

    /// Provisional title for the mechanically-created target row: the first
    /// non-empty line of the composer text, trimmed, hard-capped at
    /// `titleCap` characters on a word boundary (an ellipsis marks the cut).
    /// A single unbroken token longer than the cap falls back to a hard cut.
    package static func deriveTitle(from text: String) -> String {
        title(ofLine: firstLine(of: text))
    }

    /// The first non-empty line of `text`, trimmed.
    private static func firstLine(of text: String) -> String {
        text
            .components(separatedBy: .newlines)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .first { !$0.isEmpty } ?? ""
    }

    private static func title(ofLine line: String) -> String {
        guard line.count > titleCap else { return line }
        let hardCut = String(line.prefix(titleCap))
        if let lastSpace = hardCut.lastIndex(where: { $0.isWhitespace }) {
            let wordCut = String(hardCut[..<lastSpace])
                .trimmingCharacters(in: .whitespaces)
            if !wordCut.isEmpty { return wordCut + "…" }
        }
        return hardCut + "…"
    }

    /// What Create writes (quiet start, part 3): the title is
    /// `deriveTitle(from:)`, the Intent everything after the first non-empty
    /// line — its inner blank lines kept, the blank lines at its start and end
    /// dropped. A line too long for the title opens the Intent whole, so no
    /// character of the text is lost.
    package static func split(_ text: String) -> (title: String, intent: String) {
        // A pasted CRLF is one line break, not a line and a blank one.
        var lines = text.replacingOccurrences(of: "\r\n", with: "\n").components(separatedBy: .newlines)
        func isBlank(_ line: String) -> Bool { line.trimmingCharacters(in: .whitespaces).isEmpty }
        guard let first = lines.firstIndex(where: { !isBlank($0) }) else { return ("", "") }
        let line = lines[first].trimmingCharacters(in: .whitespaces)
        let title = title(ofLine: line)
        lines.removeFirst(first + 1)
        while let last = lines.last, isBlank(last) { lines.removeLast() }
        guard title == line else {
            // The cut line and what followed it, as written.
            return (title, ([line] + lines).joined(separator: "\n"))
        }
        while let head = lines.first, isBlank(head) { lines.removeFirst() }
        return (title, lines.joined(separator: "\n"))
    }

    /// Whether two brainstorm texts are the same brainstorm (D14). The sheet
    /// sends the text as written and the page the title, a blank line and
    /// the Intent, so the blank lines between the two do not count; every
    /// other character does. Blank texts are no brainstorm.
    package static func isSameBrainstorm(_ one: String, _ other: String) -> Bool {
        func asThePageSendsIt(_ text: String) -> String {
            let parts = split(text.trimmingCharacters(in: .whitespacesAndNewlines))
            return brainstormText(title: parts.title, intent: parts.intent)
        }
        let first = asThePageSendsIt(one)
        return !first.isEmpty && first == asThePageSendsIt(other)
    }

    /// What Brainstorm on a target's page sends: the title, a blank line and
    /// the Intent; the title alone when there is no Intent. A title `split`
    /// cut is left out when the Intent still opens with the whole line.
    package static func brainstormText(title: String, intent: String) -> String {
        let title = title.trimmingCharacters(in: .whitespacesAndNewlines)
        let intent = intent.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !intent.isEmpty else { return title }
        guard !title.isEmpty else { return intent }
        let opening = firstLine(of: intent)
        if opening != title, self.title(ofLine: opening) == title { return intent }
        return "\(title)\n\n\(intent)"
    }
}
