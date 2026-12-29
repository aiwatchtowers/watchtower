import Foundation
import WatchtowerChatText

/// What a target chat's prompt and reply hold only while its brainstorm is
/// open (quiet start, part 3). Pure text, no database: the mark is read by
/// `ChatConversationQueries.brainstorm`.
package enum TargetBrainstorm {
    /// Stands directly before `ChatQuestionsContract.promptBlock`, which has
    /// to end the prompt.
    package static let promptBlock = """
        BRAINSTORM: The owner wants to think this target through before it is worked on.
        Ask at most three questions, one at a time, each about what would change the
        target most. Offer ready answers where they fit. When the owner says "Enough,
        write it down", or after the third answer, stop asking. Then propose the text
        of the target with an update_intent action in propose mode. Never apply it
        yourself. Set a due date only if the owner named one.
        """

    /// The reply as it is stored (D21): `prose` with the text of every
    /// proposed Intent the prose does not already hold, quoted after it and
    /// before the reply's question card. "" when there is neither.
    /// `targetID` is the chat's own target.
    package static func reply(prose: String, actions: [ProposedAction], targetID: Int) -> String {
        let (words, question) = splitBeforeQuestion(prose)
        let said = [words, afterQuestion(question)].map(padded)
        let proposed = actions.compactMap { action -> String? in
            guard let (label, text) = proposedText(action, targetID: targetID) else { return nil }
            let words = padded(text)
            guard !said.contains(where: { $0.contains(words) }) else { return nil }
            return "\(label)\n\(quoted(text))"
        }
        guard !proposed.isEmpty else { return prose }
        return ([words] + proposed + [question]).filter { !$0.isEmpty }.joined(separator: "\n\n")
    }

    /// The Intent an action would write, and the line it stands under.
    private static func proposedText(_ action: ProposedAction, targetID: Int) -> (label: String, text: String)? {
        switch action.type {
        case .updateIntent:
            guard let text = trimmed(action.text) else { return nil }
            guard let other = action.targetId, other != targetID else { return ("Proposed text:", text) }
            return ("Proposed text for #\(other):", text)
        case .createChildTarget:
            guard let text = trimmed(action.intent) else { return nil }
            // One line, whatever the title holds: a line break in it could start a block.
            return ("Proposed text of “\(collapsed(action.text ?? ""))”:", text)
        default:
            return nil
        }
    }

    /// Every line quoted, so a fenced block in the text is never a card. A line
    /// break of the text stays one on screen: two spaces at the end of a line
    /// make a Markdown hard break. A fenced block keeps its lines anyway.
    private static func quoted(_ text: String) -> String {
        let lines = text.split(omittingEmptySubsequences: false, whereSeparator: \.isNewline)
        var fence: Substring?
        let quoted = lines.enumerated().map { index, line in
            let wasInside = fence != nil
            if let open = fence {
                if closes(line, open) { fence = nil }
            } else {
                fence = fenceMark(line)
            }
            let breaks = !wasInside && fence == nil && !isBlank(line) && index + 1 < lines.count && !isBlank(lines[index + 1])
            return "> \(line)" + (breaks ? "  " : "")
        }
        return quoted.joined(separator: "\n")
    }

    /// A run of the same mark, at least as long, with nothing after it.
    private static func closes(_ line: Substring, _ open: Substring) -> Bool {
        guard let mark = fenceMark(line), mark.hasPrefix(open) else { return false }
        return isBlank(line[mark.endIndex...])
    }

    /// The run of back ticks or tildes that opens or closes a fenced block on this line.
    private static func fenceMark(_ line: Substring) -> Substring? {
        let start = line.drop { $0 == " " }
        guard let mark = start.first, mark == "`" || mark == "~" else { return nil }
        let run = start.prefix { $0 == mark }
        return run.count >= 3 ? run : nil
    }

    private static func isBlank(_ line: Substring) -> Bool { line.allSatisfy(\.isWhitespace) }

    /// The prose after the question block's closing fence.
    private static func afterQuestion(_ question: String) -> String {
        guard let close = question.range(of: "\n```") else { return "" }
        return String(question[close.upperBound...])
    }

    /// The reply cut before its question block, the last one that starts a line.
    private static func splitBeforeQuestion(_ prose: String) -> (words: String, question: String) {
        var limit = prose.endIndex
        while let found = prose.range(of: ChatQuestionParser.fence, options: .backwards, range: prose.startIndex..<limit) {
            if found.lowerBound == prose.startIndex || prose[prose.index(before: found.lowerBound)].isNewline {
                return (prose[..<found.lowerBound].trimmingCharacters(in: .whitespacesAndNewlines),
                        String(prose[found.lowerBound...]))
            }
            limit = found.lowerBound
        }
        return (prose, "")
    }

    private static func trimmed(_ text: String?) -> String? {
        let text = (text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        return text.isEmpty ? nil : text
    }

    private static func collapsed(_ text: String) -> String {
        text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
    }

    /// Collapsed, between spaces: only whole words match.
    private static func padded(_ text: String) -> String { " \(collapsed(text)) " }
}
