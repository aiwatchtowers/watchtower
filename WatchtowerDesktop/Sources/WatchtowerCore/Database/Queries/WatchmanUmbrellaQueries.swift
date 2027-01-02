import Foundation
import GRDB

// One goal shows one Watchman view (spec 2026-12-31-watchman-sub-sessions-view-design.md, parts 1 and 2): which session
// of the goal shows it, and which sessions wait for the owner. The twin of Go's `internal/db/watchman_umbrella.go`:
// change them together; both read `internal/db/testdata/watchman_umbrella_cases.json`.

/// A live session Watchman covers. `goalTarget` is the target whose goal it shows, `targetID` its own target and
/// `parentID` its parent session, 0 = none; `ownRow`: it has an arming row of its own.
package struct UmbrellaCandidate: Equatable, Sendable {
    package let sessionID: Int64
    package let goalTarget: Int64
    package let targetID: Int64
    package let parentID: Int64
    package let ownRow: Bool

    package init(sessionID: Int64, goalTarget: Int64, targetID: Int64, parentID: Int64, ownRow: Bool) {
        self.sessionID = sessionID
        self.goalTarget = goalTarget
        self.targetID = targetID
        self.parentID = parentID
        self.ownRow = ownRow
    }

    /// The order that picks a goal's umbrella. It never walks parents, so a loop of them does not matter.
    fileprivate func isBefore(_ other: Self) -> Bool {
        if ownRow != other.ownRow { return ownRow }
        let isOnGoal = targetID == goalTarget
        if isOnGoal != (other.targetID == other.goalTarget) { return isOnGoal }
        let isTop = parentID == 0
        if isTop != (other.parentID == 0) { return isTop }
        return sessionID < other.sessionID
    }
}

extension WatchmanArmingQueries {
    /// Each session of `list` (one workbench's) with its umbrella, the session that shows the Watchman view of the goal
    /// both show. An umbrella and a session with no goal are not in it. The order of `list` does not matter.
    package static func umbrellas(_ list: [UmbrellaCandidate]) -> [Int64: Int64] {
        var out: [Int64: Int64] = [:]
        for sessions in Dictionary(grouping: list.filter { $0.goalTarget != 0 }, by: \.goalTarget).values {
            guard let first = sessions.min(by: { $0.isBefore($1) }) else { continue }
            for session in sessions where session.sessionID != first.sessionID { out[session.sessionID] = first.sessionID }
        }
        return out
    }

    /// `states` with the umbrella of each live session that shows a goal, chosen per workbench.
    static func withUmbrellas(
        _ db: Database, _ states: [Int64: WatchmanArmedState]
    ) throws -> [Int64: WatchmanArmedState] {
        let shown = states.filter { $0.value.goalTarget != nil }
        // One session has nobody to share a goal with.
        guard shown.count > 1 else { return states }
        let rows = try Row.fetchAll(db, sql: """
            SELECT id, COALESCE(project_id, 0) AS project_id, COALESCE(target_id, 0) AS target_id,
                   COALESCE(parent_session_id, 0) AS parent_id
            FROM terminal_sessions WHERE delete_requested_at IS NULL AND id IN (\(databaseQuestionMarks(count: shown.count)))
            """, arguments: StatementArguments(shown.keys))
        var benches: [Int64: [UmbrellaCandidate]] = [:]
        for row in rows {
            let id: Int64 = row["id"]
            guard let state = shown[id], let goal = state.goalTarget else { continue }
            benches[row["project_id"], default: []].append(UmbrellaCandidate(
                sessionID: id, goalTarget: goal, targetID: row["target_id"], parentID: row["parent_id"], ownRow: state.ownRow))
        }
        var out = states
        for list in benches.values {
            for (id, umbrella) in umbrellas(list) { out[id] = states[id]?.under(umbrella: umbrella) }
        }
        return out
    }

    // MARK: - Waiting for the owner

    /// What starts an answer Watchman wrote to close a question it left to the owner (Go's `WatchmanParkedPrefix`,
    /// `WatchmanHandedPrefix`).
    private static let notePrefixes = ["Parked for the owner: ", "Handed to the owner: "]

