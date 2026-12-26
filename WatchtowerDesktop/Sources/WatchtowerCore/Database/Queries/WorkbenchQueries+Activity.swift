import ChatWire
import Foundation
import GRDB

extension WorkbenchQueries {
    /// Whether something may hold `target`: it is blocked, or open with a step of its agent (the owner turned the Blocked
    /// column off). Go's `TargetHeldSQL` decides; this only saves asking it.
    package static func mayBeBlocked(_ db: Database, target: Int64) throws -> Bool {
        try Bool.fetchOne(db, sql: """
            SELECT status = 'blocked' OR (blocked_who != '' AND status NOT IN ('done', 'dismissed')) FROM targets WHERE id = ?
            """, arguments: [target]) ?? false
    }

    /// What the notification policy compares between polls (spec §6.5).
    /// `questions` = agent root comments on targets with id > the watermark;
    /// `openAsks` = the workbench's `owner_asks` still `open`;
    /// `needsOwner` = the tasks the daemon stamped as the owner's to unblock;
    /// `ownerTouched` = the done targets the owner's own write closed, read
    /// from the history actor (`WorkbenchOwnerNoticePolicy`).
    package static func activitySnapshot(
        _ db: Database,
        project: Workbench,
        afterAgentCommentID: Int64
    ) throws -> WorkbenchNotificationPolicy.Snapshot {
        let last = try Int64.fetchOne(db, sql: """
            SELECT COALESCE(MAX(id), 0) FROM project_comments
            WHERE project_id = ? AND author = 'agent' AND parent_id IS NULL AND target_id IS NOT NULL
            """, arguments: [project.id]) ?? 0
        let questionRows = try Row.fetchAll(db, sql: """
            SELECT c.id, c.target_id, c.body, t.text AS target_title
            FROM project_comments c JOIN targets t ON t.id = c.target_id
            WHERE c.project_id = ? AND c.author = 'agent' AND c.parent_id IS NULL AND c.id > ?
            ORDER BY c.id
            """, arguments: [project.id, afterAgentCommentID])
        let questions = questionRows.map { row in
            WorkbenchNotificationPolicy.Question(
                id: row["id"], targetID: row["target_id"], targetTitle: row["target_title"], body: row["body"]
            )
        }
        var targets: [Int64: WorkbenchNotificationPolicy.TargetState] = [:]
        var needsOwner: [Int64: WorkbenchNotificationPolicy.OwnerNeed] = [:]
        // An old block has no `blocked_at`. A command stopped on it since is news all the same; its guard_key came with
        // the stamps, so a stop with one is never from before them. By its branch it is the only blocked task's there: of
        // several blocked before it, it holds none (Go's `ownersOf`).
        for row in try Row.fetchAll(db, sql: """
            SELECT t.id, t.text, t.status, t.needs_owner_at, t.needs_owner_text,
                t.needs_owner_at IS NOT NULL AND t.blocked_at IS NULL AND NOT EXISTS (
                    SELECT 1 FROM watchman_items i
                    WHERE i.workbench_id = t.project_id AND i.kind = 'guard' AND i.outcome = 'parked' AND i.guard_key != ''
                      AND i.owner_done_at IS NULL AND i.pass_used_at IS NULL
                      AND datetime(i.created_at) <= datetime(t.needs_owner_at)
                      AND (i.target_id = t.id OR i.guard_branch != '' AND i.guard_branch = t.branch AND NOT EXISTS (
                          SELECT 1 FROM targets o WHERE o.project_id = t.project_id AND o.id != t.id AND o.branch = t.branch
                            AND (o.status = 'blocked' OR o.blocked_who != '' AND o.status NOT IN ('done', 'dismissed'))))
                ) AS is_old
            FROM targets t WHERE t.project_id = ?
            """, arguments: [project.id]) {
            targets[row["id"]] = .init(title: row["text"], status: row["status"])
            if let since: String = row["needs_owner_at"] {
                needsOwner[row["id"]] = .init(since: since, question: row["needs_owner_text"], isOld: row["is_old"])
            }
        }
        // Read raw, not as `OwnerAsk`: one undecodable payload must not
        // stop the workbench's notices.
        var asks: [Int64: WorkbenchNotificationPolicy.OpenAsk] = [:]
        for row in try Row.fetchAll(db, sql: """
            SELECT id, title, session_id, kind FROM owner_asks WHERE project_id = ? AND status = 'open'
              AND \(OwnerAskQueries.notInSpecLoop("owner_asks"))
            """, arguments: [project.id]) {
            // An unknown kind reads as nil: the notice says "Agent asks".
            let kind = (row["kind"] as String?).flatMap(OwnerAskKind.init(rawValue:))
            asks[row["id"]] = .init(title: row["title"], sessionID: row["session_id"], kind: kind)
        }
        // Proposals the workbench session filed (`context_type='project'`, Go
        // `tools.WorkbenchContextType`) — only an External, propose-only tool
        // (a Slack send) stays pending there; the policy reads the new ones.
        let projectKey = String(project.id)
        let lastAction = try Int64.fetchOne(db, sql: """
            SELECT COALESCE(MAX(id), 0) FROM agent_actions WHERE context_type = 'project' AND context_id = ?
            """, arguments: [projectKey]) ?? 0
        let pendingRows = try AgentAction.fetchAll(db, sql: """
            SELECT * FROM agent_actions WHERE context_type = 'project' AND context_id = ? AND status = 'pending'
            ORDER BY id
            """, arguments: [projectKey])
        let pending = pendingRows.map { action in
            WorkbenchNotificationPolicy.PendingAction(
                id: action.id, tool: action.tool,
                summary: SlackSendProposal(action: action).map { "\($0.recipientLine) — \($0.text)" } ?? action.reason
            )
        }
        return WorkbenchNotificationPolicy.Snapshot(
            projectID: project.id, projectName: project.name, lastAgentCommentID: last,
            questions: questions, targets: targets,
            ownerTouched: WorkbenchOwnerNoticePolicy.ownerWritten(
                newestActors: try newestStatusActors(db, projectID: project.id)
            ),
            openAsks: asks,
            lastActionID: lastAction, pendingActions: pending, needsOwner: needsOwner
        )
    }

