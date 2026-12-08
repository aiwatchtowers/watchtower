import Foundation
import GRDB

/// The phone keeps the last `session_chat` record it received for each session or subagent chat (board #2713,
/// FEED-06), so a later open can show it at once while the hub is asked again.
///
/// Storage: `kept_chats` holds the hub's sealed envelope exactly as `slice_records.payload` held it (ciphertext,
/// never the opened payload), with the plain record name (`session_chat-<session id>[-<agent id>]`), the wire name
/// the envelope is bound to (its AAD, needed to open it again), the envelope's `(epoch, seq)` and when it was kept.
///
/// Writers: `indexPending` copies a row the moment it opens it (the plain name and kind are known only then; the
/// wire name is a keyed hash), in the transaction that marks the row indexed; `apply` only prunes. A deletion of
/// the record leaves the kept row. Both prune to `KeptChats.maxRows` rows / `KeptChats.maxAge` in their own
/// transaction. `dropKeptChat` is the third writer (a row that no longer opens). The table lives in the replica
/// file, so it goes with the hub directory.
public enum KeptChats {
    /// At most this many chats are kept, newest first.
    public static let maxRows = 20
    /// A chat kept longer ago than this is dropped at the next prune.
    public static let maxAge: TimeInterval = 7 * 24 * 60 * 60
    /// The slice kind that is kept.
    static let kind = SliceKind.sessionChat.rawValue
}

/// One kept chat, opened.
public struct KeptChat: Equatable, Sendable {
    public let recordName: String
    /// The opened `session_chat` payload (JSON), as `ReplicaStore.payload(forRecordName:from:)` would return it.
    public let payload: Data
    /// The envelope's replay counter, the key of a decode cache beside the live row's.
    public let epoch: UInt32
    public let seq: Int64
    /// When the phone received it (its own clock): the screen's "as of".
    public let keptAt: Date
}

extension ReplicaStore {
    static let keptChatsTableSQL = """
        CREATE TABLE IF NOT EXISTS kept_chats (
            record_name TEXT PRIMARY KEY,
            wire_name TEXT NOT NULL,
            envelope BLOB NOT NULL,
            epoch INTEGER NOT NULL,
            seq INTEGER NOT NULL,
            kept_at REAL NOT NULL
        )
        """

    /// The kept chats' table: what a ValueObservation of the chat screen tracks beside the live row.
    public static var keptChatsRegion: any DatabaseRegionConvertible { Table("kept_chats") }

    /// The kept copy of `recordName` (a plain name), opened with the store's opener, from an ALREADY-OPEN database
    /// (it runs inside read-only observations, so it never writes). nil when none is kept or the envelope no longer
    /// opens (keys rotated, a newer format: counted as for any row); the caller then calls `dropKeptChat` outside
    /// the observation. A locked keychain throws `KeyStoreError.locked`: locked is not "absent", nothing is dropped.
    public func keptChat(recordName: String, from db: Database) throws -> KeptChat? {
        guard let row = try Row.fetchOne(
            db,
            sql: "SELECT wire_name, envelope, epoch, seq, kept_at FROM kept_chats WHERE record_name = ?",
            arguments: [recordName]
        ) else { return nil }
        let payload: Data
        do {
            payload = try openedPayload(wireName: row["wire_name"], payload: row["envelope"])
        } catch is EnvelopeError {
            return nil
        }
        let epoch: Int64 = row["epoch"]
        return KeptChat(
            recordName: recordName, payload: payload, epoch: UInt32(truncatingIfNeeded: epoch), seq: row["seq"],
            keptAt: Date(timeIntervalSince1970: row["kept_at"])
        )
    }

    /// Deletes the kept copy of `recordName` (one that no longer opens).
    public func dropKeptChat(recordName: String) throws {
        try writer.write { db in
            try db.execute(sql: "DELETE FROM kept_chats WHERE record_name = ?", arguments: [recordName])
        }
    }

    /// Keeps the envelope of a just-indexed row when it is a chat. Called inside `indexPending`'s transaction.
    func keepIfChat(
        kind: String, plainName: String, wireName: String, epoch: Int64, seq: Int64, envelope: Data, in db: Database
    ) throws {
        guard kind == KeptChats.kind else { return }
        try db.execute(
            sql: """
                INSERT INTO kept_chats (record_name, wire_name, envelope, epoch, seq, kept_at)
                VALUES (?, ?, ?, ?, ?, ?)
                ON CONFLICT(record_name) DO UPDATE SET
                    wire_name = excluded.wire_name, envelope = excluded.envelope, epoch = excluded.epoch,
                    seq = excluded.seq, kept_at = excluded.kept_at
                """,
            arguments: [plainName, wireName, envelope, epoch, seq, keptChatsClock().timeIntervalSince1970]
        )
    }

    /// Drops rows older than `KeptChats.maxAge`, then all but the newest `KeptChats.maxRows`.
    func pruneKeptChats(in db: Database) throws {
        let cutoff = keptChatsClock().addingTimeInterval(-KeptChats.maxAge).timeIntervalSince1970
        try db.execute(sql: "DELETE FROM kept_chats WHERE kept_at < ?", arguments: [cutoff])
        try db.execute(
            sql: """
                DELETE FROM kept_chats WHERE record_name NOT IN (
                    SELECT record_name FROM kept_chats ORDER BY kept_at DESC, record_name LIMIT ?
                )
                """,
            arguments: [KeptChats.maxRows]
        )
    }
}
