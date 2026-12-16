import ChatWire
import Foundation
import GRDB
import WatchtowerInterface

/// One line of a workbench's Watchman feed (#2731 §4.2, §6.5): a chat
/// message, an action of the chat, a folded group of the twin's items, a
/// merge that waits for the owner, or a coach suggestion. Its payload is
/// the tower's (`OrchestratorEntry`), so the Mac reads the same shape the
/// `orchestrator.feed` command and the phone's slices carry.
package struct OrchestratorFeedEntry: Identifiable, Equatable, Sendable {
    package enum Kind: String, Sendable {
        case message, action, watchman, merge, coach
    }

    package let id: String
    package let kind: Kind
    package let at: Date
    /// Go's `SortKey`: the feed's only order (never `at` alone).
    package let sortKey: String
    package var message: OrchestratorMessageEntry?
    package var action: OrchestratorActionEntry?
    package var watchman: OrchestratorWatchmanEntry?
    package var merge: OrchestratorMergeEntry?
    package var coach: OrchestratorCoachEntry?
    /// A merge card's repository folder, pinned when its item was queued
    /// (`watchman_items.workbench_folder_id`: its session's folder, a final
    /// item's target's; NULL = the home folder). Nil: the pinned folder's
    /// row is gone — Go's `itemFolder` errors then, so no Open PR.
    package var mergeFolder: String?
    /// A message's files (`chat_attachments` bound to it, #3014 A5), in
    /// attach order; empty for every other entry.
    package var attachments: [ChatFeed.Attachment] = []

    package init(
        id: String,
        kind: Kind,
        at: Date,
        sortKey: String,
        message: OrchestratorMessageEntry? = nil,
        action: OrchestratorActionEntry? = nil,
        watchman: OrchestratorWatchmanEntry? = nil,
        merge: OrchestratorMergeEntry? = nil,
        coach: OrchestratorCoachEntry? = nil
    ) {
        self.id = id
        self.kind = kind
        self.at = at
        self.sortKey = sortKey
        self.message = message
        self.action = action
        self.watchman = watchman
        self.merge = merge
        self.coach = coach
    }
}

/// The workbench's Now paragraph (`orchestrator_now`), as last built.
package struct OrchestratorNowRow: Equatable, Sendable {
    package let body: String
    package let trigger: String
    package let builtAt: Date?
    /// The last build's failure, kept with the old body; nil = it worked.
    package let error: String?
    /// The newest event Now is rebuilt for (§6.4, Go's `nowEvents`): a
    /// session started, finished or failed, an ask opened or answered, a twin
    /// item done, a target moved. Later than `builtAt` = the paragraph is
    /// stale; a chat turn or a coach card never is.
    package let newestEvent: Date?

    package init(body: String, trigger: String, builtAt: Date?, error: String?, newestEvent: Date? = nil) {
        self.body = body
        self.trigger = trigger
        self.builtAt = builtAt
        self.error = error
        self.newestEvent = newestEvent
    }
}

