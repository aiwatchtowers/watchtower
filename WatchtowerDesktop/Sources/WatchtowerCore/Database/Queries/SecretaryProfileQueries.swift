import GRDB

/// Free-text brief the secretary pipeline reads before every inbox scan
/// (`workspace.secretary_profile`, TEXT NOT NULL DEFAULT '').
package enum SecretaryProfileQueries {
    /// Empty string if there is no workspace row yet, rather than throwing.
    package static func fetch(_ db: Database) throws -> String {
        try String.fetchOne(db, sql: "SELECT secretary_profile FROM workspace LIMIT 1") ?? ""
    }

    /// Creates the workspace singleton when the table is empty. Nothing else
    /// inserts it on an install newer than multi-account Slack, so without
    /// this a save would update no row and lose the text. Same statement as
    /// Go's `ensureWorkspaceRowSQL` (internal/db/workspace.go): atomic under
    /// the write lock, so a Go writer racing on an empty table leaves one row;
    /// the ideas floors start at the top of their tables, as migrations 00050
    /// and 00154 seeded them (history is never mined, IDEA-01).
    static func ensureWorkspaceRow(_ db: Database) throws {
        try db.execute(sql: """
            INSERT OR IGNORE INTO workspace
                (id, name, ideas_digest_floor, ideas_stream_digest_floor, ideas_transcript_floor, ideas_chat_floor)
            SELECT '', '',
                (SELECT COALESCE(MAX(id), 0) FROM digest_topics),
                (SELECT COALESCE(MAX(id), 0) FROM stream_digests),
                (SELECT COALESCE(MAX(id), 0) FROM meeting_transcripts),
                (SELECT COALESCE(MAX(id), 0) FROM chat_messages)
            WHERE NOT EXISTS (SELECT 1 FROM workspace)
            """)
    }

    package static func save(_ db: Database, text: String) throws {
        try ensureWorkspaceRow(db)
        try db.execute(sql: "UPDATE workspace SET secretary_profile = ?", arguments: [text])
    }

    /// Empty strings when no workspace row exists yet.
    package static func fetchStyle(_ db: Database) throws -> (text: String, updatedAt: String) {
        let row = try Row.fetchOne(db, sql: "SELECT style_profile, style_profile_updated_at FROM workspace LIMIT 1")
        return (row?["style_profile"] ?? "", row?["style_profile_updated_at"] ?? "")
    }

    /// Creates the workspace row first, like save(_:text:).
    package static func saveStyle(_ db: Database, text: String) throws {
        try ensureWorkspaceRow(db)
        try db.execute(
            sql: "UPDATE workspace SET style_profile = ?, style_profile_updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')",
            arguments: [text]
        )
    }
}
