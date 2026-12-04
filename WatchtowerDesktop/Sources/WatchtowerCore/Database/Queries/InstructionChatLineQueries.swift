import Foundation
import GRDB

/// `instruction_chat_lines`: the lines the owner told the chat to remember.
/// The chat reads the rows its messages produced to show "Remembered" under
/// them; writes are the CLI's (`instructions remember|forget`).
package enum InstructionChatLineQueries {
    /// The line stored for each of the given messages, keyed by message id.
    /// Several rows for one message cannot happen (one message, one command);
    /// the newest wins if it ever does. Messages without a row are absent.
    package static func forMessages(_ db: Database, ids: [Int64]) throws -> [Int64: OwnerInstructionChatLine] {
        guard !ids.isEmpty else { return [:] }
        let marks = databaseQuestionMarks(count: ids.count)
        let rows = try Row.fetchAll(
            db,
            sql: """
                SELECT id, line, conversation_id, message_id, added_at
                FROM instruction_chat_lines
                WHERE message_id IN (\(marks))
                ORDER BY id
                """,
            arguments: StatementArguments(ids)
        )
        var result: [Int64: OwnerInstructionChatLine] = [:]
        for row in rows {
            guard let messageID: Int64 = row["message_id"] else { continue }
            result[messageID] = OwnerInstructionChatLine(
                id: row["id"], line: row["line"], conversationID: row["conversation_id"],
                messageID: messageID, addedAt: row["added_at"]
            )
        }
        return result
    }

    /// What the composed Tune turn recorded for each of the given owner
    /// messages' `remember:` (`instruction_chat_outcomes`, written by the
    /// `ai query --compose` child before its `started`), keyed by message
    /// id. Messages without a row are absent: the caller falls back to the
    /// ledger line (`forMessages`), which covers a crash between the two
    /// writes.
    package static func outcomes(_ db: Database, ids: [Int64]) throws -> [Int64: InstructionChatOutcome] {
        guard !ids.isEmpty else { return [:] }
        let rows = try Row.fetchAll(
            db,
            sql: """
                SELECT message_id, outcome, line_id FROM instruction_chat_outcomes
                WHERE message_id IN (\(databaseQuestionMarks(count: ids.count)))
                """,
            arguments: StatementArguments(ids)
        )
        var result: [Int64: InstructionChatOutcome] = [:]
        for row in rows {
            let messageID: Int64 = row["message_id"]
            result[messageID] = InstructionChatOutcome(outcome: row["outcome"], lineID: row["line_id"])
        }
        return result
    }
}

/// One `instruction_chat_outcomes` row: what a `remember:` came to
/// (`added`, `already_present`, `too_long`, `empty`, `not_owner_text`,
/// `failed`) and, for `added`, the line it wrote.
package struct InstructionChatOutcome: Equatable, Sendable {
    package let outcome: String
    package let lineID: Int64?

    package init(outcome: String, lineID: Int64?) {
        self.outcome = outcome
        self.lineID = lineID
    }
}
