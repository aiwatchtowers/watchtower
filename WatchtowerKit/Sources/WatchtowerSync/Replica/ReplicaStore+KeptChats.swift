import Foundation
import GRDB

/// The phone keeps the last `session_chat` record it received for each session or subagent chat (board #2713,
/// FEED-06), so a later open can show it at once while the hub is asked again.
///
/// Storage: `kept_chats` holds the hub's sealed envelope exactly as `slice_records.payload` held it (ciphertext,
/// never the opened payload), with the plain record name (`session_chat-<session id>[-<agent id>]`), the wire name
/// the envelope is bound to (its AAD, needed to open it again), the envelope's `(epoch, seq)` and when it was kept.
///
/// Stamps: `kept_at` is the record's `modified_at` (the hub's write time, capped at the phone's clock), not the
/// index time. A copy replaces a kept row only when its `(epoch, seq)` is newer.
///
/// Writers: `indexPending` copies a row the moment it opens it (the plain name and kind are known only then; the
/// wire name is a keyed hash), in the transaction that marks the row indexed. A record deleted (by a delete or by a
/// route-change sweep) while still unindexed is first stashed, sealed, in `kept_candidates` (at most
/// `KeptChats.maxCandidates`); the next `indexPending` opens the candidates and keeps those that are chats. A
/// deletion of the record leaves the kept row. `apply` and `indexPending` prune to `KeptChats.maxRows` rows /
/// `KeptChats.maxAge` in their own transaction (an `indexPending` with nothing to open prunes only when a row is
/// due, so an offline phone still sheds expired copies). `dropKeptChat` drops a row that no longer opens;
/// `dropAllKeptChats` empties both tables when the hub is frozen (the Mac removed this phone). The tables live in
/// the replica file, so they go with the hub directory; a replica format change drops them with the slice rows.
public enum KeptChats {
    /// At most this many chats are kept, newest first.
    public static let maxRows = 20
    /// A chat kept longer ago than this is dropped at the next prune.
    public static let maxAge: TimeInterval = 7 * 24 * 60 * 60
    /// At most this many deleted-before-indexed envelopes wait for an index pass; the oldest go first.
    static let maxCandidates = 100
    /// How many times `dropAllKeptChats` tries a TRUNCATE checkpoint that a reader blocks, back to back.
    static let checkpointAttempts = 3
    /// Then how many deferred tries follow, 1 s, 2 s, 4 s … apart (`keptCheckpointSleep`).
    static let deferredCheckpointTries = 6
    /// The `replica_meta` key of the latch `dropAllKeptChats` sets: this replica keeps no chat any more.
    static let stoppedKey = "kept_chats_stopped"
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
    /// When the hub wrote it (capped at the phone's clock): the screen's "as of".
    public let keptAt: Date
}

/// A kept row's replay counter, read without opening it.
public struct KeptChatStamp: Hashable, Sendable {
    public let epoch: UInt32
    public let seq: Int64

    public init(epoch: UInt32, seq: Int64) {
        self.epoch = epoch
        self.seq = seq
    }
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

    /// The stamp of the kept copy `keptChat(recordName:from:)` would open, without opening it (no key lookup, no
    /// signature check, no decryption); nil for none or a row past `KeptChats.maxAge`. A reader keys its decode cache
    /// with it and opens the envelope only on a miss. From an ALREADY-OPEN database.
    public func keptChatStamp(recordName: String, from db: Database) throws -> KeptChatStamp? {
        let cutoff = keptChatsClock().addingTimeInterval(-KeptChats.maxAge).timeIntervalSince1970
        guard let row = try Row.fetchOne(
            db,
            sql: "SELECT epoch, seq FROM kept_chats WHERE record_name = ? AND kept_at >= ?",
            arguments: [recordName, cutoff]
        ) else { return nil }
        return KeptChatStamp(epoch: UInt32(truncatingIfNeeded: row["epoch"] as Int64), seq: row["seq"])
    }