    /// Go's `wmTwinNoteAnswer`: the answer of ask `ask` (alias) is Watchman's park or hand-back text, where Watchman
    /// writes one. It starts the note, or the first question's free answer or one of its labels when the ask is no
    /// check; Watchman never writes a review or a folder suggestion. The same words elsewhere are the owner's.
    private static func isTwinNote(_ ask: String) -> String {
        func starts(_ value: String) -> String {
            "(" + notePrefixes.map { "instr(\(value), '\($0)') = 1" }.joined(separator: " OR ") + ")"
        }
        func field(_ path: String) -> String { "COALESCE(json_extract(\(ask).answer, '\(path)'), '')" }
        return """
            (json_valid(\(ask).answer) AND \(ask).kind NOT IN ('review', 'folder') AND (\(starts(field("$.note")))
              OR (\(ask).kind != 'check' AND (\(starts(field("$.answers[0].other")))
                OR EXISTS (SELECT 1 FROM json_each(\(ask).answer, '$.answers[0].labels') l
                  WHERE l.type = 'text' AND \(starts("l.value")))))))
            """
    }

    /// Go's `wmTwinAnswered`: Watchman wrote the answer of ask `ask` (alias), as a decision or as its closing note.
    private static func isTwinAnswered(_ ask: String) -> String {
        """
        EXISTS (SELECT 1 FROM watchman_items w WHERE w.ref_kind = 'ask' AND w.ref_id = \(ask).id
          AND (w.outcome IN ('answered', 'approved', 'changes')
            OR (w.outcome IN ('parked', 'handed') AND \(isTwinNote(ask)))))
        """
    }

    /// Go's `watchmanOwnerActedSQL`: the ask, permission prompt or code review of a `watchman_items` row (unaliased) was
    /// closed by someone other than Watchman. A `review_code` item names the last round sent BEFORE the one it left
    /// open, or the session when there was none, so only a newer sent round settles it. No round settles a merge.
    private static var ownerActed: String {
        """
        ((watchman_items.ref_kind = 'ask' AND EXISTS (SELECT 1 FROM owner_asks a
            WHERE a.id = watchman_items.ref_id AND a.status != 'open' AND NOT \(isTwinAnswered("a"))))
          OR (watchman_items.ref_kind = 'permission' AND EXISTS (SELECT 1 FROM permission_requests r
            WHERE r.id = watchman_items.ref_id AND r.status != 'pending' AND COALESCE(r.decided_by, '') != 'watchman'))
          OR (watchman_items.kind = 'review_code' AND EXISTS (SELECT 1 FROM review_rounds o
            WHERE o.project_id = watchman_items.workbench_id AND o.session_id = watchman_items.session_id
              AND o.status != 'open'
              AND o.id > CASE WHEN watchman_items.ref_kind = 'round' THEN watchman_items.ref_id ELSE 0 END)))
        """
    }

    /// Go's `watchmanItemWaitsForOwnerSQL`: Watchman left the item to the owner, who has not dealt with it yet, or it is
    /// a merge left to the owner that has not landed.
    private static var itemWaits: String {
        """
        ((\(WatchmanItem.waitingSQL) AND NOT \(ownerActed))
          OR (state IN ('queued', 'deciding') AND owner_merge_since IS NOT NULL))
        """
    }

    /// Watchman has no item queued or being decided about row `id` of `refKind`.
    private static func noItemAtWork(_ refKind: String, _ id: String) -> String {
        """
        NOT EXISTS (SELECT 1 FROM watchman_items w
          WHERE w.ref_kind = '\(refKind)' AND w.ref_id = \(id) AND w.state IN ('queued', 'deciding'))
        """
    }

    /// The query of `sessionsWaiting`; ?1 is a JSON list of session ids. The index is named because the planner would
    /// else read every finished item of the database by `idx_watchman_items_queue`.
    static var sessionsWaitingSQL: String {
        """
        SELECT session_id FROM watchman_items INDEXED BY idx_watchman_items_session
        WHERE session_id IN (SELECT value FROM json_each(?1)) AND \(itemWaits)
        UNION
        SELECT a.session_id FROM owner_asks a
        WHERE a.session_id IN (SELECT value FROM json_each(?1)) AND a.status = 'open'
          AND \(OwnerAskQueries.notInSpecLoop("a")) AND \(noItemAtWork("ask", "a.id"))
        UNION
        SELECT p.terminal_session_id FROM permission_requests p
        WHERE p.terminal_session_id IN (SELECT value FROM json_each(?1)) AND p.status = 'pending'
          AND \(noItemAtWork("permission", "p.id"))
        """
    }

    /// Which of `sessions` wait for the owner (Go's `WatchmanSessionsWaiting`): one with an item left to the owner, or
    /// with an open ask the owner can see or a pending permission prompt, when Watchman is not about to answer it.
    package static func sessionsWaiting(_ db: Database, sessions: Set<Int64>) throws -> Set<Int64> {
        guard !sessions.isEmpty else { return [] }
        let ids = "[" + sessions.sorted().map(String.init).joined(separator: ",") + "]"
        return try Set(Int64.fetchAll(db, sql: sessionsWaitingSQL, arguments: [ids]))
    }
}
