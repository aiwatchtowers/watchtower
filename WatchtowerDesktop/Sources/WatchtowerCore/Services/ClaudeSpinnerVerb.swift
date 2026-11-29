import Foundation

/// Claude Code's spinner word as its terminal screen shows it, for the
/// Workchat live line (#2466): `✻ Pondering… (12s · ↑ 1.2k tokens · esc to interrupt)`
/// gives "Pondering…", custom `spinnerVerbs` included. Only the status area
/// counts: the rows just above the prompt box (`statusArea`), never the
/// transcript higher up. A line there counts with a spinner glyph in column 0
/// or 1, a word ending in "…" (or "..."), and either nothing after it (the
/// early-turn form) or a parenthesised status that names the interrupt key,
/// starts with a time or with "thinking" (a narrow pane's status); anything
/// else (the prompt box, a Codex screen) gives nil.
package enum ClaudeSpinnerVerb {
    /// A longer word is not a spinner verb: nil, the line keeps "Working…".
    package static let maxLength = 40
    /// Without a prompt box on screen, only this many bottom rows of the last block count.
    package static let fallbackRows = 3
    /// The live prompt box is the input area: at most this many non-blank
    /// rows (hints, mode, context left) may follow its bottom border. A box
    /// with more under it is one quoted higher up in the transcript.
    package static let footerRows = 4
    /// The glyphs Claude Code's spinner cycles through (macOS and other
    /// terminals), and `●`, its reduced-motion spinner.
    private static let glyphs: Set<Character> = ["·", "✢", "✳", "✶", "✻", "✽", "*", "∗", "✺", "✹", "✸", "✷", "●"]
    private static let rule: Set<Character> = ["─", "━"]
    private static let promptMarks: Set<Character> = [">", "❯"]

    /// The spinner word of the screen's status area, bottom row first; nil without one.
    package static func verb(in lines: [String]) -> String? {
        statusArea(lines).reversed().lazy.compactMap(verb(line:)).first
    }

    /// The rows the spinner can be on: the block of non-blank rows directly
    /// above Claude Code's live prompt box (`promptBoxTop`), blank rows
    /// between them skipped. Without a live box, the last `fallbackRows` rows
    /// of the bottom block.
    package static func statusArea(_ lines: [String]) -> ArraySlice<String> {
        let top = promptBoxTop(lines)
        var end = top ?? lines.endIndex
        while end > lines.startIndex, isBlank(lines[end - 1]) { end -= 1 }
        var start = end
        while start > lines.startIndex, !isBlank(lines[start - 1]) { start -= 1 }
        if top == nil { start = max(start, end - fallbackRows) }
        return lines[start..<end]
    }

    /// The spinner word of one screen line, ending in "…"; nil when the line is not the spinner.
    package static func verb(line: String) -> String? {
        let indent = line.prefix { $0 == " " }.count
        guard indent <= 1 else { return nil }
        var rest = Substring(line).dropFirst(indent)
        guard let glyph = rest.first, glyphs.contains(glyph) else { return nil }
        rest = rest.dropFirst()
        guard rest.first?.isWhitespace == true, let (word, after) = splitAtEllipsis(rest) else { return nil }
        let verb = word.trimmingCharacters(in: .whitespaces)
        guard !verb.isEmpty, verb.count <= maxLength, !verb.hasSuffix(".") else { return nil }
        let status = after.drop(while: \.isWhitespace)
        if let open = status.first {
            guard open == "(", liveStatus(status.dropFirst()) else { return nil }
        }
        return verb + "…"
    }

    /// The text before the ellipsis that ends the word and the text after
    /// it: the first ellipsis the line's end or its status ("(") follows. A
    /// word may hold parentheses (`Checking (tests)… (12s)`) and an ellipsis
    /// of its own (`Wait... for it… (3s)`). The first such one, not the last:
    /// a status cut off after its own ellipsis (`(12s · esc to…`) stays the status.
    private static func splitAtEllipsis(_ text: Substring) -> (Substring, Substring)? {
        var index = text.startIndex
        while index < text.endIndex {
            let tail = text[index...]
            let length = tail.hasPrefix("…") ? 1 : (tail.hasPrefix("...") ? 3 : 0)
            if length > 0 {
                let after = tail.dropFirst(length)
                let next = after.drop(while: \.isWhitespace).first
                if next == nil || next == "(" { return (text[..<index], after) }
            }
            index = text.index(after: index)
        }
        return nil
    }

    /// The status after the word: "esc to interrupt" (any key), a leading
    /// time ("12s", "1m 3s") or a leading "thinking" (`(thinking)` in a narrow pane).
    private static func liveStatus(_ status: Substring) -> Bool {
        let text = status.trimmingCharacters(in: .whitespaces)
        let lower = text.lowercased()
        if lower.contains("to interrupt") || lower.hasPrefix("thinking") { return true }
        let digits = text.prefix(while: \.isNumber)
        guard !digits.isEmpty, let unit = text.dropFirst(digits.count).first else { return false }
        return "smh".contains(unit)
    }

    /// The index of the live prompt box's top row: a border (`╭…`) or a
    /// rule (`───`) with the `>` prompt line right under it, whose bottom
    /// border (`╰…` or a rule) has at most `footerRows` non-blank rows after
    /// it, none of them a spinner line (Claude Code draws its spinner above
    /// the box, so a box with one under it was quoted in the output). nil
    /// when no box sits at the bottom of the screen.
    private static func promptBoxTop(_ lines: [String]) -> Int? {
        lines.indices.dropLast().last { index in
            guard isBoxTop(lines[index]), isPromptLine(lines[index + 1]),
                  let bottom = lines[(index + 2)...].firstIndex(where: isBoxBottom) else { return false }
            let after = lines[(bottom + 1)...].filter { !isBlank($0) }
            return after.count <= footerRows && !after.contains { verb(line: $0) != nil }
        }
    }

    private static func isBoxTop(_ line: String) -> Bool {
        let text = line.trimmingCharacters(in: .whitespaces)
        return text.hasPrefix("╭") || isRule(text)
    }

    private static func isBoxBottom(_ line: String) -> Bool {
        let text = line.trimmingCharacters(in: .whitespaces)
        return text.hasPrefix("╰") || isRule(text)
    }

    private static func isRule(_ text: String) -> Bool { text.count >= 3 && text.allSatisfy(rule.contains) }

    private static func isPromptLine(_ line: String) -> Bool {
        let text = line.trimmingCharacters(in: CharacterSet(charactersIn: "│┃").union(.whitespaces))
        return text.first.map(promptMarks.contains) ?? false
    }

    private static func isBlank(_ line: String) -> Bool { line.allSatisfy(\.isWhitespace) }
}

/// The spinner word kept for the current turn, so one missed screen read does
/// not flip the live line back to "Working…": a read that finds none keeps
/// the last word, a new turn (conversation or `turn_at` changed) or an ended
/// one drops it.
package struct SpinnerVerbMemory: Equatable, Sendable {
    package private(set) var verb: String?
    private var turn: Turn?

    private struct Turn: Equatable, Sendable {
        var conversation: String
        var turnAt: Date?
    }

    package init() {}

    /// One poll: `read` is this poll's screen word, `live` its snapshot.
    package mutating func update(read: String?, live: SessionFeedLive?) {
        guard let live, live.turnActive else {
            self = Self()
            return
        }
        let current = Turn(conversation: live.conversation, turnAt: live.turnAt)
        if current != turn {
            turn = current
            verb = nil
        }
        if let read { verb = read }
    }
}