/// The Mac's read of Go's `orchestrator.Feed`: the same sources, grouping
/// and order. Both read `internal/orchestrator/testdata/feed_cases.json`.
/// What an interrupted action left (`AfterInterrupted`) is Go's alone: the
/// feed model asks the tower's `orchestrator.feed` for it.
package enum OrchestratorFeedQueries {
    /// The chat's context type (`db.OrchestratorContextType`).
    package static let contextType = "orchestrator"
    /// An interrupted action's error (`orchestrator.InterruptedReason`).
    package static let interruptedReason = "interrupted — result unknown"

    /// `timeZone` names the twin groups' local days (Go's `time.Local`).
    package static func feed(
        _ db: Database,
        workbenchID wb: Int64,
        since: Date,
        timeZone: TimeZone = .current
    ) throws -> [OrchestratorFeedEntry] {
        let cutoff = FeedStamp(since)
        let sinceText = FeedStamp.rfc3339(seconds: cutoff.wholeSeconds)
        let conv = try conversationID(db, workbenchID: wb) ?? 0
        var out: [Keyed] = []
        out += try messages(db, conversation: conv, cutoff: cutoff)
        out += try actions(db, workbenchID: wb, conversation: conv, cutoff: cutoff, since: sinceText)
        out += try twin(db, workbenchID: wb, cutoff: cutoff, since: sinceText, timeZone: timeZone)
        out += try merges(db, workbenchID: wb)
        out += try coach(db, workbenchID: wb)
        return out.map(\.entry).sorted { $0.sortKey < $1.sortKey }
    }

    /// Changes whenever any connection commits: the writer connection's
    /// `PRAGMA data_version` (another connection's commit, another process
    /// included) with its own `total_changes` (its own). The console's
    /// reread compares it before reading the feed again.
    package static func changeStamp(_ db: Database) throws -> String {
        let version = try Int64.fetchOne(db, sql: "PRAGMA data_version") ?? 0
        return "\(version)-\(db.totalChangesCount)"
    }

    /// The workbench's orchestrator chat; nil = none yet.
    package static func conversationID(_ db: Database, workbenchID: Int64) throws -> Int64? {
        try Int64.fetchOne(db, sql: """
            SELECT id FROM chat_conversations WHERE context_type = ? AND context_id = CAST(? AS TEXT)
            """, arguments: [contextType, workbenchID])
    }

    /// The Now paragraph; nil = never built.
    package static func now(_ db: Database, workbenchID: Int64) throws -> OrchestratorNowRow? {
        guard let row = try Row.fetchOne(db, sql: """
            SELECT body, trigger, built_at, error FROM orchestrator_now WHERE workbench_id = ?
            """, arguments: [workbenchID]) else { return nil }
        let error: String? = row["error"]
        return OrchestratorNowRow(body: row["body"], trigger: row["trigger"],
                                  builtAt: FeedStamp.parse(row["built_at"] ?? "")?.date,
                                  error: (error ?? "").isEmpty ? nil : error,
                                  newestEvent: try newestNowEvent(db, workbenchID: workbenchID))
    }

    /// Go's `nowEvents` (`internal/orchestrator/now.go`), newest first: the
    /// time of the workbench's latest event that rebuilds Now.
    private static func newestNowEvent(_ db: Database, workbenchID wb: Int64) throws -> Date? {
        let newest = try String.fetchOne(db, sql: """
            SELECT at FROM (
                SELECT created_at AS at FROM terminal_sessions
                    WHERE project_id = :wb AND kind IN ('claude', 'codex') AND delete_requested_at IS NULL
                UNION ALL SELECT finished_at FROM terminal_sessions
                    WHERE project_id = :wb AND kind IN ('claude', 'codex') AND finished_at IS NOT NULL
                        AND delete_requested_at IS NULL
                UNION ALL SELECT agent_failed_at FROM terminal_sessions
                    WHERE project_id = :wb AND kind IN ('claude', 'codex') AND agent_failed_at IS NOT NULL
                        AND delete_requested_at IS NULL
                UNION ALL SELECT created_at FROM owner_asks WHERE project_id = :wb
                UNION ALL SELECT answered_at FROM owner_asks WHERE project_id = :wb AND answered_at != ''
                UNION ALL SELECT decided_at FROM watchman_items
                    WHERE workbench_id = :wb AND state = 'done' AND decided_at IS NOT NULL
                UNION ALL SELECT h.changed_at FROM target_status_history h
                    JOIN targets t ON t.id = h.target_id WHERE t.project_id = :wb AND h.from_status IS NOT NULL
            ) ORDER BY julianday(at) DESC LIMIT 1
            """, arguments: ["wb": wb])
        return newest.flatMap { FeedStamp.parse($0)?.date }
    }

    /// The workbench whose twin item is the newest (D17: Home's Journal ›);
    /// nil = the Watchman has no item anywhere.
    package static func newestTwinWorkbench(_ db: Database) throws -> Int64? {
        try Int64.fetchOne(db, sql: """
            SELECT workbench_id FROM watchman_items
            ORDER BY COALESCE(decided_at, created_at) DESC, id DESC LIMIT 1
            """)
    }

    // MARK: - Sources

    private struct Keyed {
        let entry: OrchestratorFeedEntry

        init(
            id: String,
            kind: OrchestratorFeedEntry.Kind,
            at: FeedStamp,
            row: Int64,
            fill: (inout OrchestratorFeedEntry) -> Void
        ) {
            let order = switch kind {
            case .message: 0
            case .action: 1
            case .watchman: 2
            case .merge: 3
            case .coach: 4
            }
            let key = String(format: "%020lld.%d.%020lld.", at.nanos, order, row) + id
            var entry = OrchestratorFeedEntry(id: id, kind: kind, at: at.date, sortKey: key)
            fill(&entry)
            self.entry = entry
        }
    }

    private static func messages(_ db: Database, conversation: Int64, cutoff: FeedStamp) throws -> [Keyed] {
        guard conversation != 0 else { return [] }
        let rows = try Row.fetchAll(db, sql: """
            SELECT id, role, text, status, turn_id, created_at FROM chat_messages
            WHERE conversation_id = ? AND role IN ('user', 'assistant') AND created_at >= ?
            """, arguments: [conversation, Double(cutoff.wholeSeconds)])
        // The owner messages' files (only an owner message holds any), one query.
        let owners: [Int64] = rows.compactMap { ($0["role"] as String) == "user" ? $0["id"] : nil }
        let files = try ChatAttachmentQueries.fetchByMessages(db, messageIDs: owners)
        return rows.compactMap { row in
            let at = FeedStamp(unix: row["created_at"])
            guard at.nanos >= cutoff.nanos else { return nil }
            let id: Int64 = row["id"]
            let message = OrchestratorMessageEntry(messageID: id, role: row["role"], text: row["text"],
                                                   status: row["status"], turnID: row["turn_id"])
            let attachments = (files[id] ?? []).map {
                ChatFeed.Attachment(id: $0.id, name: $0.name, mime: $0.mime, size: $0.size)
            }
            return Keyed(id: "message-\(id)", kind: .message, at: at, row: id) {
                $0.message = message
                $0.attachments = attachments
            }
        }
    }

    private static func actions(
        _ db: Database,
        workbenchID wb: Int64,
        conversation: Int64,
        cutoff: FeedStamp,
        since: String
    ) throws -> [Keyed] {
        let rows = try Row.fetchAll(db, sql: """
            WITH acts AS (
                SELECT * FROM agent_actions
                WHERE context_type = ? AND (context_id = CAST(? AS TEXT) OR conversation_id = ?) AND created_at >= ?
            ), turns AS (
                SELECT conversation_id, turn_id, MAX(CASE WHEN role = 'user' THEN created_at END) AS asked
                FROM chat_messages
                WHERE conversation_id IN (SELECT conversation_id FROM acts) AND turn_id <> ''
                GROUP BY conversation_id, turn_id
            )
            SELECT a.id, a.tool, a.args_json, a.reason, a.status, COALESCE(a.result_json, '') AS result_json,
                COALESCE(a.error, '') AS error, a.turn_id, a.context_id, a.created_at,
                a.turn_id <> '' AND t.turn_id IS NULL AS cleared,
                u.kind AS undo_kind, u.undone_at, COALESCE(t.asked, 0) AS asked
            FROM acts a
            LEFT JOIN turns t ON t.conversation_id = a.conversation_id AND t.turn_id = a.turn_id
            LEFT JOIN orchestrator_undo u ON u.action_id = a.id
            """, arguments: [contextType, wb, conversation, since])
        return try rows.compactMap { row in
            let id: Int64 = row["id"]
            let created: String = row["created_at"]
            guard var at = FeedStamp.parse(created) else { throw FeedError.badStamp(created) }
            let asked = FeedStamp(unix: row["asked"])
            if asked.nanos > at.nanos { at = asked }
            guard at.nanos >= cutoff.nanos else { return nil }
            let contextID: String = row["context_id"]
            let moved = Int64(contextID).flatMap { $0 != wb ? $0 : nil } ?? 0
            let undoKind: String? = row["undo_kind"]
            let action = OrchestratorActionEntry(
                actionID: id, tool: row["tool"], argsJSON: row["args_json"], reason: row["reason"],
                status: row["status"], resultJSON: row["result_json"], error: row["error"],
                turnID: row["turn_id"], cleared: row["cleared"], movedFrom: moved,
                undo: undoKind.map { OrchestratorActionUndo(kind: $0, undoneAt: row["undone_at"] ?? "") })
            return Keyed(id: "action-\(id)", kind: .action, at: at, row: id) { $0.action = action }
        }
    }

    private static func twin(
        _ db: Database,
        workbenchID wb: Int64,
        cutoff: FeedStamp,
        since: String,
        timeZone: TimeZone
    ) throws -> [Keyed] {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        let rows = try Row.fetchAll(db, sql: """
            SELECT x.id, x.source, x.session_id, x.target_id, COALESCE(s.title, '') AS title, x.at, x.kind, x.state,
                x.outcome, x.question, x.choice, x.rationale, x.park_reason, x.unsure, x.feedback, x.decision, x.why
            FROM (
                SELECT id, 'item' AS source, COALESCE(session_id, 0) AS session_id, COALESCE(target_id, 0) AS target_id,
                    COALESCE(decided_at, created_at) AS at,
                    kind, state, outcome, question, choice, rationale, park_reason, unsure, feedback, '' AS decision, '' AS why
                FROM watchman_items WHERE workbench_id = ?
                UNION ALL
                SELECT id, 'decision', COALESCE(session_id, 0), COALESCE(target_id, 0), created_at,
                    '', '', '', '', '', '', '', 0, '', decision, why
                FROM session_decisions WHERE workbench_id = ? AND decided_by = 'watchman'
            ) x LEFT JOIN terminal_sessions s ON s.id = x.session_id AND s.delete_requested_at IS NULL
            WHERE x.at >= ?
            ORDER BY x.at, x.source DESC, x.id
            """, arguments: [wb, wb, since])
        var groups: [String: (at: FeedStamp, entry: OrchestratorWatchmanEntry)] = [:]
        var order: [String] = []
        for row in rows {
            let atText: String = row["at"]
            guard let at = FeedStamp.parse(atText) else { throw FeedError.badStamp(atText) }
            guard at.nanos >= cutoff.nanos else { continue }
            let session: Int64 = row["session_id"]
            var target: Int64 = row["target_id"]
            let day = dayKey(at.date, calendar: calendar)
            let id: String
            if session == 0 {
                id = "watchman-target-\(target)-\(day)"
            } else {
                id = "watchman-\(session)-\(day)"
                target = 0 // a session's items fold together whatever their target
            }
            let item = OrchestratorWatchmanItem(
                id: row["id"], source: row["source"], at: atText, kind: row["kind"], state: row["state"],
                outcome: row["outcome"], question: row["question"], choice: row["choice"],
                rationale: row["rationale"], parkReason: row["park_reason"], unsure: row["unsure"],
                feedback: row["feedback"], decision: row["decision"], why: row["why"])
            if groups[id] == nil {
                order.append(id)
                groups[id] = (at, OrchestratorWatchmanEntry(sessionID: session, targetID: target,
                                                            sessionTitle: row["title"], day: day, items: []))
            }
            groups[id]?.entry.items.append(item)
            groups[id]?.at = at // rows come oldest first: the last one is the newest
        }
        return order.compactMap { id in
            groups[id].map { group in Keyed(id: id, kind: .watchman, at: group.at, row: 0) { $0.watchman = group.entry } }
        }
    }

    private static func merges(_ db: Database, workbenchID wb: Int64) throws -> [Keyed] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT w.id, COALESCE(w.session_id, 0) AS session_id, COALESCE(w.target_id, 0) AS target_id,
                w.owner_merge_since, w.owner_merge_card, COALESCE(w.owner_merge_ask, '') AS owner_ask,
                CASE WHEN w.workbench_folder_id IS NULL THEN p.folder_path ELSE f.folder_path END AS folder
            FROM watchman_items w
            JOIN projects p ON p.id = w.workbench_id
            LEFT JOIN workbench_folders f ON f.id = w.workbench_folder_id
            WHERE w.workbench_id = ? AND w.state IN ('queued', 'deciding') AND w.owner_merge_since IS NOT NULL
            """, arguments: [wb])
        return try rows.compactMap { row in
            let id: Int64 = row["id"]
            let session: Int64 = row["session_id"]
            let target: Int64 = row["target_id"]
            guard try isArmed(db, session: session, target: target) else { return nil }
            let sinceText: String = row["owner_merge_since"]
            guard let at = FeedStamp.parse(sinceText) else { throw FeedError.badStamp(sinceText) }
            let cardText: String? = row["owner_merge_card"]
            let card = cardText.flatMap { try? JSONDecoder().decode(OrchestratorMergeCard.self, from: Data($0.utf8)) }
                ?? OrchestratorMergeCard(pr: -1, base: "", branch: "", title: "", hasCI: false)
            let merge = OrchestratorMergeEntry(itemID: id, sessionID: session, targetID: target, since: sinceText,
                                               card: card, ask: row["owner_ask"])
            let folder: String? = row["folder"]
            return Keyed(id: "merge-\(id)", kind: .merge, at: at, row: id) {
                $0.merge = merge
                $0.mergeFolder = folder
            }
        }
    }

    /// Go's `WatchmanItemArmed`: the session's own arming row, or an armed
    /// target over the item's target or the live session's target.
    private static func isArmed(_ db: Database, session: Int64, target: Int64) throws -> Bool {
        let count = try Int.fetchOne(db, sql: """
            WITH RECURSIVE up(id) AS (
                SELECT ? WHERE ? > 0
                UNION
                SELECT target_id FROM terminal_sessions WHERE id = ? AND target_id IS NOT NULL
                    AND delete_requested_at IS NULL
                UNION
                SELECT t.parent_id FROM targets t JOIN up ON t.id = up.id WHERE t.parent_id IS NOT NULL
            )
            SELECT COUNT(*) FROM watchman_arming
            WHERE (scope = 'session' AND ref_id = ?) OR (scope = 'target' AND ref_id IN (SELECT id FROM up))
            """, arguments: [target, target, session, session]) ?? 0
        return count > 0
    }

    private static func coach(_ db: Database, workbenchID wb: Int64) throws -> [Keyed] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT id, title, why, kind, destination, created_at FROM coach_proposals
            WHERE workbench_id = ? AND status = 'open'
            """, arguments: [wb])
        return try rows.map { row in
            let id: Int64 = row["id"]
            let created: String = row["created_at"]
            guard let at = FeedStamp.parse(created) else { throw FeedError.badStamp(created) }
            let coach = OrchestratorCoachEntry(proposalID: id, title: row["title"], why: row["why"],
                                               kind: row["kind"], destination: row["destination"])
            return Keyed(id: "coach-\(id)", kind: .coach, at: at, row: id) { $0.coach = coach }
        }
    }

    private enum FeedError: LocalizedError {
        case badStamp(String)

        var errorDescription: String? {
            switch self {
            case .badStamp(let text): "parsing feed time \"\(text)\""
            }
        }
    }

    /// The twin group's day: local, as Go's `Local().Format(time.DateOnly)`.
    /// Calendar arithmetic, no formatter built per row.
    static func dayKey(_ date: Date, calendar: Calendar) -> String {
        let parts = calendar.dateComponents([.year, .month, .day], from: date)
        return String(format: "%04d-%02d-%02d", parts.year ?? 0, parts.month ?? 0, parts.day ?? 0)
    }
}

