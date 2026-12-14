import Foundation
import GRDB

package enum AskAnswerError: LocalizedError, Equatable {
    /// The ask is no longer open: the agent withdrew or superseded it (or it
    /// was answered) since the owner opened it. Nothing was written.
    case notOpen

    package var errorDescription: String? {
        switch self {
        case .notOpen: "The agent withdrew this ask meanwhile — your answer was not sent."
        }
    }
}

/// A list of asks read row by row: a row `OwnerAsk(row:)` refuses (a payload
/// or answer this app cannot read, e.g. after Go relaxed a card bound) is
/// left out and named, so it never blanks the others — the way `targetAsks`
/// and the notification snapshot read raw rows.
package struct OwnerAskRows: Equatable, Sendable {
    package var asks: [OwnerAsk]
    /// The ids of the rows that could not be read, in list order.
    package var unreadableIDs: [Int64]

    package init(asks: [OwnerAsk] = [], unreadableIDs: [Int64] = []) {
        self.asks = asks
        self.unreadableIDs = unreadableIDs
    }

    /// "1 ask could not be read (#12)." — nil when every row was read.
    package var problem: String? {
        guard !unreadableIDs.isEmpty else { return nil }
        let count = unreadableIDs.count
        let ids = unreadableIDs.map { "#\($0)" }.joined(separator: ", ")
        return "\(count) \(count == 1 ? "ask" : "asks") could not be read (\(ids))."
    }

    static func fetch(_ db: Database, sql: String, arguments: StatementArguments) throws -> Self {
        var out = Self()
        for row in try Row.fetchAll(db, sql: sql, arguments: arguments) {
            do {
                out.asks.append(try OwnerAsk(row: row))
            } catch {
                out.unreadableIDs.append(row["id"])
            }
        }
        return out
    }
}

/// An open ask with the name of the workbench it was filed in.
package struct WorkbenchAskRow: Equatable, Sendable {
    package let ask: OwnerAsk
    package let workbenchName: String
}

/// Every workbench's open asks read row by row, with `OwnerAskRows`' rule:
/// an unreadable row is named, never blanks the others.
package struct WorkbenchAskRows: Equatable, Sendable {
    package var rows: [WorkbenchAskRow]
    /// The ids of the rows that could not be read, in list order.
    package var unreadableIDs: [Int64]
}

