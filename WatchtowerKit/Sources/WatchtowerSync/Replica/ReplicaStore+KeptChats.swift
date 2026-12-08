import Foundation
import GRDB

/// The phone keeps the last `session_chat` record it received for each session or subagent chat (board #2713,
/// FEED-06), so a later open can show it at once while the hub is asked again.
///
/// Storage: `kept_chats` holds the hub's sealed envelope exactly as `slice_records.payload` held it (ciphertext,
/// never the opened payload), with the plain record name (`session_chat-<session id>[-<agent id>]`), the wire name
/// the envelope is bound to (its AAD, needed to open it again), the envelope's `(epoch, seq)` and when it was kept.
///
/// Stamps: `kept_at` is the record's `modified_at` (the hub's write time), not the index time.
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
    /// Deleted-before-indexed envelopes waiting for `indexPending` to open them (see `stashDeletedUnindexed`).
    static let keptCandidatesTableSQL = """
        CREATE TABLE IF NOT EXISTS kept_candidates (
            wire_name TEXT PRIMARY KEY,
            epoch INTEGER NOT NULL,
            seq INTEGER NOT NULL,
            envelope BLOB NOT NULL,
            modified_at REAL NOT NULL
        )
        """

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

    /// What a read of one kept chat found.
    public enum KeptChatRead: Equatable, Sendable {
        case kept(KeptChat)
        /// A row exists (inside the age limit) but no longer opens (keys rotated, a newer format). Its stamp is what
        /// `dropKeptChat` needs, so a row replaced in between is never dropped.
        case unopenable(epoch: UInt32, seq: Int64)
        case none
    }

    /// The kept copy of `recordName` (a plain name), opened with the store's opener, from an ALREADY-OPEN database
    /// (it runs inside read-only observations, so it never writes). A row older than `KeptChats.maxAge` reads as
    /// none (prune runs only on writes). An envelope that no longer opens, or whose keys are gone, reads
    /// `.unopenable`; the caller then calls `dropKeptChat` outside the observation. A locked keychain throws
    /// `KeyStoreError.locked`: locked is not "gone", nothing is dropped.
    public func keptChat(recordName: String, from db: Database) throws -> KeptChatRead {
        let cutoff = keptChatsClock().addingTimeInterval(-KeptChats.maxAge).timeIntervalSince1970
        guard let row = try Row.fetchOne(
            db,
            sql: """
                SELECT wire_name, envelope, epoch, seq, kept_at FROM kept_chats
                WHERE record_name = ? AND kept_at >= ?
                """,
            arguments: [recordName, cutoff]
        ) else { return .none }
        let epoch = UInt32(truncatingIfNeeded: row["epoch"] as Int64)
        let seq: Int64 = row["seq"]
        let payload: Data
        do {
            payload = try openedPayload(wireName: row["wire_name"], payload: row["envelope"])
        } catch is EnvelopeError {
            return .unopenable(epoch: epoch, seq: seq)
        } catch SecureTransportError.keysUnavailable {
            return .unopenable(epoch: epoch, seq: seq)
        }
        return .kept(KeptChat(
            recordName: recordName, payload: payload, epoch: epoch, seq: seq,
            keptAt: Date(timeIntervalSince1970: row["kept_at"])
        ))
    }

    /// Deletes the kept copy of `recordName` that read `.unopenable(epoch:seq:)`; a row replaced since (another
    /// stamp) stays.
    public func dropKeptChat(recordName: String, epoch: UInt32, seq: Int64) throws {
        try writer.write { db in
            try db.execute(
                sql: "DELETE FROM kept_chats WHERE record_name = ? AND epoch = ? AND seq = ?",
                arguments: [recordName, Int64(epoch), seq]
            )
        }
    }

    /// Stashes the envelope of a chat record deleted before it was ever indexed: its name and kind are unknown
    /// until it opens, so the next `indexPending` opens it and keeps it when it is a chat. Ciphertext only.
    static func stashIfUnindexed(wireName: String, in db: Database) throws {
        guard let row = try Row.fetchOne(
            db,
            sql: "SELECT epoch, seq, payload, modified_at FROM slice_records WHERE record_name = ? AND needs_index = 1",
            arguments: [wireName]
        ) else { return }
        try stashDeletedUnindexed(
            wireName: wireName, epoch: row["epoch"], seq: row["seq"], envelope: row["payload"],
            modifiedAt: row["modified_at"], in: db)
    }

    private static func stashDeletedUnindexed(
        wireName: String, epoch: Int64, seq: Int64, envelope: Data, modifiedAt: Double, in db: Database
    ) throws {
        try db.execute(
            sql: """
                INSERT OR REPLACE INTO kept_candidates (wire_name, epoch, seq, envelope, modified_at)
                VALUES (?, ?, ?, ?, ?)
                """,
            arguments: [wireName, epoch, seq, envelope, modifiedAt]
        )
    }

    /// Keeps the envelope of a just-opened row when it is a chat, stamped with when the hub wrote it (capped at the clock). Called inside `indexPending`'s transaction.
    func keepIfChat(
        kind: String, plainName: String, wireName: String, epoch: Int64, seq: Int64, envelope: Data, modifiedAt: Double, in db: Database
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
            arguments: [plainName, wireName, envelope, epoch, seq, min(modifiedAt, keptChatsClock().timeIntervalSince1970)]
        )
    }

    /// Drops rows older than `KeptChats.maxAge`, then all but the newest `KeptChats.maxRows`.
    func pruneKeptChats(in db: Database) throws {
        let cutoff = keptChatsClock().addingTimeInterval(-KeptChats.maxAge).timeIntervalSince1970
        try db.execute(sql: "DELETE FROM kept_chats WHERE kept_at < ?", arguments: [cutoff])
        try db.execute(sql: "DELETE FROM kept_candidates WHERE modified_at < ?", arguments: [cutoff])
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
