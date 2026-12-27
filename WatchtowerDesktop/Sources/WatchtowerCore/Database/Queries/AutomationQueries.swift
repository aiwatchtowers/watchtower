import Foundation
import GRDB

/// Reads of the automation tables. The only Swift writes are an inbox
/// output's `read_at`, `done_at` and `dismissed_at` (spec §9.6, ask #475);
/// everything else goes through `AutomationsCLI`.
package enum AutomationQueries {
    /// R-P3-6: "tokens this week" is the CLI's rolling 7 days.
    package static let tokenWindow: TimeInterval = 7 * 24 * 60 * 60

    // MARK: - List

    /// The indexed recipes whose file is present, by name.
    package static func fetchList(_ db: Database, now: Date) throws -> [AutomationListItem] {
        let automations = try Automation.fetchAll(db, sql: """
            SELECT * FROM automations WHERE removed_at IS NULL ORDER BY name COLLATE NOCASE, id
            """)
        guard !automations.isEmpty else { return [] }

        var tokens: [Int64: Int64] = [:]
        let since = AutomationDates.format(now.addingTimeInterval(-tokenWindow))
        for row in try Row.fetchAll(db, sql: """
            SELECT automation_id, SUM(input_tokens + output_tokens) AS tokens FROM automation_runs
            WHERE started_at >= ? GROUP BY automation_id
            """, arguments: [since]) {
            tokens[row["automation_id"]] = row["tokens"]
        }

        let lastRuns = try newestRunPerAutomation(db, active: false)
        let activeRuns = try newestRunPerAutomation(db, active: true)
        let grants = Dictionary(grouping: try AutomationToolGrant.fetchAll(db, sql: "SELECT * FROM automation_tool_grants"),
                                by: \.automationID)

        return automations.map { a in
            AutomationListItem(
                automation: a,
                lastRun: lastRuns[a.id],
                activeRun: activeRuns[a.id],
                tokens7d: tokens[a.id] ?? 0,
                badges: AutomationListItem.badges(for: a, grants: grants[a.id] ?? []),
                triggerText: AutomationTriggerText.describe(kind: a.triggerKind, specJSON: a.triggerSpecJSON)
            )
        }
    }

    /// One indexed recipe, removed or not; nil when the row is gone.
    package static func fetchAutomation(_ db: Database, id: Int64) throws -> Automation? {
        try Automation.fetchOne(db, sql: "SELECT * FROM automations WHERE id = ?", arguments: [id])
    }

    /// The key of Go's `InstructionOriginLine`.
    package static let instructionOriginKey = "instruction_origin"

    /// Whether the recipe has the mark now or had it in an earlier run: twin of
    /// Go's `automations.InstructionOriginUnknown`, dry runs left out as there. True
    /// for a row that is gone.
    package static func instructionOriginUnknown(_ db: Database, id: Int64) throws -> Bool {
        try Bool.fetchOne(db, sql: """
            SELECT instr(a.recipe_text, :key) > 0 OR EXISTS (
                SELECT 1 FROM automation_runs r
                WHERE r.automation_id = a.id AND r.trigger != 'dry_run' AND r.recipe_hash != ''
                    AND instr(r.recipe_snapshot, :key) > 0)
            FROM automations a WHERE a.id = :id
            """, arguments: ["key": instructionOriginKey, "id": id]) ?? true
    }

    private static let activeStatuses = "('queued','running','waiting')"

    /// Whether a run of this automation, a dry run included, has not ended.
    package static func hasActiveRun(_ db: Database, automationID: Int64) throws -> Bool {
        try Bool.fetchOne(
            db,
            sql: "SELECT EXISTS(SELECT 1 FROM automation_runs WHERE automation_id = ? AND status IN \(activeStatuses))",
            arguments: [automationID]) ?? false
    }

    private static func newestRunPerAutomation(_ db: Database, active: Bool, dryRuns: Bool = true) throws
        -> [Int64: AutomationRun] {
        let filter = (active ? "IN \(activeStatuses)" : "NOT IN \(activeStatuses)")
            + (dryRuns ? "" : " AND trigger != 'dry_run'")
        let runs = try AutomationRun.fetchAll(db, sql: """
            SELECT * FROM automation_runs WHERE id IN (
                SELECT MAX(id) FROM automation_runs WHERE status \(filter) GROUP BY automation_id)
            """)
        return Dictionary(uniqueKeysWithValues: runs.map { ($0.automationID, $0) })
    }

    /// Each automation's newest ended run that is not a dry run: what
    /// `AutomationFailureWatch` judges (a dry run never hides a failure).
    package static func newestEndedRuns(_ db: Database) throws -> [Int64: AutomationRun] {
        try newestRunPerAutomation(db, active: false, dryRuns: false)
    }

    /// Every automation row's id, removed recipes included: the failure
    /// watch keeps the state of a recipe whose file is only briefly gone.
    package static func allIDs(_ db: Database) throws -> Set<Int64> {
        Set(try Int64.fetchAll(db, sql: "SELECT id FROM automations"))
    }

    /// Whether row `id` exists and is not removed (`removed_at` unset).
    package static func isLive(_ db: Database, id: Int64) throws -> Bool {
        try Bool.fetchOne(db, sql: "SELECT EXISTS (SELECT 1 FROM automations WHERE id = ? AND removed_at IS NULL)",
                          arguments: [id]) ?? false
    }

    // MARK: - Card

    package static func fetchRuns(_ db: Database, automationID: Int64, limit: Int) throws -> [AutomationRun] {
        try AutomationRun.fetchAll(db, sql: """
            SELECT * FROM automation_runs WHERE automation_id = ? ORDER BY id DESC LIMIT ?
            """, arguments: [automationID, limit])
    }

    /// The runs with these ids in one SELECT (the quick-run finish watch);
    /// a missing id is absent, and no ids run no query.
    package static func fetchRuns(_ db: Database, ids: [Int64]) throws -> [AutomationRun] {
        guard !ids.isEmpty else { return [] }
        let marks = Array(repeating: "?", count: ids.count).joined(separator: ",")
        return try AutomationRun.fetchAll(db, sql: "SELECT * FROM automation_runs WHERE id IN (\(marks))",
                                          arguments: StatementArguments(ids))
    }

    package static func fetchSteps(_ db: Database, runID: Int64) throws -> [AutomationRunStep] {
        try AutomationRunStep.fetchAll(db, sql: """
            SELECT * FROM automation_run_steps WHERE run_id = ? ORDER BY seq
            """, arguments: [runID])
    }

    package static func fetchGrants(_ db: Database, automationID: Int64) throws -> [AutomationToolGrant] {
        try AutomationToolGrant.fetchAll(db, sql: """
            SELECT * FROM automation_tool_grants WHERE automation_id = ? ORDER BY tool
            """, arguments: [automationID])
    }

    package static func fetchReports(_ db: Database, automationID: Int64, limit: Int) throws -> [AutomationOutput] {
        try AutomationOutput.fetchAll(db, sql: """
            SELECT * FROM automation_outputs WHERE automation_id = ? AND kind = 'report'
            ORDER BY created_at DESC, id DESC LIMIT ?
            """, arguments: [automationID, limit])
    }

    // MARK: - Sidebar badge

    /// Automations needing confirmation + runs waiting on the owner (an
    /// approval or an ask — R-P3-7; a session or the app is not the owner).
    package static func attentionCount(_ db: Database) throws -> Int {
        let confirm = try Int.fetchOne(db, sql: """
            SELECT COUNT(*) FROM automations
            WHERE parse_error = '' AND removed_at IS NULL AND confirmed_hash != approval_hash
            """) ?? 0
        let waits = try Int.fetchOne(db, sql: """
            SELECT COUNT(*) FROM automation_runs WHERE status = 'waiting' AND waiting_reason IN ('approval','ask')
            """) ?? 0
        return confirm + waits
    }

    // MARK: - Inbox outputs

    /// An open card: an inbox output neither done nor dismissed. Read or not
    /// is a third, separate state (`read_at`, written when the owner opens it).
    private static let openInbox = "o.kind = 'inbox' AND o.done_at IS NULL AND o.dismissed_at IS NULL"
    private static let unreadInbox = "\(openInbox) AND o.read_at IS NULL"

    /// Open inbox outputs, the most recently changed first (`changed_at`: a
    /// living card moves up only when its content changed, never on a
    /// same-hash rewrite), with their automation's name, its workbench and
    /// the recipe's state; unread ones only unless `includeRead` (the Inbox
    /// lists read cards too, Home only unread ones). `since` keeps only the
    /// ones changed then or later and `limit` caps the rows (Home's window);
    /// the Inbox passes neither. `excludingAutomation` leaves one
    /// automation's cards out before the cap (Home leaves out the
    /// `needs-approval` built-in's, APPROVAL-01).
    package static func fetchInboxOutputs(
        _ db: Database,
        since: Date? = nil,
        limit: Int? = nil,
        includeRead: Bool = false,
        excludingAutomation: Int64? = nil,
        ids: [Int64]? = nil
    ) throws -> [AutomationOutputCard] {
        // needs_confirmation and runnable are `Automation.needsConfirmation`
        // and `Automation.isRunnable` (Go `Runnable()`), in SQL.
        var sql = """
            SELECT o.id, o.automation_id, o.run_id, o.title, o.body, o.priority, o.created_at, o.link,
                o.actions_json, o.read_at, o.pressed_action, o.pressed_run_id,
                o.blocks_json, o.output_key, o.content_hash, o.written_at,
                o.changed_at,
                COALESCE(NULLIF(a.name, ''), a.slug) AS name, a.project_id, a.parse_error,
                a.removed_at IS NOT NULL AS removed,
                (a.parse_error = '' AND a.removed_at IS NULL AND a.confirmed_hash != a.approval_hash)
                    AS needs_confirmation,
                (a.parse_error = '' AND a.enabled AND a.removed_at IS NULL AND a.confirmed_hash != ''
                    AND a.confirmed_hash = a.approval_hash) AS runnable
            FROM automation_outputs o JOIN automations a ON a.id = o.automation_id
            WHERE \(ids.map { "o.id IN (" + $0.map { _ in "?" }.joined(separator: ",") + ")" }
                ?? (includeRead ? openInbox : unreadInbox))
            """
        var arguments = StatementArguments(ids ?? [])
        if let since {
            sql += " AND o.changed_at >= ?"
            arguments += [AutomationDates.format(since)]
        }
        if let excludingAutomation {
            sql += " AND o.automation_id != ?"
            arguments += [excludingAutomation]
        }
        // `changed_at` is backfilled by migration 00182 and written by every
        // Go writer since, so the order uses `idx_automation_outputs_changed`.
        sql += " ORDER BY o.changed_at DESC, o.id DESC"
        if let limit {
            sql += " LIMIT ?"
            arguments += [limit]
        }
        let rows = try Row.fetchAll(db, sql: sql, arguments: arguments)
        return rows.map { row in
            AutomationOutputCard(
                id: row["id"],
                automationID: row["automation_id"],
                automationName: row["name"],
                runID: row["run_id"],
                title: row["title"],
                body: row["body"],
                priority: row["priority"],
                createdAt: AutomationDates.parse(row["created_at"]) ?? .distantPast,
                link: row["link"],
                actionsJSON: row["actions_json"],
                readAt: AutomationDates.parse(row["read_at"]),
                pressedAction: row["pressed_action"],
                pressedRunID: row["pressed_run_id"],
                workbenchID: row["project_id"],
                recipeState: AutomationHeaderButton.state(
                    parseError: row["parse_error"], needsConfirmation: row["needs_confirmation"],
                    runnable: row["runnable"]
                ),
                recipeRemoved: row["removed"],
                blocksJSON: row["blocks_json"],
                outputKey: row["output_key"],
                contentHash: row["content_hash"],
                writtenAt: AutomationDates.parse(row["written_at"]),
                changedAt: AutomationDates.parse(row["changed_at"])
            )
        }
    }

    /// The people the open cards' `person` blocks name by `avatar.slack_user`
    /// ("<account>:<user id>", the `users` key), as their best name: what
    /// the card draws instead of an image (a card never fetches one). A
    /// user the local table does not know is absent, so the block draws
    /// the initials of the name the recipe wrote. A `blocks_json` that is
    /// not JSON, or a block that is not an object, names nobody (the card
    /// draws its unreadable fallback). Every `json_extract` on a block is
    /// behind `json_each`'s own `b.type = 'object'` (not `json_type(b.value)`,
    /// which parses a text element as JSON too): a text element would fail
    /// the whole read, and SQLite may evaluate the join before the WHERE.
    package static func artifactPeople(_ db: Database) throws -> [String: String] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT DISTINCT u.id, u.name, u.display_name, u.real_name
            FROM automation_outputs o,
                json_each(CASE WHEN json_valid(o.blocks_json) THEN o.blocks_json ELSE '{}' END, '$.blocks') b
            JOIN users u ON u.id = CASE WHEN b.type = 'object'
                THEN json_extract(b.value, '$.avatar.slack_user') END
            WHERE \(openInbox) AND o.blocks_json != ''
              AND CASE WHEN b.type = 'object' THEN json_extract(b.value, '$.type') END = 'person'
            """)
        var names: [String: String] = [:]
        for row in rows {
            let id: String = row["id"]
            let candidates: [String] = [row["display_name"], row["real_name"], row["name"]]
            names[id] = candidates.first { !$0.isEmpty } ?? id
        }
        return names
    }

    /// The badge and Home: unread open cards.
    package static func inboxOutputCount(_ db: Database) throws -> Int {
        try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM automation_outputs o WHERE \(unreadInbox)") ?? 0
    }

    // MARK: - Labels

    /// The automation a run belongs to; nil when the run is gone.
    package static func automationID(_ db: Database, runID: Int64) throws -> Int64? {
        try Int64.fetchOne(db, sql: "SELECT automation_id FROM automation_runs WHERE id = ?", arguments: [runID])
    }

    /// The saved automation whose recipe is at `path` (`automations.path` is
    /// unique); nil when there is none, or its file is gone.
    package static func automationID(_ db: Database, path: String) throws -> Int64? {
        try Int64.fetchOne(db, sql: "SELECT id FROM automations WHERE path = ? AND removed_at IS NULL",
                           arguments: [path])
    }

    /// "⚙ <name> · run #<id>" for each run that exists; a missing run is
    /// absent from the map.
    package static func runLabels(_ db: Database, runIDs: [Int64]) throws -> [Int64: String] {
        guard !runIDs.isEmpty else { return [:] }
        let marks = Array(repeating: "?", count: runIDs.count).joined(separator: ",")
        var out: [Int64: String] = [:]
        for row in try Row.fetchAll(db, sql: """
            SELECT r.id, COALESCE(NULLIF(a.name, ''), a.slug) AS name FROM automation_runs r JOIN automations a ON a.id = r.automation_id
            WHERE r.id IN (\(marks))
            """, arguments: StatementArguments(runIDs)) {
            let id: Int64 = row["id"]
            let name: String = row["name"]
            out[id] = "⚙ \(name) · run #\(id)"
        }
        return out
    }
    /// "⚙ <name> · run #<id>" for each ask an automation run filed
    /// (`ask()`, spec §13.3); an agent's ask, or a missing one, is absent.
    package static func askLabels(_ db: Database, askIDs: [Int64]) throws -> [Int64: String] {
        guard !askIDs.isEmpty else { return [:] }
        let marks = Array(repeating: "?", count: askIDs.count).joined(separator: ",")
        var out: [Int64: String] = [:]
        for row in try Row.fetchAll(db, sql: """
            SELECT q.id, q.automation_run_id AS run_id, COALESCE(NULLIF(a.name, ''), a.slug) AS name
            FROM owner_asks q JOIN automation_runs r ON r.id = q.automation_run_id
            JOIN automations a ON a.id = r.automation_id
            WHERE q.id IN (\(marks)) AND \(OwnerAskQueries.notInSpecLoop("q"))
            """, arguments: StatementArguments(askIDs)) {
            let id: Int64 = row["id"]
            let runID: Int64 = row["run_id"]
            let name: String = row["name"]
            out[id] = "⚙ \(name) · run #\(runID)"
        }
        return out
    }

    // MARK: - Workbench sessions (P5, spec §13.1)

    /// A session step's `args_json` as Go's SDK writes it, agent and title
    /// resolved.
    private struct SessionStepArgs: Decodable {
        let prompt: String
        let agent: String
        let title: String
    }

    /// What the run read before a waiting session step (Go's
    /// `sessionRawReads`): every source for a summary that does not say, an
    /// empty one (a step from before Go wrote the reads) included.
    private static func scriptReads(_ summary: String) -> [LocalOnlySettings.ScriptRead] {
        struct Summary: Decodable {
            let reads: [LocalOnlySettings.ScriptRead]

            enum CodingKeys: String, CodingKey { case reads = "raw_reads" }
        }
        guard let decoded = try? JSONDecoder().decode(Summary.self, from: Data(summary.utf8)) else {
            return LocalOnlySettings.Source.allCases.map { .init(source: $0, by: "an earlier step") }
        }
        return decoded.reads
    }

    /// The `session()` steps of workbench runs waiting for the app — step
    /// waiting with no session attached, run waiting with reason `app` — in
    /// step order (Go's `PendingAutomationSessionSteps`). A step whose args
    /// cannot be read is left out and named in `unreadable` (the caller logs
    /// it once): Go validated them, so such a row is broken, and its run
    /// waits until its pause timeout.
    package static func fetchPendingSessionRequests(_ db: Database) throws
        -> (requests: [PendingSessionRequest], unreadable: [Int64]) {
        let rows = try Row.fetchAll(db, sql: """
            SELECT st.id, st.run_id, a.id AS automation_id, a.project_id, st.args_json, st.result_summary,
                COALESCE(NULLIF(a.name, ''), a.slug) AS name
            FROM automation_run_steps st
            JOIN automation_runs r ON r.id = st.run_id
            JOIN automations a ON a.id = r.automation_id
            WHERE st.kind = 'session' AND st.status = 'waiting' AND st.session_id IS NULL AND st.finished_at IS NULL
              AND r.status = 'waiting' AND r.waiting_reason = 'app'
              AND a.scope = 'workbench' AND a.project_id IS NOT NULL
            ORDER BY st.id
            """)
        var requests: [PendingSessionRequest] = []
        var unreadable: [Int64] = []
        for row in rows {
            let stepID: Int64 = row["id"]
            let runID: Int64 = row["run_id"]
            let name: String = row["name"]
            let json: String = row["args_json"]
            guard let args = try? JSONDecoder().decode(SessionStepArgs.self, from: Data(json.utf8)),
                  !args.prompt.isEmpty, let agent = AgentKind(rawValue: args.agent) else {
                unreadable.append(stepID)
                continue
            }
            requests.append(PendingSessionRequest(
                stepID: stepID, runID: runID, automationID: row["automation_id"], projectID: row["project_id"],
                automationName: name, prompt: args.prompt,
                title: args.title.isEmpty ? "⚙ \(name) · run #\(runID)" : args.title, agent: agent,
                reads: scriptReads(row["result_summary"])
            ))
        }
        return (requests, unreadable)
    }

    /// `terminal_sessions s` rows of run `?` that no step names.
    private static let unattachedSessionsWhere = """
        s.automation_run_id = ?
          AND NOT EXISTS (SELECT 1 FROM automation_run_steps st WHERE st.session_id = s.id)
        """

    /// A session of run `runID` that no step names: the app created it but
    /// did not attach it (a crash between the two), so it is adopted rather
    /// than a second one launched. The oldest such row. A row the owner
    /// deleted (`delete_requested_at`, board #1716) is never adopted: the
    /// run's poll launches a new session for the step, as after a delete.
    package static func unattachedSession(_ db: Database, runID: Int64) throws -> TerminalSession? {
        try TerminalSession.fetchOne(db, sql: """
            SELECT \(TerminalSessionQueries.sessionColumns("s")) FROM terminal_sessions s
            WHERE \(unattachedSessionsWhere) AND s.delete_requested_at IS NULL
            ORDER BY s.id LIMIT 1
            """, arguments: [runID])
    }

    /// Takes the run marker off run `runID`'s sessions that no step names —
    /// the row a refused launch left — so no later poll adopts one (Go
    /// attaches only a session of the step's run). Deleting rows too: a
    /// Resume must never make one adoptable later. The rows stay; returns
    /// their ids.
    @discardableResult
    package static func disownUnattachedSessions(_ db: Database, runID: Int64) throws -> [Int64] {
        let ids = try Int64.fetchAll(db, sql: """
            SELECT s.id FROM terminal_sessions s WHERE \(unattachedSessionsWhere)
            ORDER BY s.id
            """, arguments: [runID])
        guard !ids.isEmpty else { return [] }
        try db.execute(sql: """
            UPDATE terminal_sessions SET automation_run_id = NULL WHERE id IN (\(ids.map { _ in "?" }.joined(separator: ",")))
            """, arguments: StatementArguments(ids))
        return ids
    }

    /// The `session()` steps still waiting on a session attached to them,
    /// their run still waiting: the sessions whose end the app reports. A
    /// session that finished or failed, or whose row is gone or deleting
    /// (board #1716), is left out —
    /// the run's wait reads those ends itself (spec §13.1).
    package static func waitingSessionSteps(_ db: Database) throws -> [(stepID: Int64, sessionID: Int64)] {
        let rows = try Row.fetchAll(db, sql: """
            SELECT st.id, st.session_id FROM automation_run_steps st JOIN automation_runs r ON r.id = st.run_id
            JOIN terminal_sessions s ON s.id = st.session_id
            WHERE st.kind = 'session' AND st.status = 'waiting'
              AND st.finished_at IS NULL AND r.status = 'waiting'
              AND s.finished_at IS NULL AND s.agent_failed_at IS NULL AND s.delete_requested_at IS NULL
            ORDER BY st.id
            """)
        return rows.map { (stepID: $0["id"], sessionID: $0["session_id"]) }
    }

    // MARK: - Workbench header buttons (P5, spec §12.4)

    private struct ButtonSpec: Decodable {
        struct Button: Decodable {
            let label: String?
            let confirm: Bool

            enum CodingKeys: String, CodingKey { case label, confirm }

            init(from decoder: Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                label = try c.decodeIfPresent(String.self, forKey: .label)
                confirm = try c.decodeIfPresent(Bool.self, forKey: .confirm) ?? false
            }
        }

        let button: Button?
    }

    /// Every not-removed `trigger.button` recipe of workbench `projectID`, in
    /// slug order. A spec without a label shows the recipe's name.
    package static func headerButtons(_ db: Database, projectID: Int64) throws -> [AutomationHeaderButton] {
        let automations = try Automation.fetchAll(db, sql: """
            SELECT * FROM automations
            WHERE scope = 'workbench' AND project_id = ? AND trigger_kind = 'button' AND removed_at IS NULL
            ORDER BY slug, id
            """, arguments: [projectID])
        guard !automations.isEmpty else { return [] }
        let active = try newestRunPerAutomation(db, active: true)
        return automations.map { headerButton($0, activeRunID: active[$0.id]?.id) }
    }

    /// The same buttons as `headerButtons(_:projectID:)` for every workbench
    /// at once, built from the list's items (their active run included), so
    /// a list read costs no query per workbench.
    package static func headerButtonsByProject(_ items: [AutomationListItem]) -> [Int64: [AutomationHeaderButton]] {
        let buttons = items.filter { $0.automation.scope == .workbench && $0.automation.triggerKind == "button" }
            .sorted { ($0.automation.slug, $0.automation.id) < ($1.automation.slug, $1.automation.id) }
        return Dictionary(grouping: buttons.compactMap { item in
            item.automation.projectID.map { ($0, headerButton(item.automation, activeRunID: item.activeRun?.id)) }
        }, by: \.0).mapValues { $0.map(\.1) }
    }

    /// One button of `a`; the ⚡ menu also rebuilds one at a click from the
    /// automation as it is then. A form this build cannot read counts as a
    /// form: a `confirm` recipe is refused up front, not asked first.
    package static func headerButton(_ a: Automation, activeRunID: Int64?) -> AutomationHeaderButton {
        let spec = try? JSONDecoder().decode(ButtonSpec.self, from: Data(a.triggerSpecJSON.utf8))
        let label = spec?.button?.label.flatMap { $0.isEmpty ? nil : $0 } ?? (a.name.isEmpty ? a.slug : a.name)
        return AutomationHeaderButton(
            automationID: a.id, slug: a.slug, label: label, confirm: spec?.button?.confirm ?? false,
            state: AutomationHeaderButton.state(of: a), activeRunID: activeRunID,
            hasInputs: !a.inputs.isEmpty || a.inputsUnreadable
        )
    }
}