/// Owner asks (spec 2026-10-03 Parts 2 and 8). Go writes `open`, `withdrawn`
/// and `delivered`; the Desktop's only write is `open → answered` with the
/// answer, guarded on `status = 'open'` (`answer`).
package enum OwnerAskQueries {
    /// SQL predicate that drops the hidden asks of the spec review author
    /// loop (`spec_reviews.loop = 'author'`), which stay `open` but are the
    /// reviewer/author's, never the owner's. Every owner-facing read of
    /// `owner_asks` carries it with its own table alias.
    package static func notInSpecLoop(_ alias: String) -> String {
        "NOT EXISTS (SELECT 1 FROM spec_reviews sr WHERE sr.ask_id = \(alias).id AND sr.loop = 'author')"
    }

    /// The workbench's open asks, oldest first, read row by row.
    package static func openAsks(_ db: Database, projectID: Int64) throws -> OwnerAskRows {
        try OwnerAskRows.fetch(
            db,
            sql: """
                SELECT * FROM owner_asks
                WHERE project_id = ? AND status = 'open' AND \(Self.notInSpecLoop("owner_asks"))
                ORDER BY created_at, id
                """,
            arguments: [projectID]
        )
    }

    /// Every workbench's open asks, oldest first (the order `openAsks` uses),
    /// joined to `projects.name`; a row `OwnerAsk(row:)` refuses is named in
    /// `unreadableIDs`, never blanks the others.
    package static func openAsksAllWorkbenches(_ db: Database) throws -> WorkbenchAskRows {
        var out = WorkbenchAskRows(rows: [], unreadableIDs: [])
        let rows = try Row.fetchAll(db, sql: """
            SELECT a.*, p.name AS workbench_name FROM owner_asks a
            JOIN projects p ON p.id = a.project_id
            WHERE a.status = 'open' AND \(Self.notInSpecLoop("a"))
            ORDER BY a.created_at, a.id
            """)
        for row in rows {
            do {
                out.rows.append(WorkbenchAskRow(ask: try OwnerAsk(row: row), workbenchName: row["workbench_name"]))
            } catch {
                let id: Int64 = row["id"]
                NSLog("OwnerAskQueries: open ask #%lld could not be read: %@", id, "\(error)")
                out.unreadableIDs.append(id)
            }
        }
        return out
    }

    /// A session's answered, delivered and withdrawn asks, newest first, read
    /// row by row. A nil session lists the workbench's asks filed from
    /// outside the app, or with `automations` its automation runs' asks
    /// (spec §13.3, filed with no session); a session's list has all of its.
    package static func closedAsks(
        _ db: Database, projectID: Int64, sessionID: Int64?, automations: Bool = false
    ) throws -> OwnerAskRows {
        try OwnerAskRows.fetch(
            db,
            sql: """
                SELECT * FROM owner_asks
                WHERE project_id = ? AND session_id IS ? AND status != 'open' AND \(Self.notInSpecLoop("owner_asks"))
                  AND (session_id IS NOT NULL OR (automation_run_id IS NOT NULL) = ?)
                ORDER BY created_at DESC, id DESC
                """,
            arguments: [projectID, sessionID, automations]
        )
    }

    /// One ask of `projectID` whatever its status; nil when there is none.
    package static func ask(_ db: Database, id: Int64, projectID: Int64) throws -> OwnerAsk? {
        try OwnerAsk.fetchOne(
            db,
            sql: "SELECT * FROM owner_asks WHERE id = ? AND project_id = ?",
            arguments: [id, projectID]
        )
    }

    /// `ask(_:id:projectID:)` for an owner surface (a terminal's `ask #N`
    /// link, a stack row, a notice): nil for an ask hidden in the spec
    /// review author loop, which is never the owner's to open.
    package static func visibleAsk(_ db: Database, id: Int64, projectID: Int64) throws -> OwnerAsk? {
        try OwnerAsk.fetchOne(
            db,
            sql: "SELECT * FROM owner_asks WHERE id = ? AND project_id = ? AND \(Self.notInSpecLoop("owner_asks"))",
            arguments: [id, projectID]
        )
    }

    /// How many answered, delivered and withdrawn asks each session of the
    /// workbench has; the nil key counts the asks filed from outside the app.
    /// The session-less asks an automation run filed are counted by
    /// `closedAutomationCount`, not there.
    package static func closedCounts(_ db: Database, projectID: Int64) throws -> [Int64?: Int] {
        let rows = try Row.fetchAll(
            db,
            sql: """
                SELECT session_id, COUNT(*) FROM owner_asks
                WHERE project_id = ? AND status != 'open' AND \(Self.notInSpecLoop("owner_asks"))
                  AND (session_id IS NOT NULL OR automation_run_id IS NULL)
                GROUP BY session_id
                """,
            arguments: [projectID]
        )
        var counts: [Int64?: Int] = [:]
        for row in rows { counts[row[0] as Int64?] = row[1] }
        return counts
    }

    /// How many of the workbench's closed session-less asks its automation
    /// runs filed: the stack's automations line.
    package static func closedAutomationCount(_ db: Database, projectID: Int64) throws -> Int {
        try Int.fetchOne(
            db,
            sql: """
                SELECT COUNT(*) FROM owner_asks
                WHERE project_id = ? AND status != 'open' AND \(Self.notInSpecLoop("owner_asks"))
                  AND session_id IS NULL AND automation_run_id IS NOT NULL
                """,
            arguments: [projectID]
        ) ?? 0
    }

    /// A superseded ask's id → the id of the round that replaced it (the ask
    /// whose `previous_ask_id` names it).
    package static func replacements(_ db: Database, projectID: Int64) throws -> [Int64: Int64] {
        let rows = try Row.fetchAll(
            db,
            sql: "SELECT previous_ask_id, id FROM owner_asks WHERE project_id = ? AND previous_ask_id IS NOT NULL",
            arguments: [projectID]
        )
        var replaced: [Int64: Int64] = [:]
        for row in rows { replaced[row[0]] = row[1] }
        return replaced
    }

    /// A board target's asks, newest first, for its detail card. Read as
    /// list items, so one undecodable payload never hides the others.
    package static func targetAsks(_ db: Database, projectID: Int64, targetID: Int64) throws -> [OwnerAskListItem] {
        try OwnerAskListItem.fetchAll(
            db,
            sql: """
                SELECT id, title, status, withdrawn_reason FROM owner_asks
                WHERE project_id = ? AND target_id = ? AND \(Self.notInSpecLoop("owner_asks"))
                ORDER BY created_at DESC, id DESC
                """,
            arguments: [projectID, targetID]
        )
    }

    /// Answers an open ask of `projectID` in one guarded write. Zero rows
    /// changed — withdrawn, superseded or already answered meanwhile, or not
    /// this workbench's — throws `.notOpen` and writes nothing. Returns the
    /// session the row names at the write (nil = none), read in the same
    /// write: a stall restart may have carried the ask to its replacement
    /// after the caller read it (Go's `askanswer.Answerer.Answer` reads it
    /// the same way; spec 2026-12-08-watchman-held-handover §1).
    @discardableResult
    package static func answer(
        _ db: Database,
        askID: Int64,
        projectID: Int64,
        with answer: OwnerAskAnswer,
        at date: Date = Date()
    ) throws -> Int64? {
        try db.execute(
            sql: """
                UPDATE owner_asks SET status = 'answered', answer = ?, answered_at = ?
                WHERE id = ? AND project_id = ? AND status = 'open' AND \(Self.notInSpecLoop("owner_asks"))
                """,
            arguments: [try answer.encoded(), timestamp(date), askID, projectID]
        )
        if db.changesCount == 0 { throw AskAnswerError.notOpen }
        return try Int64.fetchOne(db, sql: "SELECT session_id FROM owner_asks WHERE id = ?", arguments: [askID])
    }

    /// UTC `yyyy-MM-ddTHH:mm:ssZ`, the form of `created_at`.
    private static func timestamp(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        formatter.timeZone = TimeZone(secondsFromGMT: 0)
        return formatter.string(from: date)
    }
}
