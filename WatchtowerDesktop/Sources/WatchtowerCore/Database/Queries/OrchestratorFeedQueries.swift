import Foundation
import GRDB
import WatchtowerInterface

/// One line of a workbench's Watchman feed: a folded group of the twin's
/// items or a merge that waits for the owner. Its payload is the tower's
/// (`OrchestratorEntry`). The project console that showed the whole feed
/// is gone (#3058); the merge read stays here until it moves to the
/// Inbox's Watchman journal.
package struct OrchestratorFeedEntry: Identifiable, Equatable, Sendable {
    package enum Kind: String, Sendable {
        case watchman, merge
    }

    package let id: String
    package let kind: Kind
    package let at: Date
    /// Go's `SortKey`: the feed's only order (never `at` alone).
    package let sortKey: String
    package var watchman: OrchestratorWatchmanEntry?
    package var merge: OrchestratorMergeEntry?
    /// A merge card's repository folder, pinned when its item was queued
    /// (`watchman_items.workbench_folder_id`: its session's folder, a final
    /// item's target's; NULL = the home folder). Nil: the pinned folder's
    /// row is gone — Go's `itemFolder` errors then, so no Open PR.
    package var mergeFolder: String?

    package init(
        id: String,
        kind: Kind,
        at: Date,
        sortKey: String,
        watchman: OrchestratorWatchmanEntry? = nil,
        merge: OrchestratorMergeEntry? = nil
    ) {
        self.id = id
        self.kind = kind
        self.at = at
        self.sortKey = sortKey
        self.watchman = watchman
        self.merge = merge
    }
}

/// The Mac's read of Go's `orchestrator.Feed` for the twin's groups and the
/// owner's merges: the same sources, grouping and order. Both read
/// `internal/orchestrator/testdata/feed_cases.json`.
package enum OrchestratorFeedQueries {
    /// `timeZone` names the twin groups' local days (Go's `time.Local`).
    package static func feed(
        _ db: Database,
        workbenchID wb: Int64,
        since: Date,
        timeZone: TimeZone = .current
    ) throws -> [OrchestratorFeedEntry] {
        let cutoff = FeedStamp(since)
        let sinceText = FeedStamp.rfc3339(seconds: cutoff.wholeSeconds)
        var out: [Keyed] = []
        out += try twin(db, workbenchID: wb, cutoff: cutoff, since: sinceText, timeZone: timeZone)
        out += try merges(db, workbenchID: wb)
        return out.map(\.entry).sorted { $0.sortKey < $1.sortKey }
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
            // Go's kind order: message 0, action 1, watchman 2, merge 3, coach 4.
            let order = switch kind {
            case .watchman: 2
            case .merge: 3
            }
            let key = String(format: "%020lld.%d.%020lld.", at.nanos, order, row) + id
            var entry = OrchestratorFeedEntry(id: id, kind: kind, at: at.date, sortKey: key)
            fill(&entry)
            self.entry = entry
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
