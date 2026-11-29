import Foundation

/// Claude Code's spinner word as its terminal screen shows it, for the
/// Workchat live line (#2466): `✻ Pondering… (12s · ↑ 1.2k tokens · esc to interrupt)`
/// gives "Pondering…", custom `spinnerVerbs` included. A line counts only
/// with a spinner glyph first, a word ending in "…" (or "..."), and a
/// parenthesised status that names the interrupt key or starts with a time;
/// anything else (output, the prompt box, a Codex screen) gives nil.
package enum ClaudeSpinnerVerb {
    /// A longer word is not a spinner verb: nil, the line keeps "Working…".
    package static let maxLength = 40
    /// The glyphs Claude Code's spinner cycles through (macOS and other terminals).
    private static let glyphs: Set<Character> = ["·", "✢", "✳", "✶", "✻", "✽", "*", "∗", "✺", "✹", "✸", "✷"]

    /// The bottom-most spinner word on the screen, nil without one.
    package static func verb(in lines: [String]) -> String? {
        lines.reversed().lazy.compactMap(verb(line:)).first
    }

    /// The spinner word of one screen line, ending in "…"; nil when the line is not the spinner.
    package static func verb(line: String) -> String? {
        var rest = Substring(line).drop(while: \.isWhitespace)
        guard let glyph = rest.first, glyphs.contains(glyph) else { return nil }
        rest = rest.dropFirst()
        guard rest.first?.isWhitespace == true, let open = rest.firstIndex(of: "(") else { return nil }
        let head = rest[..<open].trimmingCharacters(in: .whitespaces)
        let word: Substring
        if head.hasSuffix("…") {
            word = head.dropLast()
        } else if head.hasSuffix("...") {
            word = head.dropLast(3)
        } else {
            return nil
        }
        let verb = word.trimmingCharacters(in: .whitespaces)
        guard !verb.isEmpty, verb.count <= maxLength, !verb.hasSuffix("."), !verb.contains("…"),
              liveStatus(rest[rest.index(after: open)...]) else { return nil }
        return verb + "…"
    }

    /// The status after the word: "esc to interrupt" (any key) or a leading time ("12s", "1m 3s").
    private static func liveStatus(_ status: Substring) -> Bool {
        let text = status.trimmingCharacters(in: .whitespaces)
        if text.lowercased().contains("to interrupt") { return true }
        let digits = text.prefix(while: \.isNumber)
        guard !digits.isEmpty, let unit = text.dropFirst(digits.count).first else { return false }
        return "smh".contains(unit)
    }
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
