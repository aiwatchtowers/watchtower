import Foundation
import GRDB

package enum TerminalSessionQueryError: LocalizedError, Equatable {
    case emptyTitle
    case notFound(Int64)
    case missingSessionID
    /// A kind no session row has: Go's refusal word for word
    /// (`AgentKind.unsupportedRefusal`), the one string every hub sends.
    case unsupportedKind(String)

    package var errorDescription: String? {
        switch self {
        case .emptyTitle: "A session needs a name."
        case let .notFound(id): "Terminal session \(id) no longer exists."
        case .missingSessionID: "A Claude Code session needs a session id."
        case let .unsupportedKind(raw): AgentKind.unsupportedRefusal(raw)
        }
    }
}

/// Embedded terminal sessions (spec 2026-09-30-project-workspace-sessions).
/// The Desktop owns every write except the AI title, which Go writes with
/// `title_source = 'ai'`.
package enum TerminalSessionQueries {
    private static let now = "strftime('%Y-%m-%dT%H:%M:%SZ','now')"

    /// A `TerminalSession` read's columns: the row, plus its automation
    /// run's trigger (`automationRunTrigger`) and whether that run was
    /// claimed (`automationRunClaimed`: out of the queue with a start time,
    /// and not the paused hold's cancel; Go `sessionstart.runClaimed`) for
    /// the origin its agent and its AI title carry. `table` is the row's
    /// table name or alias.
    package static func sessionColumns(_ table: String = "terminal_sessions") -> String {
        let run = "FROM automation_runs r WHERE r.id = \(table).automation_run_id"
        let claimed = "r.status <> 'queued' AND r.started_at IS NOT NULL "
            + "AND NOT (r.status = 'cancelled' AND r.error = '\(CLIRunnerError.backgroundAIPausedText)')"
        return "\(table).*, (SELECT r.trigger \(run)) AS automation_run_trigger, "
            + "(SELECT \(claimed) \(run)) AS automation_run_claimed"
    }

    package struct NewSession: Sendable {
        package var projectID: Int64?
        package var kind: TerminalSession.Kind
        package var title: String
        package var targetID: Int64?
        package var folderPath: String
        /// The agent's own session id. Required (non-empty) when the app
        /// chooses it (`AgentSessionCaps.appSessionID`); nil for a shell, and
        /// for a new row of an agent that mints its own (Codex).
        package var agentSessionID: String?
        /// Set when Watchtower created the session's worktree (00114).
        package var worktreeBranch: String?
        package var worktreeBase: String?
        /// The automation run starting this session (00122); nil = the owner.
        package var automationRunID: Int64?
        /// The workbench folder (00209). nil on a workbench row = its home
        /// folder: this insert is the no-CLI fallback, which only ever starts
        /// in the home folder (`workbench session start` places every other).
        package var workbenchFolderID: Int64?

        package init(
            projectID: Int64?,
            kind: TerminalSession.Kind,
            title: String,
            targetID: Int64? = nil,
            folderPath: String,
            agentSessionID: String? = nil,
            worktreeBranch: String? = nil,
            worktreeBase: String? = nil,
            automationRunID: Int64? = nil,
            workbenchFolderID: Int64? = nil
        ) {
            self.projectID = projectID
            self.kind = kind
            self.title = title
            self.targetID = targetID
            self.folderPath = folderPath
            self.agentSessionID = agentSessionID
            self.worktreeBranch = worktreeBranch
            self.worktreeBase = worktreeBase
            self.automationRunID = automationRunID
            self.workbenchFolderID = workbenchFolderID
        }
    }

    /// Throws `missingSessionID` for a row of an agent whose id the app
    /// chooses (`AgentSessionCaps.appSessionID`: Claude Code) without one,
    /// NULL or empty, and `unsupportedKind` for a kind this build does not
    /// know. Since 00262 the schema names no agent, so these two checks are
    /// the Desktop writer's (Go's is `db.RegisterKindValidator`).
    /// A workbench row records its folder (00209): the given one, else the
    /// home folder; a standalone terminal none.
    package static func create(_ db: Database, _ new: NewSession) throws -> TerminalSession {
        // The kind is checked against the agent registry before any row
        // exists: an id no session row has is refused, never stored.
        if new.kind.isUnsupported {
            throw TerminalSessionQueryError.unsupportedKind(new.kind.rawValue)
        }
        if new.kind.agent?.session.caps.appSessionID == true, new.agentSessionID?.isEmpty ?? true {
            throw TerminalSessionQueryError.missingSessionID
        }
        var folderID = new.workbenchFolderID
        if folderID == nil, let projectID = new.projectID {
            folderID = try WorkbenchFolderQueries.homeFolderID(db, workbenchID: projectID)
        }
        try db.execute(
            sql: """
                INSERT INTO terminal_sessions
                    (project_id, kind, title, target_id, folder_path, agent_session_id,
                     worktree_branch, worktree_base, automation_run_id, workbench_folder_id)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                """,
            arguments: [
                new.projectID, new.kind.rawValue, new.title, new.targetID, new.folderPath,
                new.agentSessionID, new.worktreeBranch, new.worktreeBase, new.automationRunID, folderID
            ]
        )
        let id = db.lastInsertedRowID
        guard let row = try fetch(db, id: id) else { throw TerminalSessionQueryError.notFound(id) }
        return row
    }

    package static func fetch(_ db: Database, id: Int64) throws -> TerminalSession? {
        try TerminalSession.fetchOne(db, sql: "SELECT \(sessionColumns()) FROM terminal_sessions WHERE id = ?", arguments: [id])
    }

    /// The rows of `ids` that exist and are not being deleted.
    package static func fetchNotDeleting(_ db: Database, ids: Set<Int64>) throws -> [TerminalSession] {
        try TerminalSession.fetchAll(db, sql: """
            SELECT \(sessionColumns()) FROM terminal_sessions
            WHERE id IN (\(databaseQuestionMarks(count: ids.count))) AND delete_requested_at IS NULL ORDER BY id
            """, arguments: StatementArguments(ids.sorted()))
    }

    /// Whether the row's agent reported a state in this run: a relaunch
    /// clears `agent_state`. False for a row being deleted. Not part of `TerminalSession`: only the title
    /// poll reads it with the row.
    package static func hasReportedState(_ db: Database, id: Int64) throws -> Bool {
        try Bool.fetchOne(
            db, sql: "SELECT agent_state IS NOT NULL FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NULL",
            arguments: [id]
        ) ?? false
    }

    /// Where a start Go runs (`workbench session start`, Go hub 3 Task 8)
    /// stands for its row, as the row says it. Go writes it; the Desktop only
    /// its launches' hook sentence in the notice (`HookNotice`).
    /// (Deliberately not part of `TerminalSession`: only a start reads it.)
    package struct GoStartRow: Equatable, Sendable {
        /// Go recorded the start's failure (`agent_failed_at` set): its
        /// `agent_error` ("" when none); nil while none is recorded.
        package var failure: String?
        /// The owner's line about the place (`start_notice`, 00184); nil = none.
        package var notice: String?

        package init(failure: String? = nil, notice: String? = nil) {
            self.failure = failure
            self.notice = notice
        }
    }

    /// nil when the row is gone (deleted, or a start whose failure could not
    /// even be recorded).
    package static func goStartRow(_ db: Database, id: Int64) throws -> GoStartRow? {
        guard let row = try Row.fetchOne(
            db, sql: "SELECT agent_failed_at, agent_error, start_notice FROM terminal_sessions WHERE id = ?",
            arguments: [id]
        ) else { return nil }
        let failedAt: String? = row["agent_failed_at"]
        let reason: String? = row["agent_error"]
        let notice: String? = row["start_notice"]
        return GoStartRow(failure: failedAt == nil ? nil : reason ?? "", notice: notice?.isEmpty == false ? notice : nil)
    }

    /// The row's start notice as `HookNotice` edits it, "" for none; nil when
    /// the row is gone, marked for deletion or past the launch `launchGen`
    /// (nil: any launch).
    static func startNotice(_ db: Database, id: Int64, launchGen: Int64?) throws -> String? {
        try String.fetchOne(
            db, sql: """
                SELECT COALESCE(start_notice, '') FROM terminal_sessions
                WHERE id = ? AND launch_gen = COALESCE(?, launch_gen) AND delete_requested_at IS NULL
                """,
            arguments: [id, launchGen]
        )
    }

    /// Writes the start notice while it still reads `held` and the row is at
    /// the launch `launchGen` (nil: any); false when another writer changed
    /// it, the row was launched again, or it is gone.
    static func replaceStartNotice(_ db: Database, id: Int64, launchGen: Int64?, held: String, with next: String) throws -> Bool {
        try db.execute(
            sql: """
                UPDATE terminal_sessions SET start_notice = NULLIF(?, '')
                WHERE id = ? AND launch_gen = COALESCE(?, launch_gen) AND COALESCE(start_notice, '') = ?
                """,
            arguments: [next, id, launchGen, held]
        )
        return db.changesCount > 0
    }

    /// Whether row `id`'s agent called `finish_session` and has not worked
    /// since (`finished_at` set; Go clears it on any `working` write). False
    /// for a missing row. Read-only: Go writes the column.
    package static func isFinished(_ db: Database, id: Int64) throws -> Bool {
        try Bool.fetchOne(
            db, sql: "SELECT finished_at IS NOT NULL FROM terminal_sessions WHERE id = ?", arguments: [id]
        ) ?? false
    }

    package static func fetchForWorkbench(_ db: Database, projectID: Int64) throws -> [TerminalSession] {
        try TerminalSession.fetchAll(
            db,
            sql: """
                SELECT \(sessionColumns()) FROM terminal_sessions WHERE project_id = ? AND delete_requested_at IS NULL
                ORDER BY last_active_at DESC, id DESC
                """,
            arguments: [projectID]
        )
    }

    /// Every workbench's sessions, most recently active first — the ⌘K
    /// palette's data (board #252). Standalone terminals are left out.
    package static func fetchAllWorkbenchSessions(_ db: Database) throws -> [TerminalSession] {
        try TerminalSession.fetchAll(
            db,
            sql: """
                SELECT \(sessionColumns()) FROM terminal_sessions WHERE project_id IS NOT NULL AND delete_requested_at IS NULL
                ORDER BY last_active_at DESC, id DESC
                """
        )
    }

    package static func fetchStandalone(_ db: Database) throws -> [TerminalSession] {
        try TerminalSession.fetchAll(
            db,
            sql: """
                SELECT \(sessionColumns()) FROM terminal_sessions WHERE project_id IS NULL AND delete_requested_at IS NULL
                ORDER BY last_active_at DESC, id DESC
                """
        )
    }

    /// Whether the session's own agent has worked in the worktree at one of
    /// `roots` on `branch` ('' = a detached HEAD): a pair the state hooks
    /// recorded in `terminal_session_worktrees` (migration 00111). Pass the
    /// worktree top both as given and symlink-resolved — the hooks store the
    /// resolved path.
    package static func hasWorktree(_ db: Database, sessionID: Int64, roots: [String], branch: String) throws -> Bool {
        guard !roots.isEmpty else { return false }
        let marks = Array(repeating: "?", count: roots.count).joined(separator: ", ")
        return try Bool.fetchOne(
            db,
            sql: """
                SELECT EXISTS (SELECT 1 FROM terminal_session_worktrees
                WHERE session_id = ? AND branch = ? AND root IN (\(marks)))
                """,
            arguments: StatementArguments([sessionID, branch] as [any DatabaseValueConvertible] + roots)
        ) ?? false
    }

    /// What workbench `projectID`'s sessions work on (board #987), by
    /// session id: the targets their agents linked (`terminal_session_targets`,
    /// PROJ-14), the worktrees their agents worked in (`terminal_session_worktrees`,
    /// migration 00111) with each one's last sighting (`last_at`, 00174, else
    /// `first_at`) and the run start they are judged against (`agent_turns`'
    /// `since`, as `fetchAgentCwds` reads it). A session
    /// with neither a link nor a worktree is left out. Read-only: Go writes
    /// all three.
    package static func fetchWorkLinks(_ db: Database, projectID: Int64) throws -> [Int64: SessionWorkLinks] {
        var links: [Int64: SessionWorkLinks] = [:]
        let targets = try Row.fetchAll(db, sql: """
            SELECT l.session_id, l.target_id FROM terminal_session_targets l
            JOIN terminal_sessions s ON s.id = l.session_id
            WHERE s.project_id = ? AND s.delete_requested_at IS NULL ORDER BY l.session_id, l.target_id
            """, arguments: [projectID])
        for row in targets {
            links[row["session_id"], default: SessionWorkLinks()].linkedTargetIDs.append(row["target_id"])
        }
        let worktrees = try Row.fetchAll(db, sql: """
            SELECT w.session_id, w.root, COALESCE(w.last_at, w.first_at) AS seen_at,
                   CASE WHEN json_valid(s.agent_turns) AND json_type(s.agent_turns, '$.since') = 'text'
                        THEN json_extract(s.agent_turns, '$.since') END AS run_start
            FROM terminal_session_worktrees w
            JOIN terminal_sessions s ON s.id = w.session_id
            WHERE s.project_id = ? AND s.delete_requested_at IS NULL ORDER BY w.session_id, seen_at, w.root
            """, arguments: [projectID])
        for row in worktrees {
            let id: Int64 = row["session_id"]
            links[id, default: SessionWorkLinks()].worktrees.append(SessionLanes.Record(root: row["root"], seenAt: row["seen_at"]))
            links[id]?.runStart = row["run_start"]
        }
        return links
    }

    package static func fetchForTarget(_ db: Database, targetID: Int64) throws -> [TerminalSession] {
        try TerminalSession.fetchAll(
            db,
            sql: """
                SELECT \(sessionColumns()) FROM terminal_sessions WHERE target_id = ? AND delete_requested_at IS NULL
                ORDER BY last_active_at DESC, id DESC
                """,
            arguments: [targetID]
        )
    }

    /// The stored state of every workbench agent session (`claude` or
    /// `codex`), live or not, plus `liveIDs` (a live standalone agent terminal): the hook state,
    /// finished, the error, the background agent count and its report, the
    /// recorded Chat question and its stamp, the open-ask count, its
    /// questions and reviews (#534) and the oldest open ask, with the
    /// workbench name a notice names, and the stamp of the stored working
    /// directory (NULL without migration 00110; the column probe is
    /// `fetchAgentCwds`', with its `DatabasePool.read` rule). `now` decides
    /// which terminal dialog is old enough to show (`shownRequestID`).
    /// Read-only: Go writes these columns.
    package static func fetchAgentStates(
        _ db: Database, liveIDs: [Int64], now: Date = Date()
    ) throws -> [SessionAgentStateRow] {
        let marks = liveIDs.isEmpty ? "NULL" : databaseQuestionMarks(count: liveIDs.count)
        let cwdAt = try hasAgentCwd(db) ? "s.agent_cwd_at" : "NULL"
        let watchIssue = try hasColumn(db, "agent_watch_issue") ? "s.agent_watch_issue" : "NULL"
        let shells = try hasColumn(db, "agent_background_shells") ? "s.agent_background_shells" : "NULL"
        let startNotice = try hasColumn(db, "start_notice") ? "s.start_notice" : "NULL"
        let openTools = try hasColumn(db, "agent_open_tools") ? "s.agent_open_tools" : "NULL"
        // Migration 00209 brought both the sub-session link and session_messages.
        let multiFolder = try hasColumn(db, "parent_session_id")
        let parent = multiFolder ? "s.parent_session_id" : "NULL"
        let inPrompt = multiFolder ? """
            (SELECT COUNT(*) FROM session_messages m WHERE m.to_session_id = s.id AND m.state = 'delivered'
             AND m.reason = '\(SessionMessage.typedNotSubmitted)' AND m.prompt_cleared_at IS NULL)
            """ : "0"
        // A call's dialog is over once its row is closed (#3700).
        let call = try terminalCallColumn(db)
        let openDialogs = """
            FROM permission_requests WHERE terminal_session_id = s.id
             AND status = 'pending' AND \(call) <> ''
            """
        let shownRequest = shownRequestClause(call: call)
        let shownFrom = SessionAgentStatus.formatStamp(now.addingTimeInterval(-SessionAgentStatus.terminalDialogDelay))
        let open = OwnerAskQueries.notInSpecLoop("a")
        return try SessionAgentStateRow.fetchAll(
            db,
            sql: """
                SELECT s.id, s.project_id, s.kind, s.title, s.agent_state, s.agent_state_at, p.name AS workbench_name,
                       s.finished_at, s.finish_summary, s.agent_failed_at, s.agent_error,
                       s.agent_background, s.agent_background_at, \(shells) AS agent_background_shells,
                       s.chat_question, s.chat_question_at,
                       \(cwdAt) AS agent_cwd_at, \(watchIssue) AS agent_watch_issue,
                       \(parent) AS parent_session_id, \(startNotice) AS start_notice, \(openTools) AS agent_open_tools,
                       \(inPrompt) AS prompt_messages, EXISTS(SELECT 1 \(openDialogs)) AS terminal_dialog,
                       (SELECT id FROM permission_requests WHERE terminal_session_id = s.id \(shownRequest)) AS shown_request_id,
                       (SELECT COUNT(*) FROM owner_asks a WHERE a.session_id = s.id AND a.status = 'open' AND \(open)) AS open_asks,
                       (SELECT MIN(a.id) FROM owner_asks a WHERE a.session_id = s.id AND a.status = 'open' AND \(open))
                           AS oldest_open_ask_id,
                       (SELECT COUNT(*) FROM owner_asks a
                        WHERE a.session_id = s.id AND a.status = 'open' AND \(open) AND a.kind = 'question') AS open_question_asks,
                       (SELECT COUNT(*) FROM owner_asks a
                        WHERE a.session_id = s.id AND a.status = 'open' AND \(open) AND a.kind = 'review') AS open_review_asks,
                       (SELECT COALESCE(MAX(sr.round), 0) FROM spec_reviews sr JOIN owner_asks a2 ON a2.id = sr.ask_id
                        WHERE a2.session_id = s.id AND a2.status = 'open' AND sr.loop = 'author') AS spec_review_round
                FROM terminal_sessions s
                LEFT JOIN projects p ON p.id = s.project_id
                WHERE s.delete_requested_at IS NULL
                  AND ((s.kind IN \(AgentKind.sqlKinds) AND s.project_id IS NOT NULL) OR s.id IN (\(marks)))
                ORDER BY s.id
                """,
            arguments: [shownFrom] + StatementArguments(liveIDs)
        )
    }

    /// The request a session's permission card shows, as the tail of a query
    /// over `permission_requests` that has picked the session: a pending
    /// ordinary prompt first, then the newest terminal dialog created by the
    /// one bound stamp (now less `SessionAgentStatus.terminalDialogDelay`).
    /// The state poll and the card's read share it, so the card is read again
    /// whenever it has another request to show. `call` is
    /// `terminalCallColumn`'s.
    package static func shownRequestClause(call: String) -> String {
        """
        AND status = 'pending' AND (\(call) = '' OR created_at <= ?)
        ORDER BY \(call) <> '', id DESC LIMIT 1
        """
    }

    /// `permission_requests.terminal_call_id` (migration 00268, #3700), or
    /// `''` on a database without it: every request reads as an ordinary one.
    package static func terminalCallColumn(_ db: Database) throws -> String {
        try db.columns(in: "permission_requests").contains { $0.name == "terminal_call_id" } ? "terminal_call_id" : "''"
    }

    /// The recorded main-agent working directory of workbench `projectID`'s
    /// rows that have one (board #565), by session id, with each row's run
    /// start read as Go's `db.TerminalAgentCwd` reads it (`agent_turns`'
    /// `since`, NULL unless the column is JSON). Read-only: Go's hooks write
    /// them. Kept out of `TerminalSession` and its `SELECT *` readers, as Go
    /// keeps them out of `GetTerminalSession`: a database without migration
    /// 00110 yields no cwds rather than failing anything else. The column
    /// probe costs one `PRAGMA table_xinfo` per connection, not per reload:
    /// GRDB caches it per connection. Call it only inside `DatabasePool.read`:
    /// a pool reader drops that cache when the schema version moved, so a
    /// database the daemon migrates while the app runs gets its cwds on the
    /// next read. The writer connection (`write`) or a `DatabaseQueue` does
    /// not notice another process's migration and would keep answering
    /// `[:]` until the app restarts. A workbench shell row comes with its
    /// `folder_path` as its cwd (`isShell`, board #1189): it has no hook, and
    /// the folder it was started in places it (an agent's worktree included).
    package static func fetchAgentCwds(_ db: Database, projectID: Int64) throws -> [Int64: SessionAgentCwd] {
        guard try hasAgentCwd(db) else { return [:] }
        let rows = try SessionAgentCwd.fetchAll(
            db,
            sql: """
                SELECT id, CASE WHEN kind = 'shell' THEN folder_path ELSE agent_cwd END AS agent_cwd,
                       CASE WHEN kind = 'shell' THEN NULL ELSE agent_cwd_at END AS agent_cwd_at,
                       CASE WHEN kind = 'shell' THEN NULL
                            WHEN json_valid(agent_turns) AND json_type(agent_turns, '$.since') = 'text'
                            THEN json_extract(agent_turns, '$.since') END AS run_start,
                       kind = 'shell' AS is_shell
                FROM terminal_sessions
                WHERE project_id = ? AND (agent_cwd IS NOT NULL OR kind = 'shell') AND delete_requested_at IS NULL
                """,
            arguments: [projectID]
        )
        return Dictionary(uniqueKeysWithValues: rows.map { ($0.sessionID, $0) })
    }

    /// Whether the database has migration 00110's cwd columns (GRDB caches
    /// the probe per connection).
    private static func hasAgentCwd(_ db: Database) throws -> Bool {
        try hasColumn(db, "agent_cwd_at")
    }

    /// Whether `terminal_sessions` has `column` (a database the daemon has
    /// not migrated yet may lack it; GRDB caches the probe per connection).
    static func hasColumn(_ db: Database, _ column: String) throws -> Bool {
        try db.columns(in: "terminal_sessions").contains { $0.name == column }
    }

    /// Session `id`'s stored cleanup outcome (board #535, migration 00111):
    /// `cleanup_result` decoded tolerantly (an undecodable one is a record
    /// with a nil result) and `cleanup_at`. Nil when the row is gone, has no
    /// result yet, or the database predates 00111. Read-only: Go writes the
    /// columns. Kept out of `TerminalSession` and its `SELECT *` readers, as
    /// Go keeps them out of `GetTerminalSession`; the column probe and its
    /// `DatabasePool.read` rule are `fetchAgentCwds`'.
    package static func fetchCleanupRecord(_ db: Database, sessionID: Int64) throws -> SessionCleanupRecord? {
        guard try db.columns(in: "terminal_sessions").contains(where: { $0.name == "cleanup_result" }) else {
            return nil
        }
        let row = try Row.fetchOne(
            db,
            sql: "SELECT cleanup_result, cleanup_at FROM terminal_sessions WHERE id = ? AND cleanup_result IS NOT NULL",
            arguments: [sessionID]
        )
        guard let row else { return nil }
        let json: String = row["cleanup_result"]
        var result: SessionCleanupPlan?
        do {
            result = try JSONDecoder().decode(SessionCleanupPlan.self, from: Data(json.utf8))
        } catch {
            NSLog("TerminalSessionQueries: session %lld cleanup_result does not decode: %@",
                  sessionID, String(describing: error))
        }
        return SessionCleanupRecord(result: result, at: row["cleanup_at"] ?? "")
    }

    /// A launch's touch: `last_active_at` now and `launch_gen` bumped
    /// (#2965), returning the new generation. Every launch of an existing
    /// row runs it in the transaction that reads the id it launches (the
    /// Desktop's open and Start fresh; Go's reopen bumps it the same way),
    /// so Start fresh's undo (`restoreConversation`) sees any launch since.
    /// `launch: false` is an open that only focuses a pane the Desktop
    /// already holds live: `last_active_at` alone, the generation kept, so a
    /// pending Start fresh retry still owns the row.
    /// Best-effort, unchecked: a session deleted meanwhile is not active,
    /// which is what it asks for (nil then).
    @discardableResult
    package static func touch(_ db: Database, id: Int64, launch: Bool = true) throws -> Int64? {
        let bump = launch ? ", launch_gen = launch_gen + 1" : ""
        return try Int64.fetchOne(
            db,
            sql: "UPDATE terminal_sessions SET last_active_at = \(now)\(bump) WHERE id = ? RETURNING launch_gen",
            arguments: [id]
        )
    }

    package static func rename(_ db: Database, id: Int64, title: String) throws {
        let trimmed = title.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw TerminalSessionQueryError.emptyTitle }
        try db.execute(
            sql: "UPDATE terminal_sessions SET title = ?, title_source = 'user' WHERE id = ?",
            arguments: [trimmed, id]
        )
        try db.requireUpdated(orThrow: TerminalSessionQueryError.notFound(id))
    }

    /// The per-conversation columns Start fresh clears: the turn order, the
    /// background agent count, the agent turns and the chat question. The
    /// working directory (`agent_cwd`) stays. The background shell count
    /// (migration 00186, board #1712) goes too where the column exists.
    /// `agent_turns` goes whole, its run mark (`since`) included. Of Go's id
    /// writers only `SwitchTerminalAgentSessionID` keeps the run mark through
    /// a conversation switch (the row's run goes on); Start fresh hands the
    /// row a conversation no run has opened yet, so the mark goes until
    /// that conversation's first run sets it (`MarkTerminalAgentRun`).
    /// The plugin's mark (`hook_plugin_at`, migration 00271) goes where the
    /// column exists: no plugin has reported on the new conversation. The undo
    /// puts it back (`restoreConversation`). A first prompt still held
    /// (`held_prompt`, 00271) goes as well: it was the old conversation's, and
    /// the host must not type it into the new one. The caller gives the
    /// owner's lines in it back (`HeldPromptQueries.reopenLines`); an open
    /// "not sent" item stays, as when Go drops or replaces such a prompt: it
    /// holds the owner's only copy of the text.
    private static func conversationResetColumns(_ db: Database) throws -> String {
        let shells = try hasColumn(db, "agent_background_shells") ? "agent_background_shells = NULL, " : ""
        let plugin = try hasColumn(db, "hook_plugin_at") ? "hook_plugin_at = NULL, " : ""
        let held = try hasColumn(db, "held_prompt") ? "held_prompt = NULL, " : ""
        return """
            agent_turn_end = NULL, agent_tool_run = 0,
            agent_background = NULL, agent_background_at = NULL, \(shells)chat_question = NULL, chat_question_at = NULL,
            \(plugin)\(held)agent_turns = NULL
            """
    }

    /// "Start fresh": a new Claude session id under the same named row. The
    /// old conversation's columns go with it (the old transcript path
    /// included), so the row never shows the previous conversation's counts
    /// until the next run mark overwrites them (board #552). Unlike Go's
    /// `SwitchTerminalAgentSessionID`, the run mark goes too (see
    /// `conversationResetColumns`); Start fresh's undo puts it back.
    package static func replaceAgentSessionID(_ db: Database, id: Int64, uuid: String) throws {
        let held = try HeldPromptQueries.held(db, id: id)
        try db.execute(
            sql: """
                UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = NULL,
                \(try conversationResetColumns(db))
                WHERE id = ?
                """,
            arguments: [uuid, id]
        )
        try db.requireUpdated(orThrow: TerminalSessionQueryError.notFound(id))
        try HeldPromptQueries.reopenLines(db, id: id, in: held)
    }

    /// "Start fresh" on the row of an agent that mints its own session id
    /// (`AgentSessionCaps.appSessionID` false): NULLs the
    /// stored session id and transcript path, so the next launch starts a new
    /// session whose first hook reports the new id, and clears the old
    /// conversation's columns, run mark included, as `replaceAgentSessionID`
    /// does. Go's first Codex SessionStart (`SetTerminalAgentSessionID`)
    /// clears the same ones, run mark included, when it stores the id, and
    /// `MarkTerminalAgentRun` then sets the new run's mark. Any other kind is left
    /// untouched (a claude row keeps its id: see `replaceAgentSessionID`).
    /// Codex has no plugin of ours, so no first prompt is ever held here.
    /// Throws `notFound` when the row is gone.
    package static func resetAgentSession(_ db: Database, id: Int64) throws {
        try db.execute(
            sql: """
                UPDATE terminal_sessions SET agent_session_id = NULL, agent_transcript_path = NULL,
                \(try conversationResetColumns(db))
                WHERE id = ? AND kind IN \(AgentKind.sqlOwnSessionIDKinds)
                """,
            arguments: [id]
        )
        if db.changesCount == 0, try fetch(db, id: id) == nil {
            throw TerminalSessionQueryError.notFound(id)
        }
    }

    /// `resetAgentSession` for a relaunch that found nothing to resume: only
    /// while the row still holds the conversation it looked for (`checked`)
    /// and nobody launched the row since (`launch_gen` still `launchGen`, the
    /// one its own `touch` returned; nil matches no row). Go's
    /// `ClearSessionConversation`. False: another launch or its hook owns the
    /// row now, and nothing changed. Throws `notFound` when the row is gone.
    package static func forgetConversation(_ db: Database, id: Int64, checked: String?, launchGen: Int64?) throws -> Bool {
        try db.execute(
            sql: """
                UPDATE terminal_sessions SET agent_session_id = NULL, agent_transcript_path = NULL,
                \(try conversationResetColumns(db))
                WHERE id = ? AND kind IN \(AgentKind.sqlOwnSessionIDKinds) AND agent_session_id IS ? AND launch_gen = ?
                """,
            arguments: [id, checked, launchGen]
        )
        if db.changesCount > 0 { return true }
        if try fetch(db, id: id) == nil { throw TerminalSessionQueryError.notFound(id) }
        return false
    }

    /// The row's raw `agent_turns` (its run mark, among the turn counts);
    /// nil when the row has none, is gone or is marked deleting. Start
    /// fresh reads it before it clears the column, so its undo can put the
    /// mark back.
    package static func agentTurns(_ db: Database, id: Int64) throws -> String? {
        try String.fetchOne(
            db, sql: "SELECT agent_turns FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NULL", arguments: [id]
        )
    }

    /// The row's plugin mark (`hook_plugin_at`), read by Start fresh for its
    /// undo as `agentTurns` is; nil also before migration 00271.
    package static func hookPluginMark(_ db: Database, id: Int64) throws -> String? {
        guard try hasColumn(db, "hook_plugin_at") else { return nil }
        return try String.fetchOne(
            db, sql: "SELECT hook_plugin_at FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NULL", arguments: [id]
        )
    }

    /// The mark the row's latest marked run left before its agent started
    /// (Go's `StartHookPluginRun`; `SessionRunMark` is its reader there); nil
    /// when there is none or the row is gone. Only a new run writes another
    /// value: a hook of a run keeps it or clears it.
    package static func runMark(_ db: Database, id: Int64) throws -> String? {
        try String.fetchOne(db, sql: """
            SELECT CASE WHEN json_valid(agent_turns) THEN CAST(json_extract(agent_turns, '$.since') AS TEXT) END
            FROM terminal_sessions WHERE id = ?
            """, arguments: [id])
    }

    /// Undoes a Start fresh that never launched (#2965): the replaced
    /// conversation id, transcript path and `agent_turns` (the run mark the
    /// agent bus reads as "this conversation ran", so a message to the row
    /// still wakes it) come back, and so does the plugin's mark
    /// (`pluginMark`): the replaced run may still be alive, and without it a
    /// working plugin would read as silent. All only while the row still holds the id
    /// Start fresh wrote (`replaced`; nil for Codex) and has not been
    /// launched since (`launch_gen` still `launchGen`, the generation Start
    /// fresh's `touch` returned, or its retry's `reclaimFreshConversation`).
    /// A run's hook that stored an id meanwhile wins, and so does any launch
    /// since (the Desktop's open, another Start fresh, Go's reopen: each
    /// bumps `launch_gen` in the statement or transaction that reads its
    /// id): the row is left as it is. `heldPrompt`, the unsent first prompt
    /// Start fresh cleared, comes back under the same guard, with the owner's
    /// lines in it (`HeldPromptQueries.putBack`). Returns whether the row was restored.
    @discardableResult
    package static func restoreConversation(
        _ db: Database,
        id: Int64,
        replaced: String?,
        launchGen: Int64,
        sessionID: String?,
        transcriptPath: String?,
        agentTurns: String?,
        pluginMark: String? = nil,
        heldPrompt: String? = nil
    ) throws -> Bool {
        var arguments: StatementArguments = [sessionID, transcriptPath, agentTurns]
        var plugin = ""
        if try hasColumn(db, "hook_plugin_at") {
            plugin = ", hook_plugin_at = ?"
            arguments += [pluginMark]
        }
        try db.execute(
            sql: """
                UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = ?, agent_turns = ?\(plugin)
                WHERE id = ? AND agent_session_id IS ? AND launch_gen = ?
                """,
            arguments: arguments + [id, replaced, launchGen]
        )
        guard db.changesCount > 0 else { return false }
        try HeldPromptQueries.putBack(db, id: id, prompt: heldPrompt)
        return true
    }

    /// Re-establishes Start fresh's conversation before its retry launch
    /// (#2965): the run that won the row resumed the replaced conversation
    /// and its hook may have stored that id (`winner`) back. `fresh` (nil
    /// for Codex) is written, with the old conversation's columns cleared as
    /// `replaceAgentSessionID` clears them, only while the row exists, is
    /// not marked deleting, holds `winner` or `fresh`, and was not launched
    /// since the generation the pending undo holds (`launchGen`, Start
    /// fresh's own). The winner launched before Start fresh (it resumed the
    /// replaced id), so its launch is older; any launch since (a Desktop
    /// open, Go's reopen, Start fresh again) owns the row and refuses the
    /// reclaim, and the undo is dropped. The retry is a launch:
    /// `last_active_at` is touched and `launch_gen` bumped in the same
    /// statement, and the new generation is returned — the token of Start
    /// fresh's pending undo from then on. Nil otherwise: the retry then
    /// launches nothing.
    package static func reclaimFreshConversation(
        _ db: Database, id: Int64, fresh: String?, winner: String?, launchGen: Int64
    ) throws -> Int64? {
        let held = try HeldPromptQueries.held(db, id: id)
        let gen = try Int64.fetchOne(
            db,
            sql: """
                UPDATE terminal_sessions SET agent_session_id = ?, agent_transcript_path = NULL,
                \(try conversationResetColumns(db)),
                last_active_at = \(now), launch_gen = launch_gen + 1
                WHERE id = ? AND delete_requested_at IS NULL AND launch_gen = ?
                AND (agent_session_id IS ? OR agent_session_id IS ?)
                RETURNING launch_gen
                """,
            arguments: [fresh, id, launchGen, winner, fresh]
        )
        if gen != nil { try HeldPromptQueries.reopenLines(db, id: id, in: held) }
        return gen
    }

    /// Moves a new row, inserted in the workbench folder before its first
    /// launch, into the worktree its start made. `created_at` becomes now:
    /// a placed row owns its worktree and branch by record only when both
    /// were born no later than the row (PROJ-18, Go `sessioncleanup`), as
    /// when placement made them before the insert. Throws `notFound` when
    /// the row is gone.
    package static func place(
        _ db: Database, id: Int64, folderPath: String, worktreeBranch: String, worktreeBase: String?
    ) throws -> TerminalSession {
        try db.execute(
            sql: """
                UPDATE terminal_sessions SET folder_path = ?, worktree_branch = ?, worktree_base = ?,
                    created_at = strftime('%Y-%m-%dT%H:%M:%SZ','now')
                WHERE id = ?
                """,
            arguments: [folderPath, worktreeBranch, worktreeBase, id]
        )
        try db.requireUpdated(orThrow: TerminalSessionQueryError.notFound(id))
        guard let row = try fetch(db, id: id) else { throw TerminalSessionQueryError.notFound(id) }
        return row
    }

    /// Deletes row `id`. The owner's lines inside a first prompt it still
    /// held unsent wait again, in the same transaction (Go
    /// `deleteMarkedSession`), as in `delete(id:ifMark:)`.
    package static func delete(_ db: Database, id: Int64) throws {
        try giveBackHeldLines(db, id: id)
        try db.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [id])
    }

    // MARK: Deleting rows (board #1716, PROJ-17)

    /// The rows the owner deleted whose background cleanup has not finished
    /// (`delete_requested_at` set) — of workbench `projectID`, or of every
    /// workbench with nil; oldest delete first. Only the background cleanup
    /// and the finished group's Not fully cleaned rows read them.
    package static func fetchDeleting(_ db: Database, projectID: Int64?) throws -> [TerminalSession] {
        if let projectID {
            return try TerminalSession.fetchAll(db, sql: """
                SELECT \(sessionColumns()) FROM terminal_sessions WHERE project_id = ? AND delete_requested_at IS NOT NULL
                ORDER BY delete_requested_at, id
                """, arguments: [projectID])
        }
        return try TerminalSession.fetchAll(db, sql: """
            SELECT \(sessionColumns()) FROM terminal_sessions WHERE project_id IS NOT NULL AND delete_requested_at IS NOT NULL
            ORDER BY delete_requested_at, id
            """)
    }

    /// Marks rows `ids` deleted when the Undo window ends (or at quit): they
    /// leave every list and wait for their background cleanup. A row already
    /// marked keeps its moment — the Desktop's earlier mark, or the hub's
    /// (a phone close, `session_close`) — and is left out of the result:
    /// whoever marked it owns its cleanup. Returns the ids this call marked.
    @discardableResult
    package static func markDeleteRequested(_ db: Database, ids: [Int64], at: Date) throws -> Set<Int64> {
        let stamp = ISO8601DateFormatter().string(from: at)
        var marked: Set<Int64> = []
        for id in ids {
            try db.execute(
                sql: "UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ? AND delete_requested_at IS NULL",
                arguments: [stamp, id]
            )
            if db.changesCount > 0 { marked.insert(id) }
        }
        return marked
    }

    /// Row `id`'s `delete_requested_at` as stored, nil when unmarked.
    /// `exists` is false when the row is gone. A by-id read: the row is
    /// asked for by its id, deleting or not (PROJ-17).
    package static func deleteRequestMark(_ db: Database, id: Int64) throws -> (exists: Bool, mark: String?) {
        let rows = try Row.fetchAll(
            db, sql: "SELECT delete_requested_at FROM terminal_sessions WHERE id = ?", arguments: [id]
        )
        guard let row = rows.first else { return (false, nil) }
        return (true, row["delete_requested_at"] as String?)
    }

    /// Resume of a Not fully cleaned row: it is an ordinary finished session
    /// again. A row with no delete request is left as it is.
    package static func clearDeleteRequested(_ db: Database, id: Int64) throws {
        try db.execute(
            sql: "UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ? AND delete_requested_at IS NOT NULL",
            arguments: [id]
        )
    }

    /// `clearDeleteRequested` only while the row still carries `mark` (the
    /// value a Resume read): a mark the hub wrote since (a phone close) stays.
    /// True when this call cleared it.
    package static func clearDeleteRequested(_ db: Database, id: Int64, ifMark mark: String) throws -> Bool {
        try db.execute(
            sql: "UPDATE terminal_sessions SET delete_requested_at = NULL WHERE id = ? AND delete_requested_at = ?",
            arguments: [id, mark]
        )
        return db.changesCount > 0
    }

    /// Deletes row `id` only while it still carries `mark`: a re-queued
    /// row's cleanup ends in it, and the hub may have kept or deleted the
    /// row meanwhile. True when this call deleted it.
    package static func delete(_ db: Database, id: Int64, ifMark mark: String) throws -> Bool {
        guard try deleteRequestMark(db, id: id).mark == mark else { return false }
        try giveBackHeldLines(db, id: id)
        try db.execute(
            sql: "DELETE FROM terminal_sessions WHERE id = ? AND delete_requested_at = ?",
            arguments: [id, mark]
        )
        return db.changesCount > 0
    }

    /// Before a delete: the lines name the session until its row goes.
    private static func giveBackHeldLines(_ db: Database, id: Int64) throws {
        guard let held = try HeldPromptQueries.held(db, id: id) else { return }
        let target = try Int64.fetchOne(db, sql: "SELECT target_id FROM terminal_sessions WHERE id = ?", arguments: [id])
        try HeldPromptQueries.reopenLines(db, id: id, in: held, target: target)
    }
}
