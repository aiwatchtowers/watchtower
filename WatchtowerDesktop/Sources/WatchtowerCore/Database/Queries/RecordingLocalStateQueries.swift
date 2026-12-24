import Foundation
import GRDB

/// Reads the `meeting.recap` and `meeting.chapters` rows of `ai_local_state`.
/// Go is the only writer (internal/db/meeting_local_state.go).
package enum RecordingLocalStateQueries {
    /// The state per recording; one without a row, or a private one
    /// (MEETPRIV-01), is left out.
    package static func fetch(_ db: Database, transcriptIDs: [Int64]) throws -> [Int64: RecordingLocalState] {
        guard !transcriptIDs.isEmpty else { return [:] }
        let rows = try Row.fetchAll(db, sql: """
            SELECT t.id, s.kind, s.tag, s.attempts FROM meeting_transcripts t
            JOIN ai_local_state s ON s.item = CAST(t.id AS TEXT)
            WHERE t.private = 0 AND t.id IN (\(databaseQuestionMarks(count: transcriptIDs.count)))
              AND s.kind IN ('waiting', 'skipped') AND s.tag IN ('meeting.recap', 'meeting.chapters')
            """, arguments: StatementArguments(transcriptIDs))
        var states: [Int64: RecordingLocalState] = [:]
        for row in rows {
            let id: Int64 = row["id"]
            let reason = reason(kind: row["kind"], attempts: row["attempts"])
            if row["tag"] == "meeting.recap" {
                states[id, default: RecordingLocalState()].recap = reason
            } else {
                states[id, default: RecordingLocalState()].chapters = reason
            }
        }
        return states
    }

    /// One recording's state now, for the end of a failed run. A failed read
    /// is logged and says nothing.
    package static func current(_ db: DatabasePool?, transcriptID: Int64) async -> RecordingLocalState? {
        do {
            return try await db?.read { try fetch($0, transcriptIDs: [transcriptID]) }[transcriptID]
        } catch {
            NSLog("RecordingLocalStateQueries: reading recording %lld failed: %@", transcriptID, String(describing: error))
            return nil
        }
    }

    /// The attempts of a skipped row say why: Go's `db.TranscriptTooLong` (0),
    /// `TranscriptFailed` (1) and `TranscriptNoAnswer` (3).
    private static func reason(kind: String, attempts: Int) -> RecordingLocalState.Reason {
        if kind == "waiting" { return .waiting }
        switch attempts {
        case 0: return .tooLong
        case 3: return .noAnswer
        default: return .unusableAnswer
        }
    }
}
