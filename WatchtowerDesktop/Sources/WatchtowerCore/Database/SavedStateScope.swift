import Foundation
import GRDB

/// The scope of what `UserDefaults` remembers about one database's rows by their ids: its path and when it was created.
/// The path alone is not enough: Start fresh puts a new database at the same path, and its ids begin at 1 again.
package enum SavedStateScope {
    /// Read once per open, before anything uses it, so it stays the same while the database is open. Nil when the
    /// creation time cannot be read: nothing is then remembered or read back. Never the bare path, which could be
    /// another database's, and no made-up scope, whose keys would pile up with every open.
    package static func read(_ reader: some DatabaseReader, path: String) -> String? {
        do {
            if let stamp = try reader.read(creationStamp) { return "\(path)@\(stamp)" }
            NSLog("SavedStateScope: the database has no creation time; nothing is remembered about its rows")
        } catch {
            NSLog("SavedStateScope: could not read the database's creation time: %@", error.localizedDescription)
        }
        return nil
    }

    /// When goose made its table, the first thing it does in a new file: UTC, whole seconds. Compaction and encryption
    /// keep the row (Go's `TestCreationStampSurvivesReopenCompactionAndEncryption`), and no host sends it to another.
    private static func creationStamp(_ db: Database) throws -> String? {
        let stamp = try String.fetchOne(db, sql: "SELECT CAST(tstamp AS TEXT) FROM goose_db_version ORDER BY id LIMIT 1")
        return stamp?.isEmpty == false ? stamp : nil
    }
}