/// A time to the nanosecond, as Go's `UnixNano` orders the feed.
package struct FeedStamp: Sendable {
    package let nanos: Int64

    package init(nanos: Int64) { self.nanos = nanos }

    package init(_ date: Date) {
        nanos = Int64((date.timeIntervalSince1970 * 1e9).rounded())
    }

    /// A `chat_messages.created_at` (unix seconds, REAL), as Go's `unixTime`.
    package init(unix seconds: Double) {
        let whole = seconds.rounded(.towardZero)
        nanos = Int64(whole) * 1_000_000_000 + Int64((seconds - whole) * 1e9)
    }

    package var date: Date { Date(timeIntervalSince1970: Double(nanos) / 1e9) }

    package var wholeSeconds: Int64 { nanos >= 0 ? nanos / 1_000_000_000 : (nanos - 999_999_999) / 1_000_000_000 }

    /// An RFC 3339 time, its fraction kept to the nanosecond.
    package static func parse(_ text: String) -> Self? {
        var whole = text
        var fraction: Int64 = 0
        if let dot = text.firstIndex(of: ".") {
            let digits = text[text.index(after: dot)...].prefix { $0.isASCII && $0.isNumber }
            guard !digits.isEmpty else { return nil }
            fraction = Int64(String((digits + "000000000").prefix(9))) ?? 0
            whole.removeSubrange(dot..<text.index(dot, offsetBy: digits.count + 1))
        }
        guard let date = ISO8601DateFormatter().date(from: whole) else { return nil }
        return Self(nanos: Int64(date.timeIntervalSince1970.rounded()) * 1_000_000_000 + fraction)
    }

    /// Whole seconds as Go's `Format(time.RFC3339)` in UTC.
    package static func rfc3339(seconds: Int64) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.timeZone = TimeZone(identifier: "UTC")
        return formatter.string(from: Date(timeIntervalSince1970: Double(seconds)))
    }
}
