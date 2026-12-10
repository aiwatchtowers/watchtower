import GRDB

/// The stored rows behind a project's Watchman setup, read only: the writers
/// are `watchman settings set`, `watchman limits …` and the chat's actions.
package enum WatchmanProjectSettingsQueries {
    /// nil when the workbench was merged or deleted.
    package static func rows(_ db: Database, workbenchID: Int64) throws -> WatchmanProjectRows? {
        guard let name = try String.fetchOne(db, sql: "SELECT name FROM projects WHERE id = ?", arguments: [workbenchID])
        else { return nil }
        let autoMerge = try String.fetchOne(
            db, sql: "SELECT value FROM watchman_project_settings WHERE workbench_id = ? AND key = 'auto_merge'",
            arguments: [workbenchID])
        let limitRows = try Row.fetchAll(
            db, sql: "SELECT id, kind, pattern, created_at, added_via FROM watchman_extra_limits ORDER BY id")
        let limits = limitRows.map {
            WatchmanProjectLimit(id: $0["id"], kind: $0["kind"], pattern: $0["pattern"],
                                 createdAt: $0["created_at"], addedVia: $0["added_via"])
        }
        return WatchmanProjectRows(
            name: name, autoMerge: autoMerge,
            goal: try WatchmanInstructionQueries.workbenchText(db, workbenchID: workbenchID), limits: limits)
    }
}