    /// For each workbench target that is `done` now (the only change the
    /// policy announces), the actor of its newest `target_status_history`
    /// row (by id), for `WorkbenchOwnerNoticePolicy`. A `system` row the
    /// rollup (PROJ-05) wrote in the same statement as a child's change takes
    /// that change's actor: the triggers write the child's row first and the
    /// parents' right after it, so the nearest earlier non-`system` row with
    /// the same `changed_at` in the same workbench is its cause. A target
    /// with no row is absent. Relies on `targets_status_history_au` writing
    /// the child's row before the rollup trigger's (trigger creation order,
    /// migration 00143); the rollup tests in WorkbenchOwnerNoticePolicyTests
    /// pin it. One pass over this workbench's own history (the running `MAX`
    /// is the nearest earlier non-`system` row): the poll runs every 30 s, and
    /// a lookup per target read the whole history, or another workbench's,
    /// again for each one.
    package static func newestStatusActors(_ db: Database, projectID: Int64) throws -> [Int64: String] {
        var actors: [Int64: String] = [:]
        for row in try Row.fetchAll(db, sql: """
            WITH history AS (
                SELECT h.id, h.target_id, h.actor, h.changed_at, t.status,
                       MAX(CASE WHEN h.actor != 'system' THEN h.id END) OVER (ORDER BY h.id) AS cause_id
                FROM targets t
                JOIN target_status_history h ON h.target_id = t.id
                WHERE t.project_id = ?
            ), newest AS (
                SELECT target_id, actor, changed_at, cause_id, MAX(id)
                FROM history WHERE status = 'done' GROUP BY target_id
            )
            SELECT n.target_id AS id,
                   CASE WHEN n.actor = 'system' AND o.changed_at = n.changed_at THEN o.actor
                        ELSE n.actor END AS actor
            FROM newest n
            LEFT JOIN target_status_history o ON o.id = n.cause_id
            """, arguments: [projectID]) {
            actors[row["id"]] = row["actor"]
        }
        return actors
    }
}
