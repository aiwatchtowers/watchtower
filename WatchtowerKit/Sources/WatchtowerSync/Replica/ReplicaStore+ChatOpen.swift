import Foundation
import GRDB

/// The phone's last chat open numbers not yet sent to the Mac (board #3119): kept in `replica_meta` so an app process
/// that dies before its next `session_chat_request` leaves them to the next process. Numbers and enums only, never
/// chat text; the caller owns the encoding. An unlink drops the replica and them with it.
extension ReplicaStore {
    static let lastChatOpenKey = "last_chat_open"

    /// The stored numbers, nil when none wait.
    public func lastChatOpen() throws -> String? {
        try writer.read { db in
            try String.fetchOne(db, sql: "SELECT value FROM replica_meta WHERE key = ?", arguments: [Self.lastChatOpenKey])
        }
    }

    /// Forgets the stored numbers inside `db`'s transaction, only while they still read `raw`: a newer copy stored
    /// since is kept. The phone runs it alongside the insert of the request that carries `raw`'s numbers
    /// (`ActionOutbox.enqueue(alongside:)`), so a process that dies after that commit cannot send them twice.
    public static func forgetLastChatOpen(_ db: Database, ifStill raw: String) throws {
        try db.execute(
            sql: "DELETE FROM replica_meta WHERE key = ? AND value = ?", arguments: [lastChatOpenKey, raw])
    }

    /// Stores `value`, or forgets the stored numbers for nil.
    public func setLastChatOpen(_ value: String?) throws {
        try writer.write { db in
            if let value {
                try db.execute(
                    sql: """
                        INSERT INTO replica_meta (key, value) VALUES (?, ?)
                        ON CONFLICT(key) DO UPDATE SET value = excluded.value
                        """,
                    arguments: [Self.lastChatOpenKey, value]
                )
            } else {
                try db.execute(sql: "DELETE FROM replica_meta WHERE key = ?", arguments: [Self.lastChatOpenKey])
            }
        }
    }
}
