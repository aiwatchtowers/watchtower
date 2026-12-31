import Foundation
import GRDB

/// What `FeatureReadiness` reads from the DB: whether each feature has
/// content, and each pipeline's newest run.
package enum ReadinessQueries {
    /// The table whose rows are a feature's content. Whole-table: one owner
    /// per workspace, and briefing/day plan count any row, not today's (a
    /// day plan's "fresh install" is no row at all, dual path with Go's
    /// `dayPlanFresh`).
    static func contentTable(_ feature: ReadinessFeature) -> String {
        switch feature {
        case .slackSync: "messages"
        case .digests: "digests"
        case .streamDigests: "stream_digests"
        case .tracks: "tracks"
        case .peopleCards: "people_cards"
        case .briefing: "briefings"
        case .dayPlan: "day_plans"
        case .ideas: "ideas"
        case .memory: "memory_nodes"
        case .inbox: "inbox_items"
        case .knowledgeIndex: "kb_documents"
        case .calendar: "calendar_events"
        case .jira: "jira_issues"
        case .linear: "linear_issues"
        }
    }

    /// The bundled user guide is indexed as `source = 'guide'`; it is not the
    /// owner's data, so it never makes the knowledge index read as filled.
    private static func contentFilter(_ feature: ReadinessFeature) -> String {
        feature == .knowledgeIndex ? " WHERE source != 'guide'" : ""
    }

    /// Tables `contentPresent`, `latestRuns`, `slackLiveVerdicts` and
    /// `clearedInbox` read, for the ReadinessCenter's ValueObservation region.
    package static let observedTables: [String] =
        ReadinessFeature.allCases.map(contentTable) + ["pipeline_runs", "jira_boards", "slack_live_status", "inbox_fresh_seen"]

    /// The Live input of `SlackMode.derive`: each provider's newest probe
    /// batch (SLACKMODE-01).
    package static func slackLiveVerdicts(_ db: Database) throws -> [String] {
        SlackModePresentation.liveVerdicts(try SlackLiveStatusRow.fetchAll(db))
    }

    /// One SELECT of EXISTS subselects; a table missing from this DB (an
    /// install mid-migration) reads as absent.
    package static func contentPresent(_ db: Database) throws -> Set<ReadinessFeature> {
        let existing = try existingTables(db, among: ReadinessFeature.allCases.map(contentTable))
        let features = ReadinessFeature.allCases.filter { existing.contains(contentTable($0)) }
        guard !features.isEmpty else { return [] }
        let columns = features
            .map { "EXISTS(SELECT 1 FROM \(contentTable($0))\(contentFilter($0))) AS \($0.rawValue)" }
            .joined(separator: ", ")
        guard let row = try Row.fetchOne(db, sql: "SELECT \(columns)") else { return [] }
        return Set(features.filter { row[$0.rawValue] as Bool })
    }

    /// Newest row (highest id, any status) per pipeline name, for the names
    /// in `ReadinessFeature.pipelineName`. A `started_at` that doesn't parse
    /// reads as `.distantPast`: the row's status still counts, but it is
    /// never "preparing".
    package static func latestRuns(_ db: Database) throws -> [String: RunSnapshot] {
        guard try existingTables(db, among: ["pipeline_runs"]).contains("pipeline_runs") else { return [:] }
        let names = ReadinessFeature.allCases.compactMap(\.pipelineName)
        let placeholders = names.map { _ in "?" }.joined(separator: ", ")
        let rows = try Row.fetchAll(
            db,
            sql: """
                SELECT pipeline, status, started_at, error_msg FROM pipeline_runs
                WHERE id IN (
                    SELECT MAX(id) FROM pipeline_runs WHERE pipeline IN (\(placeholders)) GROUP BY pipeline
                )
                """,
            arguments: StatementArguments(names)
        )
        var runs: [String: RunSnapshot] = [:]
        for row in rows {
            let startedAt: String = row["started_at"]
            runs[row["pipeline"]] = RunSnapshot(
                status: row["status"],
                startedAt: SyncProgress.parseTimestamp(startedAt) ?? .distantPast,
                errorMessage: row["error_msg"]
            )
        }
        return runs
    }

    /// `started_at` of every running `history_backfill` row (a held row
    /// included), for memory's backfill wait; a database without the table
    /// reads as none. A `started_at` that doesn't parse can't be placed in the
    /// wait window: it is logged and skipped (Go's `planTime` always writes
    /// RFC 3339, so this means a foreign write).
    package static func runningBackfillStarts(_ db: Database) throws -> [Date] {
        guard try existingTables(db, among: ["history_backfill"]).contains("history_backfill") else { return [] }
        return try String.fetchAll(db, sql: "SELECT started_at FROM history_backfill WHERE status = 'running'")
            .compactMap { value in
                guard let date = SyncProgress.parseTimestamp(value) else {
                    NSLog("ReadinessQueries: history_backfill started_at %@ does not parse; skipped", value)
                    return nil
                }
                return date
            }
    }

    /// Whether a `memory` pipeline run ever finished `done` (Go's
    /// `GetLatestPipelineRunStartedAt("memory") != ""`): after it, memory
    /// never waits for a backfill again (#578).
    package static func memoryHasRun(_ db: Database) throws -> Bool {
        guard try existingTables(db, among: ["pipeline_runs"]).contains("pipeline_runs") else { return false }
        return try Bool.fetchOne(
            db, sql: "SELECT EXISTS(SELECT 1 FROM pipeline_runs WHERE pipeline = 'memory' AND status = 'done')"
        ) ?? false
    }

    /// Whether an enabled, not removed site has a selected board — the
    /// daemon's Jira sync skips an account without one
    /// (`internal/jira/sync.go`). v1 is install-wide while Go skips per
    /// account: one site with a picked board counts for all, so a second site
    /// added with none still reads true. A database without the tables reads
    /// true: nothing to ask the owner to pick.
    package static func jiraBoardsSelected(_ db: Database) throws -> Bool {
        let tables = try existingTables(db, among: ["jira_boards", "jira_accounts"])
        guard tables.count == 2 else { return true }
        return try Bool.fetchOne(db, sql: """
            SELECT EXISTS(
                SELECT 1 FROM jira_boards b JOIN jira_accounts a ON a.id = b.account_id
                WHERE b.is_selected = 1 AND a.status != 'removed' AND a.enabled = 1
            )
            """) ?? false
    }

    /// What the clearing of the Inbox left (Go's `internal/freshstart`): nil
    /// until it ran, else the days whose briefs it remembered. Whether it ran
    /// is dual path with Go's `db.FreshStartMoment`: the setup row's moment,
    /// or the marker row's while the setup row does not know it. A database
    /// without the tables (one migration makes both) reads as never cleared.
    package static func clearedInbox(_ db: Database) throws -> ClearedInbox? {
        guard try existingTables(db, among: ["inbox_fresh_seen"]).contains("inbox_fresh_seen"),
              try Bool.fetchOne(db, sql: """
                SELECT COALESCE(
                    (SELECT NULLIF(fresh_start_at, 0) FROM inbox_setup WHERE id = 1),
                    (SELECT CAST(version AS INTEGER) FROM inbox_fresh_seen
                     WHERE source = 'google' AND account_id = 0 AND kind = 'cleared' AND ref = 'inbox'), 0) > 0
                """) == true
        else { return nil }
        return ClearedInbox(briefDays: Set(try String.fetchAll(db, sql: """
            SELECT ref FROM inbox_fresh_seen WHERE source = 'google' AND account_id = 0 AND kind = 'brief'
            """)))
    }

    private static func existingTables(_ db: Database, among names: [String]) throws -> Set<String> {
        let placeholders = names.map { _ in "?" }.joined(separator: ", ")
        return Set(try String.fetchAll(
            db,
            sql: "SELECT name FROM sqlite_master WHERE type = 'table' AND name IN (\(placeholders))",
            arguments: StatementArguments(names)
        ))
    }
}
