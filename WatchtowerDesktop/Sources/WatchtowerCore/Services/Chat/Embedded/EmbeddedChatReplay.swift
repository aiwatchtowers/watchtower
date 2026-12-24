import Foundation

/// The conversation so far, written into every turn after the first: each
/// turn is a fresh provider run on every provider, since no session is
/// resumed (board #361, #604 G11). The block and its wording follow the main
/// chat's Go replay (`internal/chat/replay.go`): the newest messages kept
/// first under `capCharacters`, the oldest dropped and counted. Pure.
package enum EmbeddedChatReplay {
    /// The main chat's cap (`chat.ReplayCapChars`), in characters; the
    /// header and footer are Go's `replayHeader`/`replayFooter`.
    package static let capCharacters = 24000
    /// Go's omitted-line hint naming the chat-history reads, written only for
    /// a chat that mounts them (`historyTools`); a draft-only chat gets the
    /// bare count.
    package static let omittedHint = " — get_chat_history reads them, list_chat_artifacts lists the artifacts"
    /// The context types whose history the chat-history reads refuse — Go's
    /// `boundConversation` (`internal/tools/chat_history.go`) list: their
    /// replay never names the reads. Both are checked against
    /// `internal/tools/testdata/history_unreadable_context_types.json`.
    package static let historyUnreadableContextTypes: Set<String> = [
        "code_question", "spec_review_thread", "owner_ask_explain", "session_decision_discuss",
        "analytics_tuning", "inbox_tuning", "review_reviewer", "watchman_goal"
    ]
    package static let header =
        "=== CONVERSATION SO FAR (replayed from Watchtower's history; the earlier model session is not available) ==="
    package static let footer = "=== END OF CONVERSATION SO FAR — the owner's new message follows ==="

    /// Go's `localTurnsNotice`: tells the owner that turns were left out.
    package static let localTurnsNotice =
        "Earlier answers from the local model were not sent to this model: they may quote what you keep on this Mac."

    /// `messages` without the replies the local model answered and the owner
    /// message each of them answers (Go: `withoutLocalTurns`): the local model
    /// may read raw text of a source kept on this Mac, and quote it. `isLocal`
    /// answers for a reply's provider (`AIModelCatalog.mayBeLocalAnswer`).
    package static func withoutLocalTurns(_ messages: [ChatMessageRecord], isLocal: (String?) -> Bool) -> [ChatMessageRecord] {
        var kept: [ChatMessageRecord] = []
        var question: Int?
        for message in messages {
            if message.role == "assistant", isLocal(message.provider) {
                if let question { kept.remove(at: question) }
                question = nil
                continue
            }
            switch message.role {
            case "user": question = kept.count
            case "assistant": question = nil
            default: break
            }
            kept.append(message)
        }
        return kept
    }

    /// Whether a turn that leaves the local model's turns out still has to say
    /// so: there is one, and no notice after it.
    package static func owesLocalTurnsNotice(_ messages: [ChatMessageRecord], isLocal: (String?) -> Bool) -> Bool {
        let last = messages.last { message in
            (message.role == "assistant" && isLocal(message.provider))
                || (message.role == "system" && message.text == localTurnsNotice)
        }
        return last?.role == "assistant"
    }

    /// The block for the turn `turnID` (its own rows are left out), or nil
    /// when nothing came before it. System notices, failed replies and
    /// empty ones are skipped; a reply stopped early says so. A trailing
    /// unanswered owner message holding `prompt` is the one a Retry sends
    /// again, so it is left out too (as Go's `HistoryBefore` drops it); an
    /// unanswered question the owner moved on from stays.
    package static func block(
        messages: [ChatMessageRecord],
        before turnID: String,
        prompt: String,
        capCharacters: Int = capCharacters,
        historyTools: Bool = false
    ) -> String? {
        precondition(capCharacters > 0)
        var entries: [(role: String, text: String)] = []
        for message in messages where message.turnID != turnID {
            let text = message.text.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !text.isEmpty else { continue }
            switch (message.role, message.status) {
            case ("user", _):
                entries.append(("Owner", text))
            case ("assistant", "complete"):
                entries.append(("Assistant", text))
            case ("assistant", "partial"):
                entries.append(("Assistant (stopped early)", text))
            default:
                continue
            }
        }
        if let last = entries.last, last.role == "Owner",
           last.text == prompt.trimmingCharacters(in: .whitespacesAndNewlines) {
            entries.removeLast()
        }
        guard !entries.isEmpty else { return nil }

        let rendered = entries.map { "\($0.role): \($0.text)\n" }
        var start = rendered.count
        var used = 0
        var kept = rendered
        for index in rendered.indices.reversed() {
            let size = rendered[index].count
            if used + size > capCharacters {
                if start == rendered.count {
                    // The newest alone is over the cap: cut, not dropped.
                    kept[index] = String(rendered[index].prefix(capCharacters - 1)) + "\n"
                    start = index
                }
                break
            }
            used += size
            start = index
        }
        var lines = [header + "\n"]
        if start > 0 { lines.append("[\(start) earlier messages omitted\(historyTools ? omittedHint : "")]\n") }
        lines += kept[start...]
        lines.append(footer + "\n\n")
        return lines.joined()
    }
}
