import GRDB

/// Swift twin of Go's `messagesSearchPending` (internal/db/fts_rebuild.go) —
/// a deliberate dual path; change both together. Pinned case by case by
/// `internal/db/testdata/messages_search_pending_cases.json`.
public enum MessagesSearchState {
    /// Whether the messages search index (`messages_fts`) is pending a
    /// rebuild or its fill: a `fts_rebuild_pending` row in `db_maintenance`
    /// (any value; no `db_maintenance` table reads as none), or a
    /// `messages_fts_legacy` table not dropped yet. While pending the index
    /// may hold only part of the live messages, so it is no candidate set.
    public static func pending(_ db: Database) throws -> Bool {
        if try db.tableExists("db_maintenance"),
           try Bool.fetchOne(db, sql: "SELECT EXISTS(SELECT 1 FROM db_maintenance WHERE key = 'fts_rebuild_pending')") == true {
            return true
        }
        return try db.tableExists("messages_fts_legacy")
    }
}
