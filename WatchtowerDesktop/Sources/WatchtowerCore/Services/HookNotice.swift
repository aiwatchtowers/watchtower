import Foundation
import GRDB

/// The one sentence a row's start notice (`terminal_sessions.start_notice`)
/// says about hooks that did not go in, for an agent launched per session.
/// Go twin, a dual path: `withHookNotice` and `recordHookNotice`
/// (internal/sessionstart/session_args.go); `HookNoticeTests` runs the cases
/// of Go's `TestWithHookNotice`.
///
/// Writers of the column: Go's starts (the place, the setup command, this
/// sentence) and the Desktop's launches (this sentence alone). Each write
/// holds only while the notice is the one that was read, so another
/// writer's text is never lost.
package enum HookNotice {
    static func head(_ displayName: String) -> String {
        "Watchtower's \(displayName) hooks are not installed, so the board will not follow this session: "
    }

    static let tail = ". Watchtower tries again at the next start."

    /// `held` with the agent's hook sentence replaced by `sentence` (nil: the
    /// hooks went in); everything else in it stays.
    package static func replacing(in held: String, agent displayName: String, with sentence: String?) -> String {
        let new = sentence ?? ""
        guard let range = range(in: held, agent: displayName) else {
            return new.isEmpty ? held : joined([held, new])
        }
        return joined([String(held[..<range.lowerBound]), String(held[range.upperBound...]), new])
    }

    /// The agent's hook sentence in `held`, nil when it has none.
    package static func sentence(in held: String, agent displayName: String) -> String? {
        range(in: held, agent: displayName).map { String(held[$0]) }
    }

    /// Puts the hook sentence of one launch into the row's start notice: the
    /// notice is read, then written only while it still reads the same;
    /// another writer's text wins and is looked at once more. A row that is
    /// gone or marked for deletion is left as it is.
    package static func record(_ sentence: String?, row id: Int64, agent displayName: String, in database: any DatabaseWriter) async throws {
        for _ in 0..<2 {
            guard let held = try await database.read({ try TerminalSessionQueries.startNotice($0, id: id) }) else { return }
            let next = replacing(in: held, agent: displayName, with: sentence)
            if next == held { return }
            if try await database.write({ try TerminalSessionQueries.replaceStartNotice($0, id: id, held: held, with: next) }) { return }
        }
        throw HookNoticeError.keepsChanging
    }

    /// From the head to the end of the tail; to the end of the text when the
    /// tail is missing.
    private static func range(in held: String, agent displayName: String) -> Range<String.Index>? {
        guard let start = held.range(of: head(displayName), options: .literal) else { return nil }
        let end = held.range(of: tail, options: .literal, range: start.upperBound..<held.endIndex)?.upperBound
        return start.lowerBound..<(end ?? held.endIndex)
    }

    private static func joined(_ parts: [String]) -> String {
        parts.map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty }.joined(separator: " ")
    }
}

package enum HookNoticeError: LocalizedError {
    case keepsChanging

    package var errorDescription: String? { "The start notice keeps changing." }
}
