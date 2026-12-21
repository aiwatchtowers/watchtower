import Foundation
import GRDB
import WatchtowerChatText

package enum ChatArtifactQueries {

    /// The rule of the visible branch, for `active_path` (two arguments: the chat for the path, the chat for the rows): the
    /// messages up from the active leaf; a missing or foreign leaf leaves every message visible.
    private static let activePath = """
        WITH RECURSIVE active_path(id, parent_id) AS (
            SELECT m.id, m.parent_id FROM chat_messages m
            JOIN chat_conversations c ON c.id = m.conversation_id AND c.active_leaf_message_id = m.id AND c.id = ?
            UNION ALL
            SELECT p.id, p.parent_id FROM chat_messages p JOIN active_path a ON p.id = a.parent_id AND p.id < a.id
        )
        """

    private static func isVisible(_ messageID: String) -> String {
        """
        (c.active_leaf_message_id IS NULL
         OR NOT EXISTS (SELECT 1 FROM chat_messages leaf
                        WHERE leaf.id = c.active_leaf_message_id AND leaf.conversation_id = c.id)
         OR \(messageID) IN (SELECT id FROM active_path))
        """
    }

    /// The key's versions on the visible branch, oldest first; the last is the current one. Versions of a regenerated
    /// or edited-away answer are left out; a missing or foreign leaf leaves every message visible. The rule is Go's
    /// `db.CurrentChatArtifact` (shared cases: `internal/db/testdata/current_artifacts_cases.json`).
    package static func versions(_ db: Database, conversationID: Int64, key: String) throws -> [ChatArtifact] {
        try ChatArtifact.fetchAll(db, sql: """
            \(activePath)
            SELECT a.* FROM chat_artifacts a
            JOIN chat_conversations c ON c.id = a.conversation_id
            WHERE a.conversation_id = ? AND a.artifact_key = ? AND \(isVisible("a.message_id"))
            ORDER BY a.version
            """, arguments: [conversationID, conversationID, key])
    }

    /// The chat's artifacts by their current versions, the newest first. A table's text is read here to count its rows:
    /// call this off the main actor.
    package static func currentList(_ db: Database, conversationID: Int64) throws -> [ChatArtifactRow] {
        let lastAnswer = try Int64.fetchOne(db, sql: """
            \(activePath)
            SELECT m.id FROM chat_messages m
            JOIN chat_conversations c ON c.id = m.conversation_id
            WHERE m.conversation_id = ? AND m.role = 'assistant' AND \(isVisible("m.id"))
            ORDER BY m.id DESC LIMIT 1
            """, arguments: [conversationID, conversationID])
        // With MAX the other columns are those of the row that has it.
        let rows = try Row.fetchAll(db, sql: """
            \(activePath)
            SELECT a.id, a.message_id, a.artifact_key, a.kind, a.title, a.edited, a.created_at,
                   CASE a.kind WHEN 'table' THEN a.content END AS table_text, MAX(a.version) AS version
            FROM chat_artifacts a
            JOIN chat_conversations c ON c.id = a.conversation_id
            WHERE a.conversation_id = ? AND \(isVisible("a.message_id"))
            GROUP BY a.artifact_key
            ORDER BY a.created_at DESC, a.id
            """, arguments: [conversationID, conversationID])
        return rows.map { row in
            let (key, title): (String, String) = (row["artifact_key"], row["title"])
            let table: String? = row["table_text"]
            return ChatArtifactRow(
                id: row["id"],
                key: key,
                kind: row["kind"],
                title: title.isEmpty ? key : title,
                version: row["version"],
                createdAt: Date(timeIntervalSince1970: row["created_at"]),
                edited: row["edited"],
                inLastAnswer: row["message_id"] == lastAnswer,
                rowCount: table.map { max(CSVTable.parse($0).count - 1, 0) }
            )
        }
    }

    /// The message the chat stands on; nil where every message is visible, also under a missing or foreign leaf.
    package static func activeLeaf(_ db: Database, conversationID: Int64) throws -> Int64? {
        try Int64.fetchOne(db, sql: """
            SELECT m.id FROM chat_conversations c
            JOIN chat_messages m ON m.id = c.active_leaf_message_id AND m.conversation_id = c.id
            WHERE c.id = ?
            """, arguments: [conversationID])
    }

    /// The chat still stands on the branch `leaf` was the end of: that message is visible.
    package static func isOnBranch(_ db: Database, conversationID: Int64, leaf: Int64) throws -> Bool {
        try Bool.fetchOne(db, sql: """
            \(activePath)
            SELECT \(isVisible("?")) FROM chat_conversations c WHERE c.id = ?
            """, arguments: [conversationID, leaf, conversationID]) ?? false
    }

    /// The key's highest version on any branch, `nil` when it has none: the next one written is the number after it.
    package static func highestVersion(_ db: Database, conversationID: Int64, key: String) throws -> Int? {
        try Int.fetchOne(db, sql: """
            SELECT MAX(version) FROM chat_artifacts WHERE conversation_id = ? AND artifact_key = ?
            """, arguments: [conversationID, key])
    }

    // MARK: - Kept artifacts (chat knowledge)

    /// The kept version of an artifact key, `nil` when it is not kept.
    package static func keptVersion(_ db: Database, conversationID: Int64, artifactKey: String) throws -> Int? {
        try Int.fetchOne(db, sql: """
            SELECT version FROM chat_knowledge_artifacts WHERE conversation_id = ? AND artifact_key = ?
            """, arguments: [conversationID, artifactKey])
    }

    package static func fetch(_ db: Database, id: Int64) throws -> ChatArtifact {
        guard let artifact = try ChatArtifact.fetchOne(db, sql: "SELECT * FROM chat_artifacts WHERE id = ?", arguments: [id]) else {
            throw DatabaseError(message: "chat artifact \(id) missing right after write")
        }
        return artifact
    }

}

/// One artifact of a chat in the panel's list: its current version on the visible branch.
package struct ChatArtifactRow: Identifiable, Equatable, Sendable {
    package let id: Int64
    package let key: String
    package let kind: String
    package let title: String
    package let version: Int
    package let createdAt: Date
    package let edited: Bool
    package let inLastAnswer: Bool
    /// A table's rows without its header; nil for the other kinds.
    package let rowCount: Int?

    package init(
        id: Int64,
        key: String,
        kind: String,
        title: String,
        version: Int,
        createdAt: Date,
        edited: Bool,
        inLastAnswer: Bool,
        rowCount: Int?
    ) {
        self.id = id
        self.key = key
        self.kind = kind
        self.title = title
        self.version = version
        self.createdAt = createdAt
        self.edited = edited
        self.inLastAnswer = inLastAnswer
        self.rowCount = rowCount
    }
}

/// Why an artifact cannot be pinned as knowledge.
package enum ChatArtifactKeepError: Error {
    /// The conversation used the Live Slack connector (LIVE-01).
    case liveSlack
}