    /// How long a kept copy stamped `keptAt` has left inside `KeptChats.maxAge` by the store's clock (0 or less:
    /// expired, as its read would say).
    public func keptChatRemaining(keptAt: Date) -> TimeInterval {
        keptAt.addingTimeInterval(KeptChats.maxAge).timeIntervalSince(keptChatsClock())
    }

    /// Whether a kept copy stamped `keptAt` is past `KeptChats.maxAge` by the store's clock (what its read would say).
    public func keptChatIsExpired(keptAt: Date) -> Bool {
        keptAt < keptChatsClock().addingTimeInterval(-KeptChats.maxAge)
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

    /// Stops keeping chats for good and deletes every kept chat and waiting candidate, in one transaction, then
    /// checkpoints the WAL (TRUNCATE) so no envelope stays in it: the hub was frozen (the Mac removed this phone or
    /// revoked its keybox), and FEED-06's copy leaves with the hub's data. The latch (`replica_meta`) is read inside
    /// every write that keeps or stashes a chat, so a fetch still in flight keeps nothing after it.
    ///
    /// A checkpoint that a reader blocks (the pragma's `busy` column, not an error) is tried `checkpointAttempts`
    /// times, then again later in the background (`deferredCheckpointTries`, spaced by `keptCheckpointSleep`); the
    /// rows are deleted either way (their cells zeroed, `secure_delete`). Returns whether the WAL was truncated now.
    @discardableResult
    public func dropAllKeptChats() throws -> Bool {
        try writer.write { db in
            try db.execute(
                sql: "INSERT OR REPLACE INTO replica_meta (key, value) VALUES (?, '1')", arguments: [KeptChats.stoppedKey])
            try db.execute(sql: "DELETE FROM kept_chats; DELETE FROM kept_candidates")
        }
        if try truncateWAL() { return true }
        logger.notice("kept chats dropped; the WAL checkpoint is busy (a reader), it is tried again later")
        let task = Task.detached { [self] () -> Bool in
            for step in 0..<KeptChats.deferredCheckpointTries {
                await keptCheckpointSleep(.seconds(1 << step))
                if Task.isCancelled { return false }
                if (try? truncateWAL()) == true { return true }
            }
            logger.error("kept chats dropped; the WAL checkpoint stayed busy, the next checkpoint empties it")
            return false
        }
        deferredWALTruncation.withLock {
            $0?.cancel()
            $0 = task
        }
        return false
    }

    /// One round of TRUNCATE checkpoints, back to back; whether one went through.
    private func truncateWAL() throws -> Bool {
        for _ in 0..<KeptChats.checkpointAttempts {
            let busy = try writer.writeWithoutTransaction { db in
                try Int.fetchOne(db, sql: "PRAGMA wal_checkpoint(TRUNCATE)") ?? 0
            }
            if busy == 0 { return true }
        }
        return false
    }

    /// The latch `dropAllKeptChats` set: read inside the write that would keep or stash a chat.
    static func keptChatsStopped(in db: Database) throws -> Bool {
        try String.fetchOne(db, sql: "SELECT value FROM replica_meta WHERE key = ?", arguments: [KeptChats.stoppedKey]) != nil
    }

    /// Stashes the envelope of a record deleted before it was ever indexed: its name and kind are unknown until it
    /// opens, so the next `indexPending` opens it and keeps it when it is a chat. Only a row whose kind is unknown
    /// (never opened) or a chat's (a new version not yet indexed) is stashed, so other kinds never take a chat's
    /// place under the cap. Ciphertext only; `modified_at` is capped at `now` so a hub clock ahead cannot outlive
    /// the age limit.
    static func stashIfUnindexed(wireName: String, now: Double, in db: Database) throws {
        guard try !keptChatsStopped(in: db) else { return }
        guard let row = try Row.fetchOne(
            db,
            sql: """
                SELECT epoch, seq, payload, modified_at FROM slice_records
                WHERE record_name = ? AND needs_index = 1 AND (kind IS NULL OR kind = ?)
                """,
            arguments: [wireName, KeptChats.kind]
        ) else { return }
        let modified: Double = row["modified_at"]
        try db.execute(
            sql: """
                INSERT OR REPLACE INTO kept_candidates (wire_name, epoch, seq, envelope, modified_at)
                VALUES (?, ?, ?, ?, ?)
                """,
            arguments: [wireName, row["epoch"] as Int64, row["seq"] as Int64, row["payload"] as Data, min(modified, now)]
        )
        try db.execute(
            sql: """
                DELETE FROM kept_candidates WHERE wire_name NOT IN (
                    SELECT wire_name FROM kept_candidates ORDER BY modified_at DESC, wire_name LIMIT ?
                )
                """,
            arguments: [KeptChats.maxCandidates]
        )
    }

    /// The candidates an index pass looks at (bounded by the stash cap).
    func readCandidates() throws -> [Row] {
        try writer.read { db in
            try Row.fetchAll(
                db,
                sql: "SELECT wire_name, epoch, seq, envelope, modified_at FROM kept_candidates ORDER BY modified_at DESC LIMIT ?",
                arguments: [KeptChats.maxCandidates]
            )
        }
    }

    /// Promotes opened candidates. A candidate replaced since it was read (another stamp) is left for the next
    /// pass, never kept or deleted.
    func promoteCandidates(_ opened: [(row: Row, frame: InnerFrame)], in db: Database) throws {
        for (row, frame) in opened {
            try db.execute(
                sql: "DELETE FROM kept_candidates WHERE wire_name = ? AND epoch = ? AND seq = ?",
                arguments: [row["wire_name"] as String, row["epoch"] as Int64, row["seq"] as Int64]
            )
            guard db.changesCount > 0 else { continue }
            try keepIfChat(
                kind: frame.kind, plainName: frame.id, wireName: row["wire_name"], epoch: row["epoch"], seq: row["seq"],
                envelope: row["envelope"], modifiedAt: row["modified_at"], in: db)
        }
    }

    /// Keeps the envelope of a just-opened row when it is a chat, stamped with when the hub wrote it (capped at the
    /// clock), unless a newer `(epoch, seq)` is kept already. `seq` is a u64's bit pattern, compared unsigned as
    /// `data_seen` compares it. Called inside `indexPending`'s transaction.
    func keepIfChat(
        kind: String,
        plainName: String,
        wireName: String,
        epoch: Int64,
        seq: Int64,
        envelope: Data,
        modifiedAt: Double,
        in db: Database
    ) throws {
        guard kind == KeptChats.kind, try !Self.keptChatsStopped(in: db) else { return }
        if let kept = try Row.fetchOne(db, sql: "SELECT epoch, seq FROM kept_chats WHERE record_name = ?", arguments: [plainName]) {
            let keptVersion = (UInt32(truncatingIfNeeded: kept["epoch"] as Int64), UInt64(bitPattern: kept["seq"] as Int64))
            let newVersion = (UInt32(truncatingIfNeeded: epoch), UInt64(bitPattern: seq))
            guard keptVersion < newVersion else { return }
        }
        try db.execute(
            sql: """
                INSERT OR REPLACE INTO kept_chats (record_name, wire_name, envelope, epoch, seq, kept_at)
                VALUES (?, ?, ?, ?, ?, ?)
                """,
            arguments: [plainName, wireName, envelope, epoch, seq, min(modifiedAt, keptChatsClock().timeIntervalSince1970)]
        )
    }

    /// Whether `pruneKeptChats` has anything to delete (a read, for a pass that would otherwise not write).
    func keptChatsNeedPrune() throws -> Bool {
        let cutoff = keptChatsClock().addingTimeInterval(-KeptChats.maxAge).timeIntervalSince1970
        return try writer.read { db in
            try Bool.fetchOne(
                db,
                sql: """
                    SELECT EXISTS (SELECT 1 FROM kept_chats WHERE kept_at < ?)
                        OR EXISTS (SELECT 1 FROM kept_candidates WHERE modified_at < ?)
                        OR (SELECT COUNT(*) FROM kept_chats) > ?
                    """,
                arguments: [cutoff, cutoff, KeptChats.maxRows]
            ) ?? false
        }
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
