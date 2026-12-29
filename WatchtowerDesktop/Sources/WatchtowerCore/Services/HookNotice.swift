import Foundation
import GRDB

/// The sentences a row's start notice (`terminal_sessions.start_notice`)
/// says about the launch of an agent launched per session: hooks that did not
/// go in, and an earlier conversation that could not be checked for; and about
/// a relaunch that had no conversation to resume (`startedFresh`).
/// Go twin, a dual path: `withHookNotice` and `recordHookNotice`
/// (internal/sessionstart/session_args.go); `HookNoticeTests` and Go's
/// `TestWithHookNotice` run one table (testdata/start_notice.json).
///
/// Writers of the column: Go's starts (the place, the setup command, these
/// sentences) and the Desktop's launches (these sentences alone). Each write
/// holds only while the notice is the one that was read, so another
/// writer's text is never lost.
package enum HookNotice {
    /// What frames each sentence; the reason stands in between.
    private static func frames(_ displayName: String) -> [(head: String, tail: String)] {
        [
            ("Watchtower's \(displayName) hooks are not installed, so the board will not follow this session: ",
             ". Watchtower tries again at the next start."),
            ("Watchtower could not check for an earlier \(displayName) conversation of this session: ",
             ". A new conversation starts."),
            ("This \(displayName) session started fresh: ", ". Your next message begins a new conversation.")
        ]
    }

    /// Why a relaunch started fresh. Go's `freshNoConversation` and
    /// `freshConversationGone` (internal/sessionstart/session_args.go).
    package enum FreshReason: String {
        case noConversation = "it has no saved conversation"
        case conversationGone = "its saved conversation is gone"
    }

    /// The sentence of a relaunch that resumed nothing. Go's `freshNotice`.
    package static func startedFresh(_ reason: FreshReason, agent displayName: String) -> String {
        let frame = frames(displayName)[2]
        return frame.head + reason.rawValue + frame.tail
    }

    /// `held` with the agent's sentences, every copy of them, replaced by
    /// `sentence` (nil: this launch has none); everything else in it stays.
    /// The setup command's line ends with the command the owner copies, so
    /// the sentence goes before it.
    package static func replacing(in held: String, agent displayName: String, with sentence: String?) -> String {
        let new = sentence ?? ""
        var (kept, found) = split(held, agent: displayName)
        if found.isEmpty, new.isEmpty { return held }
        var setup = ""
        for (index, part) in kept.enumerated() {
            guard let at = part.range(of: GoSessionStartContract.setupNotRunPrefix, options: .literal) else { continue }
            kept[index] = String(part[..<at.lowerBound])
            setup = joined([String(part[at.lowerBound...]), setup])
        }
        return joined(kept + [new, setup])
    }

    /// The agent's sentences in `held`, each once: the hooks', then the
    /// earlier conversation's, then the fresh start's.
    package static func sentences(in held: String, agent displayName: String) -> [String] {
        split(held, agent: displayName).found.reduce(into: []) { if !$0.contains($1) { $0.append($1) } }
    }

    /// Whether `held` says that the agent's hooks did not go in at the row's last launch.
    package static func saysHooksMissing(_ held: String, agent displayName: String) -> Bool {
        let head = frames(displayName)[0].head
        return held.contains(head) && split(held, agent: displayName).found.contains { $0.hasPrefix(head) }
    }

    /// `text` without any copy of `sentence`.
    package static func removing(_ sentence: String, from text: String) -> String {
        joined(text.components(separatedBy: sentence))
    }

    /// Puts the sentences of one launch into the row's start notice: the
    /// notice is read, then written only while it still reads the same;
    /// another writer's text wins and is looked at once more. A row that is
    /// gone, marked for deletion or launched again since `launchGen` (nil: a
    /// first start or Start fresh, which any generation may hold) is left as
    /// it is.
    package static func record(
        _ sentence: String?, row id: Int64, launchGen: Int64? = nil, agent displayName: String, in database: any DatabaseWriter
    ) async throws {
        for _ in 0..<2 {
            guard let held = try await database.read({ try TerminalSessionQueries.startNotice($0, id: id, launchGen: launchGen) }) else { return }
            let next = replacing(in: held, agent: displayName, with: sentence)
            if next == held { return }
            let written = try await database.write {
                try TerminalSessionQueries.replaceStartNotice($0, id: id, launchGen: launchGen, held: held, with: next)
            }
            if written { return }
        }
        throw HookNoticeError.keepsChanging
    }

    /// `held` cut at the agent's sentences: from a tail back to the nearest
    /// head of its kind. A head without its tail is another text and stays,
    /// also before a whole sentence.
    private static func split(_ held: String, agent displayName: String) -> (kept: [String], found: [String]) {
        var kept = [held]
        var found: [String] = []
        for frame in frames(displayName) {
            var rest = kept
            kept = []
            while !rest.isEmpty {
                let part = rest.removeFirst()
                guard let head = part.range(of: frame.head, options: .literal),
                      let tail = part.range(of: frame.tail, options: .literal, range: head.upperBound..<part.endIndex)
                else {
                    kept.append(part)
                    continue
                }
                let start = part.range(of: frame.head, options: [.literal, .backwards], range: head.lowerBound..<tail.lowerBound) ?? head
                kept.append(String(part[..<start.lowerBound]))
                found.append(String(part[start.lowerBound..<tail.upperBound]))
                rest.insert(String(part[tail.upperBound...]), at: 0)
            }
        }
        return (kept, found)
    }

    private static func joined(_ parts: [String]) -> String {
        parts.map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }.filter { !$0.isEmpty }.joined(separator: " ")
    }
}

package enum HookNoticeError: LocalizedError {
    case keepsChanging

    package var errorDescription: String? { "The start notice keeps changing." }
}
