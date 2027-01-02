import GRDB

/// One `module_state` row; both nil when there is none.
package struct ModuleState: Equatable, Sendable {
    /// Unix seconds of the first output seen; once set it never goes back.
    package var setUpAt: Int64?
    /// Unix seconds of the owner's Remove.
    package var removedAt: Int64?

    package init(setUpAt: Int64? = nil, removedAt: Int64? = nil) {
        self.setUpAt = setUpAt
        self.removedAt = removedAt
    }
}

/// `module_state`, whose only writer after migration 00290 is the Desktop,
/// here. The conditions below make "set up" win over Remove whichever comes
/// first (spec §2.3).
package enum ModuleStateQueries {
    /// Rows of ids this version does not know are left out.
    package static func fetch(_ db: Database) throws -> [ModuleID: ModuleState] {
        var states: [ModuleID: ModuleState] = [:]
        for row in try Row.fetchAll(db, sql: "SELECT module_id, set_up_at, removed_at FROM module_state") {
            guard let id = ModuleID(rawValue: row["module_id"]) else { continue }
            states[id] = ModuleState(setUpAt: row["set_up_at"], removedAt: row["removed_at"])
        }
        return states
    }

    /// Keeps the first `set_up_at` and clears `removed_at`.
    package static func markSetUp(_ db: Database, _ id: ModuleID, at: Int64) throws {
        try db.execute(sql: """
            INSERT INTO module_state (module_id, set_up_at) VALUES (?, ?)
            ON CONFLICT(module_id) DO UPDATE SET
                set_up_at = COALESCE(module_state.set_up_at, excluded.set_up_at), removed_at = NULL
            """, arguments: [id.rawValue, at])
    }

    /// Marks a module that is not set up as removed; false when it is set up
    /// and nothing was written.
    package static func remove(_ db: Database, _ id: ModuleID, at: Int64) throws -> Bool {
        try db.execute(sql: """
            INSERT INTO module_state (module_id, removed_at) VALUES (?, ?)
            ON CONFLICT(module_id) DO UPDATE SET removed_at = excluded.removed_at
                WHERE module_state.set_up_at IS NULL
            """, arguments: [id.rawValue, at])
        return db.changesCount > 0
    }

    package static func bringBack(_ db: Database, _ id: ModuleID) throws {
        try db.execute(sql: "UPDATE module_state SET removed_at = NULL WHERE module_id = ?", arguments: [id.rawValue])
    }

    // MARK: - Output

    /// The modules that made something (spec §2.2): the twin of the
    /// conditions in `internal/db/migrations/00290_quiet_start.sql`, both
    /// tested on `internal/db/testdata/module_output_cases.json`. A table
    /// missing from this DB (an install mid-migration) reads as no output.
    package static func withOutput(_ db: Database) throws -> Set<ModuleID> {
        let tables = Set(try String.fetchAll(db, sql: "SELECT name FROM sqlite_master WHERE type = 'table'"))
        var found: Set<ModuleID> = []
        for id in ModuleID.allCases {
            for output in outputs(of: id) where output.tables.allSatisfy(tables.contains) {
                if try Bool.fetchOne(db, sql: "SELECT EXISTS(\(output.sql))") ?? false {
                    found.insert(id)
                    break
                }
            }
        }
        return found
    }

    /// The tables `withOutput` reads, for `ReadinessCenter`'s observation.
    package static let outputTables: [String] =
        Array(Set(ModuleID.allCases.flatMap { outputs(of: $0).flatMap(\.tables) })).sorted()

    private struct Output {
        let tables: [String]
        let sql: String

        /// Rows of one table, all of them or those that match `condition`.
        init(_ table: String, where condition: String? = nil) {
            tables = [table]
            sql = "SELECT 1 FROM \(table)" + (condition.map { " WHERE \($0)" } ?? "")
        }

        /// A card a built-in automation wrote.
        init(cardOf builtinID: String) {
            tables = ["automation_outputs", "automations"]
            sql = """
                SELECT 1 FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
                WHERE a.builtin_id = '\(builtinID)'
                """
        }
    }

    private static func outputs(of id: ModuleID) -> [Output] {
        switch id {
        case .workbench: [Output("projects")]
        case .watchman: [Output("watchman_arming"), Output("watchman_workbenches")]
        case .meetings: [Output("calendar_events"), Output("meeting_transcripts")]
        case .catchUp:
            // A period with nothing in it also ends 'ready'.
            [Output("catchup_recaps", where: "status = 'ready' AND CASE WHEN json_valid(body_json) THEN "
                + ["topics", "decisions", "meetings", "needs_you"]
                    .map { "COALESCE(json_array_length(body_json, '$.\($0)'), 0) > 0" }.joined(separator: " OR ")
                + " ELSE 0 END")]
        case .digests:
            [Output("digests", where: "summary != ''"),
             Output("stream_digests",
                    where: "CASE WHEN json_valid(topics_json) THEN json_array_length(topics_json) > 0 ELSE 0 END")]
        // 'insufficient_data' is the placeholder of a person with too few messages.
        case .people: [Output("people_cards", where: "status = 'active'")]
        // Entity pages for people and channels are made before any reading.
        case .memory: [Output("memory_nodes", where: "type != 'entity'")]
        case .statistics: [Output("messages")]
        case .tracks: [Output("tracks")]
        case .morningBrief:
            [Output("briefings"), Output("day_plan_items", where: "source_type NOT IN ('manual', 'calendar')"),
             Output(cardOf: "morning-brief")]
        case .ideaFinder: [Output("ideas", where: "source = 'mined'"), Output(cardOf: "idea-finder")]
        case .trackMyThreads: [Output("tracks", where: "origin = 'auto'"), Output(cardOf: "track-my-threads")]
        }
    }
}
