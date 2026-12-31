import Foundation
import GRDB

/// The morning journal's reads over `watchman_items` and `watchman_gaps`
/// (spec §10). Pure reads: the Desktop writes only the feedback columns,
/// in `WatchmanFeedbackQueries`.
package enum WatchmanJournalQueries {
    /// The tables a journal observation tracks: the journal's own, and those
    /// the wait-for-learning count and the stall card read that this
    /// process writes (an ask answered here, a session renamed or deleted).
    /// The rest (arming, learning) follow the 30 s tick.
    package static let observedTables = ["watchman_items", "watchman_gaps", "owner_asks", "terminal_sessions", "targets",
                                         "target_status_history", "watchman_relevance"]

    private static let itemColumns = """
        i.id, i.workbench_id, p.name AS workbench_name, i.session_id, ts.title AS session_title,
        ts.id IS NOT NULL AS session_exists, i.target_id, i.kind, i.state, i.outcome,
        i.question, i.choice, i.rationale, i.precedent_ids, i.confidence, i.category, i.unsure, i.park_reason,
        i.delivery, i.error, i.cost_usd, i.created_at, i.decided_at, i.feedback, i.feedback_text, i.feedback_at, i.check_done_at,
        i.owner_done_at, i.correction_sent_at, i.feedback_device, i.correction_problem,
        i.approved_head, i.fix_reason, i.fix_head, i.fix_requests, i.fix_requested_at,
        i.guard_key <> '' AS has_guard_key, i.guard_text, i.merge_pr,
        ts.id IS NULL OR ts.finished_at IS NOT NULL AS session_ended,
        \(WatchmanFeedbackQueries.undoEligibleSQL("i")) AS undo_ok
        """

    /// The corrections a phone stored that no session has had yet, judged at `since` or later, oldest first: the
    /// Mac's courier types them into their live sessions (`WatchmanJournalViewModel.deliverUnsent`, #2732 H2).
    /// One written on this Mac (`feedback_device = ''`) is never the courier's: Correct… sends it, and an unsent
    /// one waits for the owner's Retry. `excluding` (the ones this run already tried) is left out before `limit`
    /// counts (H4), so a pile of held or failed ones never hides a newer one. One with a stored problem already
    /// failed (in an earlier run too): only the owner's Retry sends it again (#2811).
    package static func unsentCorrections(
        _ db: Database, since: Date, excluding: Set<Int64> = [], limit: Int = 20
    ) throws -> [WatchmanItem] {
        let skip = excluding.sorted()
        let notIn = skip.isEmpty ? "" : "AND i.id NOT IN (\(Array(repeating: "?", count: skip.count).joined(separator: ",")))"
        var arguments: StatementArguments = [AutomationDates.format(since)]
        arguments += StatementArguments(skip)
        arguments += [limit]
        return try WatchmanItem.fetchAll(db, sql: """
            SELECT \(itemColumns)
            FROM watchman_items i LEFT JOIN projects p ON p.id = i.workbench_id
            LEFT JOIN terminal_sessions ts ON ts.id = i.session_id AND ts.delete_requested_at IS NULL
            WHERE i.feedback = 'corrected' AND i.correction_sent_at IS NULL AND i.feedback_at >= ?
              AND i.feedback_device != '' AND i.correction_problem = '' \(notIn)
            ORDER BY i.feedback_at, i.id
            LIMIT ?
            """, arguments: arguments)
    }

    /// One courier sweep's read (#2732 fix round 3).
    package struct UnsentSweep: Sendable {
        /// The phones' corrections in the window that this run has not tried, oldest first, at most the limit
        /// (`unsentCorrections`): every tried id — held ones too — is left out before the limit counts (J1).
        package var fresh: [WatchmanItem] = []
        /// The held ones, read again by id whatever their number or age, while each is still a corrected row no
        /// session has had; one OK'd, sent or deleted since is not here.
        package var held: [WatchmanItem] = []
        /// The phones' unsent corrections judged before the window that no run tried and that have no stored
        /// reason yet: the courier stores "waited over a day" for them, so the phone shows Not sent (J5).
        package var expired: [Int64] = []

        package init(fresh: [WatchmanItem] = [], held: [WatchmanItem] = [], expired: [Int64] = []) {
            self.fresh = fresh
            self.held = held
            self.expired = expired
        }
    }

    /// The courier's sweep read: `tried` are the ids this run tried (held ones included), `held` the ones a
    /// session held, `since` the window's start.
    package static func unsentSweep(
        _ db: Database, since: Date, tried: Set<Int64>, held: Set<Int64>, limit: Int = 20
    ) throws -> UnsentSweep {
        let fresh = try unsentCorrections(db, since: since, excluding: tried.union(held), limit: limit)
        let heldIDs = held.sorted()
        let heldRows = heldIDs.isEmpty ? [] : try WatchmanItem.fetchAll(db, sql: """
            SELECT \(itemColumns)
            FROM watchman_items i LEFT JOIN projects p ON p.id = i.workbench_id
            LEFT JOIN terminal_sessions ts ON ts.id = i.session_id AND ts.delete_requested_at IS NULL
            WHERE i.feedback = 'corrected' AND i.correction_sent_at IS NULL AND i.feedback_device != ''
              AND i.id IN (\(Array(repeating: "?", count: heldIDs.count).joined(separator: ",")))
            ORDER BY i.feedback_at, i.id
            """, arguments: StatementArguments(heldIDs))
        let skip = tried.union(held).sorted()
        let notIn = skip.isEmpty ? "" : "AND id NOT IN (\(Array(repeating: "?", count: skip.count).joined(separator: ",")))"
        var arguments: StatementArguments = [AutomationDates.format(since)]
        arguments += StatementArguments(skip)
        arguments += [limit]
        let expired = try Int64.fetchAll(db, sql: """
            SELECT id FROM watchman_items
            WHERE feedback = 'corrected' AND correction_sent_at IS NULL AND feedback_at < ?
              AND feedback_device != '' AND correction_problem = '' \(notIn)
            ORDER BY feedback_at, id
            LIMIT ?
            """, arguments: arguments)
        return UnsentSweep(fresh: fresh, held: heldRows, expired: expired)
    }

    /// The newest `limit` nights that have an item, newest first. A night
    /// runs from 12:00 local to 12:00 the next day; an item belongs to the
    /// night it was created in, and a sleep gap to every night it overlaps.
    /// `since`/`before` keep only items created in that range, `session`
    /// only those of that session.
    package static func nights(
        _ db: Database,
        limit: Int,
        session: Int64? = nil,
        since: Date? = nil,
        before: Date? = nil,
        calendar: Calendar = .current
    ) throws -> [WatchmanNight] {
        guard limit > 0 else { return [] }
        let from = since.map(AutomationDates.format) ?? "0000-01-01T00:00:00Z"
        let until = before.map(AutomationDates.format) ?? "9999-12-31T23:59:59Z"
        // One newest-item lookup per night, each below the last night's
        // start: at most `limit` rows ever reach Swift.
        var starts: [Date] = []
        var below = until
        while starts.count < limit {
            let stamp = try String.fetchOne(db, sql: """
                SELECT created_at FROM watchman_items WHERE created_at < ?1 AND created_at >= ?2
                  AND (?3 IS NULL OR session_id = ?3)
                ORDER BY created_at DESC LIMIT 1
                """, arguments: [below, from, session])
            guard let stamp else { break }
            guard let created = AutomationDates.parse(stamp) else {
                throw WatchmanItemError.badTime(column: "created_at", value: stamp)
            }
            let start = WatchmanNight.start(of: created, calendar: calendar)
            starts.append(start)
            below = AutomationDates.format(start)
        }
        guard let oldest = starts.last else { return [] }
        let items = try WatchmanItem.fetchAll(db, sql: """
            SELECT \(itemColumns)
            FROM watchman_items i LEFT JOIN projects p ON p.id = i.workbench_id
            LEFT JOIN terminal_sessions ts ON ts.id = i.session_id AND ts.delete_requested_at IS NULL
            WHERE i.created_at >= ?1 AND i.created_at < ?2 AND (?3 IS NULL OR i.session_id = ?3)
            ORDER BY i.created_at, i.id
            """, arguments: [AutomationDates.format(max(oldest, since ?? oldest)), until, session])
        let gaps = try self.gaps(db, endingAfter: oldest)
        return starts.map { start in
            night(start, items: items.filter { WatchmanNight.start(of: $0.createdAt, calendar: calendar) == start },
                  gaps: gaps, calendar: calendar)
        }
    }

    /// How many decisions the side panel lists; the journal has them all.
    package static let panelDecisions = 50

    /// What the twin decided under the goal of `target`, newest first: an
    /// item that names a target by that target, one without by its session
    /// (Go's `ofProgress`), as the journal counts decisions (Go's
    /// `WatchmanDecidedClause`), without the owner's own merges
    /// (`WatchmanOwnerMergeClause`); beside them those the owner said in the
    /// Watchman chat (Go's `ofOwnerChat`).
    package static func decisions(
        _ db: Database, target: Int64, session: Int64, workbench: Int64?
    ) throws -> WatchmanDecisions {
        let matching = matchingSQL(decidedSQL)
        let arguments: StatementArguments = [target, session, workbench]
        let items = try WatchmanItem.fetchAll(db, sql: """
            \(matching) SELECT \(itemColumns)
            FROM watchman_items i LEFT JOIN projects p ON p.id = i.workbench_id
            LEFT JOIN terminal_sessions ts ON ts.id = i.session_id AND ts.delete_requested_at IS NULL
            WHERE i.id IN (SELECT id FROM matching) ORDER BY COALESCE(i.decided_at, i.created_at) DESC, i.id DESC LIMIT \(panelDecisions)
            """, arguments: arguments)
        let counts = try Row.fetchOne(db, sql: """
            \(matching) SELECT COUNT(*) AS total, COALESCE(SUM(feedback = '' AND \(WatchmanFeedbackQueries.judgeableSQL)), 0) AS new
            FROM watchman_items WHERE id IN (SELECT id FROM matching)
            """, arguments: arguments)
        let said = try workbench.map { try SessionDecisionQueries.saidInWatchmanChat(db, target: target, workbench: $0, limit: panelDecisions) }
        return WatchmanDecisions(items: items, total: (counts?["total"] ?? 0) + (said?.total ?? 0), new: counts?["new"] ?? 0,
                                 owner: said?.newest ?? [])
    }

    /// What under the goal of `target` waits for the owner, newest first, as
    /// the side panel's "Left for you" lists it: the rows `decisions` leaves
    /// out (Go's `WatchmanWaitingClause`), matched the same way.
    package static func waiting(
        _ db: Database, target: Int64, session: Int64, workbench: Int64?
    ) throws -> [WatchmanItem] {
        try WatchmanItem.fetchAll(db, sql: """
            \(matchingSQL(WatchmanItem.waitingSQL)) SELECT \(itemColumns)
            FROM watchman_items i LEFT JOIN projects p ON p.id = i.workbench_id
            LEFT JOIN terminal_sessions ts ON ts.id = i.session_id AND ts.delete_requested_at IS NULL
            WHERE i.id IN (SELECT id FROM matching) ORDER BY COALESCE(i.decided_at, i.created_at) DESC, i.id DESC LIMIT \(panelDecisions)
            """, arguments: [target, session, workbench])
    }

    /// The items with these ids: a decision line of the chat can be older
    /// than the panel's list.
    package static func items(_ db: Database, ids: Set<Int64>) throws -> [WatchmanItem] {
        guard !ids.isEmpty else { return [] }
        return try WatchmanItem.fetchAll(db, sql: """
            SELECT \(itemColumns)
            FROM watchman_items i LEFT JOIN projects p ON p.id = i.workbench_id
            LEFT JOIN terminal_sessions ts ON ts.id = i.session_id AND ts.delete_requested_at IS NULL
            WHERE i.id IN (\(databaseQuestionMarks(count: ids.count)))
            """, arguments: StatementArguments(ids))
    }

    /// Items the twin is deciding right now, oldest first (the busy line):
    /// the rule of Go's `db.CountDecidingWatchmanItems`, which owns it — the
    /// lease still runs. Past it Watchman stopped in the middle, and the item
    /// may stay `deciding` with nobody to take it again.
    package static func liveDeciding(_ db: Database, now: Date = Date()) throws -> [WatchmanItem] {
        try WatchmanItem.fetchAll(db, sql: """
            SELECT \(itemColumns)
            FROM watchman_items i LEFT JOIN projects p ON p.id = i.workbench_id
            LEFT JOIN terminal_sessions ts ON ts.id = i.session_id AND ts.delete_requested_at IS NULL
            WHERE i.state = 'deciding' AND i.lease_until >= ?
            ORDER BY i.created_at, i.id
            """, arguments: [AutomationDates.format(now)])
    }

    /// How many queued items of `workbench` wait for its learning to end
    /// (tuning spec §3, D5) — Go's `db.WatchmanWaitingForLearning`, the
    /// same rule (`internal/db/testdata/watchman_waiting_learning_cases.json`
    /// runs on both).
    package static func waitingForLearning(_ db: Database, workbench: Int64) throws -> Int {
        try Int.fetchOne(db, sql: """
            SELECT COUNT(*) FROM watchman_items
            JOIN watchman_workbenches w ON w.workbench_id = watchman_items.workbench_id
            WHERE watchman_items.workbench_id = ? AND \(waitingForLearningSQL)
            """, arguments: [workbench]) ?? 0
    }

    /// `waitingForLearning` of every workbench with an item waiting, by
    /// workbench id: the journal's busy line.
    package static func waitingForLearningByWorkbench(_ db: Database) throws -> [Int64: Int] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT watchman_items.workbench_id AS workbench, COUNT(*) AS n FROM watchman_items
            JOIN watchman_workbenches w ON w.workbench_id = watchman_items.workbench_id
            WHERE \(waitingForLearningSQL)
            GROUP BY watchman_items.workbench_id
            """)
        return Dictionary(rows.map { ($0["workbench"], $0["n"]) }) { first, _ in first }
    }

    /// The first line of each precedent's situation, by id: what a
    /// decision leaned on. An id whose precedent is gone is left out.
    package static func precedentTitles(_ db: Database, ids: Set<Int64>) throws -> [Int64: String] {
        guard !ids.isEmpty else { return [:] }
        let rows = try Row.fetchAll(db, sql: """
            SELECT id, situation FROM watchman_precedents WHERE id IN (\(ids.map { _ in "?" }.joined(separator: ",")))
            """, arguments: StatementArguments(Array(ids)))
        var titles: [Int64: String] = [:]
        for row in rows {
            let situation: String = row["situation"]
            let line = situation.split(whereSeparator: \.isNewline).first.map(String.init) ?? ""
            if !line.isEmpty { titles[row["id"]] = line }
        }
        return titles
    }

    /// Home's row: the newer of tonight and last night that decided or
    /// parked anything, with the merges that wait for the owner; nil when
    /// neither night did and no merge waits.
    package static func homeNight(_ db: Database, now: Date, calendar: Calendar = .current) throws -> WatchmanNightCounts? {
        guard try db.tableExists("watchman_items") else { return nil }
        let tonight = WatchmanNight.start(of: now, calendar: calendar)
        let lastNight = WatchmanNight.start(of: tonight.addingTimeInterval(-1), calendar: calendar)
        // Only [last night, tonight]: an item stamped after tonight (a clock
        // that went back) never shows as Home's night.
        var counts = try nights(db, limit: 2, since: lastNight, before: WatchmanNight.end(of: tonight, calendar: calendar),
                                calendar: calendar)
            .map(WatchmanNightCounts.init)
            .first { $0.decided + $0.waiting > 0 }
        // The merges that wait for the owner, whatever night queued them (#3058):
        // one of them alone still shows the row.
        let merges = try ownerMerges(db, workbench: nil, session: nil).count
        guard merges > 0 else { return counts }
        if counts == nil { counts = WatchmanNightCounts(start: tonight, decided: 0, unsure: 0, waiting: 0) }
        counts?.merges = merges
        return counts
    }

    /// Whether Watchman is on for any workbench (a `watchman_workbenches`
    /// row: learning or learned); false before its tables exist.
    package static func isOn(_ db: Database) throws -> Bool {
        guard try db.tableExists("watchman_workbenches") else { return false }
        return try Bool.fetchOne(db, sql: "SELECT EXISTS (SELECT 1 FROM watchman_workbenches)") ?? false
    }

    // MARK: - Merges that wait for the owner

    /// The merges that wait for the owner (#3058; the project console's read,
    /// moved): queued or deciding merge items with `owner_merge_since` set,
    /// on a session or target still armed (Go's `WatchmanItemArmed`; a
    /// session taken back drops its card). `workbench` and `session` narrow
    /// it; nil = every one. Oldest first. A card that is not JSON is nil.
    package static func ownerMerges(_ db: Database, workbench: Int64?, session: Int64?) throws -> [WatchmanOwnerMerge] {
        guard try db.tableExists("watchman_items") else { return [] }
        let rows = try Row.fetchAll(db, sql: """
            SELECT w.id, w.workbench_id, COALESCE(p.name, '') AS workbench_name,
                COALESCE(w.session_id, 0) AS session_id, COALESCE(w.target_id, 0) AS target_id,
                w.owner_merge_since, w.owner_merge_card, COALESCE(w.owner_merge_ask, '') AS owner_ask,
                COALESCE(CASE WHEN w.workbench_folder_id IS NULL THEN p.folder_path ELSE f.folder_path END, '') AS folder
            FROM watchman_items w
            JOIN projects p ON p.id = w.workbench_id
            LEFT JOIN workbench_folders f ON f.id = w.workbench_folder_id
            WHERE w.state IN ('queued', 'deciding') AND w.owner_merge_since IS NOT NULL
              AND (?1 IS NULL OR w.workbench_id = ?1) AND (?2 IS NULL OR w.session_id = ?2)
            ORDER BY w.owner_merge_since, w.id
            """, arguments: [workbench, session])
        return try rows.compactMap { row in
            let session: Int64 = row["session_id"]
            let target: Int64 = row["target_id"]
            guard try isArmed(db, session: session, target: target) else { return nil }
            let sinceText: String = row["owner_merge_since"]
            guard let since = AutomationDates.parse(sinceText) else { throw MergeReadError.badStamp(sinceText) }
            let card: String? = row["owner_merge_card"]
            return WatchmanOwnerMerge(itemID: row["id"], sessionID: session, targetID: target,
                                      workbenchID: row["workbench_id"], folder: row["folder"], since: since,
                                      card: card.flatMap(WatchmanOwnerMerge.Card.parse), ask: row["owner_ask"],
                                      workbenchName: row["workbench_name"])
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

    private enum MergeReadError: LocalizedError {
        case badStamp(String)

        var errorDescription: String? {
            switch self {
            case .badStamp(let text): "parsing owner_merge_since \"\(text)\""
            }
        }
    }

    // MARK: - Private

    /// The items under target ?1's subtree (by target, or by session ?2 and
    /// the sessions on the subtree when an item names no target) of
    /// workbench ?3 that pass `filter`, as a `matching(id)` CTE.
    private static func matchingSQL(_ filter: String) -> String {
        """
        WITH RECURSIVE sub(id) AS (SELECT ?1 UNION SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id),
        matching(id) AS (SELECT id FROM watchman_items WHERE workbench_id IS ?3
          AND CASE WHEN target_id IS NOT NULL THEN target_id IN (SELECT id FROM sub)
            ELSE session_id = ?2 OR session_id IN (SELECT ts.id FROM terminal_sessions ts
              WHERE ts.project_id IS ?3 AND ts.target_id IN (SELECT id FROM sub) AND ts.delete_requested_at IS NULL) END
          AND \(filter))
        """
    }

    /// Go's `WatchmanDecidedClause AND NOT WatchmanOwnerMergeClause`, alias-free;
    /// `WatchmanItem.waitsForOwner` is its waiting part.
    private static let decidedSQL = """
        state = 'done' AND kind NOT IN ('check', 'guard') AND NOT (kind = 'permission' AND choice = 'rewrite')
        AND outcome NOT IN ('owner_first', 'superseded')
        AND NOT (outcome IN ('parked', 'handed') AND owner_done_at IS NOT NULL)
        AND NOT (owner_done_at IS NULL AND ((outcome IN ('parked', 'handed') AND feedback = '') OR \(WatchmanItem.failedStepSQL)))
        AND NOT (outcome = 'merged' AND rationale IN (\(ownerMergeRationales.map { "'\($0)'" }.joined(separator: ", "))))
        """

    /// The rationale of a merge that is the owner's own (Go's `WatchmanOwnerMergeRationale`).
    package static let ownerMergeRationales = ["merged by someone else", "merged by the owner", "settled by the owner without a check"]

    /// Go's `watchmanArmedTargets`: every target an armed target covers.
    private static let armedTargets = """
        WITH RECURSIVE sub(id) AS (
            SELECT ref_id FROM watchman_arming WHERE scope = 'target'
            UNION
            SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id
        ) SELECT id FROM sub
        """

    /// Go's `armedSessionsFrom` (its ids): the live sessions, of a kind
    /// Watchman takes, armed directly, under an armed target or through a
    /// parent session. Computed: the registry's answer may change which kinds
    /// those are while the app runs.
    private static var armedSessions: String {
        """
        \(coveredSessions) SELECT ts.id FROM terminal_sessions ts JOIN covered ON covered.id = ts.id
        JOIN projects p ON p.id = ts.project_id WHERE ts.finished_at IS NULL AND ts.delete_requested_at IS NULL
        """
    }

    /// Opens a statement with `covered`: the sessions Watchman has, finished
    /// ones included (Go's `watchmanItemCoveredOn` asks it of a handover).
    private static var coveredSessions: String {
        """
        WITH RECURSIVE sub(id) AS (
            SELECT ref_id FROM watchman_arming WHERE scope = 'target'
            UNION
            SELECT t.id FROM targets t JOIN sub ON t.parent_id = sub.id
        ), \(WatchmanArmingQueries.coveredCTE)
        """
    }

    /// The WHERE of Go's `WatchmanWaitingForLearning` over `watchman_items`
    /// joined to its `watchman_workbenches` row `w`, but the workbench: a
    /// queued item of a kind that waits (not permission, guard, stall, merge,
    /// relevance or drive), its workbench still learning (`db.WatchmanLearningSQL`), its wait point
    /// still waiting (an ask-bound item's ask open, or a handover whose ask
    /// the twin answered), its session armed (`watchmanItemArmedSQL`).
    private static var waitingForLearningSQL: String {
        """
        watchman_items.state = 'queued'
          AND watchman_items.kind NOT IN ('permission', 'guard', 'stall', 'merge', 'relevance', 'drive')
          AND (w.learned_through IS NULL OR EXISTS (SELECT 1 FROM watchman_precedents p
               WHERE p.workbench_id = w.workbench_id AND p.flags_at IS NULL AND p.source IN ('ask','turn','permission')))
          AND (watchman_items.ref_kind <> 'ask' OR EXISTS (SELECT 1 FROM owner_asks a
               WHERE a.id = watchman_items.ref_id AND (a.status = 'open'
                 OR (watchman_items.kind = 'handover' AND a.status IN ('answered', 'delivered')
                     AND EXISTS (SELECT 1 FROM watchman_items t WHERE t.ref_kind = 'ask' AND t.ref_id = a.id
                                 AND t.kind != 'handover' AND t.state = 'done' AND t.outcome = 'answered')))))
          AND (CASE WHEN watchman_items.kind = 'handover' THEN
                 COALESCE(watchman_items.session_id IN (SELECT ref_id FROM watchman_arming WHERE scope = 'session')
                   OR watchman_items.target_id IN (\(armedTargets))
                   OR (SELECT ts.target_id FROM terminal_sessions ts
                       WHERE ts.id = watchman_items.session_id AND ts.delete_requested_at IS NULL)
                      IN (\(armedTargets))
                   OR watchman_items.session_id IN (\(coveredSessions) SELECT id FROM covered), 0)
               ELSE watchman_items.session_id IN (SELECT id FROM (\(armedSessions))) END)
        """
    }

    private static func gaps(_ db: Database, endingAfter start: Date) throws -> [ClosedRange<Date>] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT started_at, ended_at FROM watchman_gaps WHERE ended_at >= ? ORDER BY started_at
            """, arguments: [AutomationDates.format(start)])
        return try rows.map { row in
            let started: String = row["started_at"]
            let ended: String = row["ended_at"]
            guard let from = AutomationDates.parse(started) else {
                throw WatchmanItemError.badTime(column: "started_at", value: started)
            }
            guard let to = AutomationDates.parse(ended) else {
                throw WatchmanItemError.badTime(column: "ended_at", value: ended)
            }
            return from...max(from, to)
        }
    }

    private static func night(
        _ start: Date, items: [WatchmanItem], gaps: [ClosedRange<Date>], calendar: Calendar
    ) -> WatchmanNight {
        let end = WatchmanNight.end(of: start, calendar: calendar)
        var night = WatchmanNight(date: start)
        for item in items {
            if item.state != "done" {
                night.pending.append(item)
            } else if item.waitsForOwner {
                night.waiting.append(item)
            } else if item.isWaitingKind, item.ownerDoneAt != nil {
                // Marked done by the owner: no longer waiting, and not a decision.
                continue
            } else if item.outcome == "owner_first" || item.outcome == "superseded" {
                night.ownerFirst.append(item)
            } else if item.isCommand {
                night.commands.append(item)
            } else if item.kind == "check" {
                if item.isCheckNobodyRan { night.checks.append(item) }
            } else {
                night.decided.append(item)
            }
        }
        night.gaps = gaps.filter { $0.lowerBound < end && $0.upperBound > start }
        night.costUSD = items.reduce(0) { $0 + $1.costUSD }
        return night
    }
}
