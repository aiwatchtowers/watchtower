import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

/// Always-on hub Task 30 (owner ask #2469 (a)): targets are keyed by
/// (host, origin_id), so a target the Desktop creates while the always-on
/// host holds the writer lease is an ordinary local insert — this Mac's own
/// row (`host` '', `origin_id` NULL) that the primary's journal ships without
/// the lease (Go `TestAOHDesktopTargetWhileAOHHoldsShipsOnce`). There is no
/// owner action and no pending state for it. The holder's targets, applied
/// here under the holder's host, keep their own local ids, so a new local
/// target never takes one of theirs.
final class AOHDesktopTargetInsertStaysLocalTests: XCTestCase {

    func testCreate_IsThisMacsOwnRowNextToTheHoldersTargets() throws {
        let queue = try TestDatabase.create()
        let newID = try queue.write { db -> Int in
            // The holder's card as the journal applied it: its own id on
            // the holder was 1, here it has a local id of its own.
            try db.execute(sql: """
                INSERT INTO targets (text, period_start, period_end, host, origin_id)
                VALUES ('holder card', '2026-12-01', '2026-12-31', 'aoh-host', 1)
                """)
            return try TargetQueries.create(db, text: "desktop card",
                                            periodStart: "2026-12-01", periodEnd: "2026-12-31")
        }

        let row = try queue.read { db in
            try Row.fetchOne(db, sql: "SELECT host, origin_id, project_id FROM targets WHERE id = ?",
                             arguments: [newID])
        }
        XCTAssertEqual(row?["host"] as String?, "", "the Desktop's target is this Mac's own row")
        XCTAssertNil(row?["origin_id"] as Int64?, "a local row carries no origin id")
        XCTAssertNil(row?["project_id"] as Int64?, "personal, so its Where lets it ship")
        let count = try queue.read { db in try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM targets") }
        XCTAssertEqual(count, 2, "both cards stay, neither replaces the other")
    }

    /// A table name as SQL may spell it: bare, quoted or schema-qualified.
    static let targetsTable = #"(?:\w+\.)?(?:\\?["`\[])?targets(?:\\?["`\]])?"#
    /// A column of the key, bare or quoted.
    static let keyColumn = #"(?:\\?["`\[])?(?:host|origin_id)(?:\\?["`\]])?"#

    /// A Desktop write of `targets.host` or `targets.origin_id`: any
    /// `REPLACE`/`INSERT OR REPLACE` into targets (a replace resets both on
    /// a holder's row, whatever columns it names); an `INSERT` naming one in
    /// its column list, one with no column list (`INSERT INTO targets SELECT
    /// …`) or its upsert (`DO UPDATE SET`) naming one; an `UPDATE` (aliased,
    /// quoted or not) whose `SET` names one before a `WHERE` (also in a
    /// `(a, b) = (…)` tuple); a GRDB `Column("host").set(` on `targets`.
    /// Known limits: a `WHERE` nested in a `SET` subquery ends the scan of
    /// that `SET`, and a key column read inside a `SET` expression
    /// (`COALESCE(host, …)`) is flagged; neither form exists in the Desktop.
    static let keyWrite = try? NSRegularExpression(
        pattern: #"\b(?:INSERT\s+OR\s+REPLACE|REPLACE)\s+INTO\s+"# + targetsTable + #"\b"#
            + #"|\bINSERT(?:\s+OR\s+\w+)?\s+INTO\s+"# + targetsTable
            + #"\s*(?:\([^)]*\b"# + keyColumn + #"\s*[,)]|\bSELECT\b|\bVALUES\b|\bDEFAULT\b"#
            + #"|[^;]*?\bDO\s+UPDATE\s+SET\b(?:(?!\bWHERE\b)[^;])*?\b"# + keyColumn + #"\s*[=,)])"#
            + #"|\bUPDATE\s+(?:OR\s+\w+\s+)?"# + targetsTable + #"(?:\s+(?:AS\s+)?["`\[]?\w+["`\]]?)??\s+SET\b"#
            + #"(?:(?!\bWHERE\b)[^;])*?\b(?:\w+\.)?"# + keyColumn + #"\s*[=,)]"#
            + #"|\bTable\(\s*"targets"\s*\)[^;]*?\bColumn\(\s*"(?:host|origin_id)"\s*\)\s*\.set\("#,
        options: [.caseInsensitive])

    /// The matcher catches every form it names and leaves the Desktop's own
    /// statements alone; without this a broken pattern would pass the scan.
    func testTheMatcherCatchesEveryForm() throws {
        let pattern = try XCTUnwrap(Self.keyWrite)
        let caught = [
            "INSERT INTO targets (text, host) VALUES (?, ?)",
            "insert or ignore into targets(\n text,\n origin_id)",
            "REPLACE INTO targets (id, host) VALUES (?, ?)",
            #"INSERT INTO "targets" (text, "host") VALUES (?, ?)"#,
            "INSERT INTO main.targets (text, origin_id) VALUES (?, ?)",
            "INSERT INTO targets SELECT * FROM other",
            "INSERT INTO targets VALUES (1, 'x')",
            "UPDATE targets SET text = ?, host = ? WHERE id = ?",
            #"UPDATE main."targets" SET "origin_id" = ? WHERE id = ?"#,
            "UPDATE targets AS t SET t.host = ? WHERE t.id = ?",
            #"UPDATE targets AS "t" SET host = ? WHERE id = ?"#,
            "INSERT OR REPLACE INTO targets (id, text) VALUES (?, ?)",
            "REPLACE INTO targets (id, text) VALUES (?, ?)",
            "UPDATE targets SET (text, host, origin_id) = (?, ?, ?) WHERE id = ?",
            "INSERT INTO targets (text) VALUES (?) ON CONFLICT DO UPDATE SET host = excluded.host",
            #"Table("targets").filter(id: 1).updateAll(db, [Column("host").set(to: "x")])"#
        ]
        let left = [
            "INSERT INTO targets (text, intent, level, custom_label, period_start, period_end) VALUES (?, ?, ?, ?, ?, ?)",
            "UPDATE targets SET text = ? WHERE host = ?",
            "UPDATE targets SET progress = ? WHERE id = ?",
            "SELECT host, origin_id FROM targets",
            "INSERT INTO target_links (source_target_id, external_ref) VALUES (?, ?)",
            #"Table("targets").filter(Column("host") == "").fetchAll(db)"#,
            #"Table("email_accounts").filter(id: 1).updateAll(db, [Column("host").set(to: "x")])"#,
            "INSERT OR IGNORE INTO targets (text) VALUES (?)",
            "INSERT INTO inbox_items (text) VALUES (?) ON CONFLICT DO UPDATE SET host = excluded.host"
        ]
        for text in caught {
            XCTAssertNotNil(pattern.firstMatch(in: text, range: NSRange(text.startIndex..., in: text)), text)
        }
        for text in left {
            XCTAssertNil(pattern.firstMatch(in: text, range: NSRange(text.startIndex..., in: text)), text)
        }
    }

    /// No Desktop source writes `host` or `origin_id` on targets: only the
    /// Go journal's apply sets them. A Swift write there would make a local
    /// row look like the holder's (or the reverse) and break the key.
    func testNoDesktopSourceWritesTheHostOriginColumns() throws {
        let pattern = try XCTUnwrap(Self.keyWrite)
        let sources = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources")
        var offenders: [String] = []
        var scanned = 0
        let files = FileManager.default.enumerator(at: sources, includingPropertiesForKeys: nil)
        while let url = files?.nextObject() as? URL {
            guard url.pathExtension == "swift" else { continue }
            scanned += 1
            let text = try String(contentsOf: url, encoding: .utf8)
            if pattern.firstMatch(in: text, range: NSRange(text.startIndex..., in: text)) != nil {
                offenders.append(url.lastPathComponent)
            }
        }
        XCTAssertGreaterThan(scanned, 100, "the scan found the Desktop sources")
        XCTAssertEqual(offenders, [], "Desktop writes targets.host or targets.origin_id")
    }
}
