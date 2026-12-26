import Foundation
import GRDB
import WatchtowerChatText
import WatchtowerCore

/// `ChatArtifactWriting` for the tests: the engine's artifact writes (`chatengine/artifacts.go`) done on the test
/// database directly — a keep in a Live Slack conversation refused as the engine refuses it (`forbidden`). Records
/// every call.
@MainActor
package final class DatabaseArtifactWriter: ChatArtifactWriting {
    private let db: any DatabaseWriter
    package private(set) var calls: [String] = []
    /// Runs before a write reaches the database, and after it landed but before the caller hears of it.
    package var beforeWrite: (@MainActor () async throws -> Void)?
    package var afterWrite: (@MainActor () async throws -> Void)?

    package init(db: any DatabaseWriter) {
        self.db = db
    }

    package func keep(conversationID: Int64, key: String, version: Int) async throws {
        calls.append("keep \(key) v\(version)")
        do {
            try await db.write { try ChatArtifactQueries.keep($0, conversationID: conversationID, artifactKey: key, version: version) }
        } catch ChatArtifactKeepError.liveSlack {
            throw ChatArtifactWriteRefused(code: "forbidden", message: "the conversation used Live Slack")
        }
    }

    package func unkeep(conversationID: Int64, key: String) async throws {
        calls.append("unkeep \(key)")
        try await db.write { try ChatArtifactQueries.unkeep($0, conversationID: conversationID, artifactKey: key) }
    }

    package func edit(conversationID: Int64, key: String, version: Int, content: String) async throws -> Int {
        calls.append("edit \(key) v\(version)")
        try await beforeWrite?()
        let stored = try await db.write { db -> Int in
            guard let base = try ChatArtifact.fetchOne(db, sql: """
                SELECT * FROM chat_artifacts WHERE conversation_id = ? AND artifact_key = ? AND version = ?
                """, arguments: [conversationID, key, version]) else {
                throw ChatArtifactWriteRefused(code: "not_found", message: "")
            }
            // As `editMessageTx`: on the base's message while it is on the visible branch, else on the message of the
            // version the owner sees now.
            let visible = try ChatArtifactQueries.versions(db, conversationID: conversationID, key: key)
            // As `editArtifactTx`: the base's own text is a new version unless the base is the latest one shown.
            if content == base.content, visible.last?.id == base.id { return base.version }
            let message = visible.contains { $0.id == base.id } ? base.messageID : visible.last?.messageID ?? base.messageID
            var draft = base.asDraft
            draft.content = content
            return try ChatArtifactQueries.saveVersion(db, conversationID: conversationID, messageID: message,
                                                       draft: draft, edited: true).version
        }
        try await afterWrite?()
        return stored
    }

    package func addComment(
        conversationID: Int64, key: String, version: Int, anchor: CommentAnchor, body: String
    ) async throws -> Int64 {
        calls.append("comment_add \(key) v\(version)")
        return try await db.write {
            try ArtifactCommentQueries.add($0, conversationID: conversationID, key: key, version: version,
                                           anchor: anchor, body: body)
        }
    }

    package func deleteComment(conversationID: Int64, id: Int64) async throws {
        calls.append("comment_delete \(id)")
        try await beforeWrite?()
        _ = try await db.write { try ArtifactCommentQueries.deleteUnsent($0, id: id) }
    }

    package func resolveComment(conversationID: Int64, id: Int64) async throws {
        calls.append("comment_resolve \(id)")
        _ = try await db.write { try ArtifactCommentQueries.resolve($0, id: id) }
    }
}
