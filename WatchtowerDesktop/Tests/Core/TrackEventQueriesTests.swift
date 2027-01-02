import XCTest
import GRDB
@testable import WatchtowerCore

final class TrackEventQueriesTests: XCTestCase {

    /// Builds an in-memory DB with the track_events + inbox_items tables. The
    /// track_id FK is left unenforced (no REFERENCES clause) so events can be
    /// inserted without seeding a parent tracks row.
    private func makeDB() throws -> DatabaseQueue {
        let dbQueue = try DatabaseQueue()
        try dbQueue.write { db in
            try db.execute(sql: """
                CREATE TABLE track_events (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    track_id INTEGER NOT NULL,
                    summary TEXT NOT NULL DEFAULT '',
                    detail TEXT NOT NULL DEFAULT '',
                    source_type TEXT NOT NULL DEFAULT '',
                    source_id TEXT NOT NULL DEFAULT '',
                    source_refs TEXT NOT NULL DEFAULT '[]',
                    decision TEXT NOT NULL DEFAULT '',
                    proposed_action TEXT NOT NULL DEFAULT '',
                    action_status TEXT NOT NULL DEFAULT 'none',
                    read_at TEXT,
                    created_at TEXT NOT NULL DEFAULT '',
                    source_permalink TEXT NOT NULL DEFAULT ''
                );
                CREATE TABLE inbox_items (
                    id INTEGER PRIMARY KEY AUTOINCREMENT,
                    permalink TEXT NOT NULL DEFAULT ''
                );
                """)
        }
        return dbQueue
    }

    func testEventsDecodeAndReadAndAction() throws {
        let dbQueue = try makeDB()
        try dbQueue.write { db in
            try db.execute(sql: """
                INSERT INTO track_events
                  (track_id, summary, source_type, source_refs, decision, proposed_action, action_status)
                VALUES (9, 'decided X', 'digest', '["https://x"]',
                        '{"text":"go plan B","by":"@ann","importance":"high"}',
                        '{"type":"update_status","reason":"decided","status":"in_progress"}', 'pending')
                """)
            let events = try TrackEventQueries.fetchEvents(db, trackId: 9)
            XCTAssertEqual(events.count, 1)
            let e = events[0]
            XCTAssertTrue(e.isUnread)
            XCTAssertEqual(e.decodedRefs, ["https://x"])
            XCTAssertEqual(e.decodedDecisionText, "go plan B")
            XCTAssertEqual(e.decodedAction?.type, .updateStatus)
            XCTAssertEqual(e.decodedAction?.status, "in_progress")

            XCTAssertEqual(try TrackEventQueries.unreadCount(db, trackId: 9), 1)
            try db.execute(sql: "UPDATE track_events SET read_at = '2026-11-16T09:00:00Z', action_status = 'applied' WHERE id = ?",
                           arguments: [e.id])
            let after = try TrackEventQueries.fetchEvents(db, trackId: 9)
            XCTAssertFalse(after[0].isUnread)
            XCTAssertEqual(after[0].actionStatus, "applied")
            XCTAssertEqual(try TrackEventQueries.unreadCount(db, trackId: 9), 0)
        }
    }

    func testSourcePermalinkResolvesInbox() throws {
        let dbQueue = try makeDB()
        try dbQueue.write { db in
            try db.execute(sql: "INSERT INTO inbox_items (id, permalink) VALUES (3, 'https://slack/x')")
            XCTAssertEqual(try TrackEventQueries.sourcePermalink(db, eventID: 1, sourceType: "inbox", sourceId: "3"),
                           "https://slack/x")
            XCTAssertNil(try TrackEventQueries.sourcePermalink(db, eventID: 1, sourceType: "digest", sourceId: "1"))
        }
    }

    /// The Inbox was cleared: the event's item is gone and its link is the
    /// one kept on the event. While the item is there, its link wins.
    func testOldTrackEventKeepsItsSlackLink() throws {
        let dbQueue = try makeDB()
        try dbQueue.write { db in
            try db.execute(sql: """
                INSERT INTO track_events (id, track_id, source_type, source_id, source_permalink) VALUES
                    (1, 9, 'inbox', '3', 'https://example.com/archives/C01/p3'), (2, 9, 'inbox', '4', '')
                """)
            func link(_ event: Int, _ item: String) throws -> String? {
                try TrackEventQueries.sourcePermalink(db, eventID: event, sourceType: "inbox", sourceId: item)
            }
            XCTAssertEqual(try link(1, "3"), "https://example.com/archives/C01/p3")
            XCTAssertNil(try link(2, "4"), "no item and no kept link")

            try db.execute(sql: "INSERT INTO inbox_items (id, permalink) VALUES (3, 'https://example.com/live')")
            XCTAssertEqual(try link(1, "3"), "https://example.com/live")
            try db.execute(sql: "UPDATE inbox_items SET permalink = '' WHERE id = 3")
            XCTAssertEqual(try link(1, "3"), "https://example.com/archives/C01/p3", "an item without a link")
        }
    }

    func testCountsByTrackGroupsPerTrackAndOmitsEmptyOnes() throws {
        let dbQueue = try makeDB()
        try dbQueue.write { db in
            for (track, n) in [(1, 3), (2, 1)] {
                for i in 0..<n {
                    try db.execute(sql: "INSERT INTO track_events (track_id, summary) VALUES (?, ?)",
                                   arguments: [track, "e\(i)"])
                }
            }
            let counts = try TrackEventQueries.countsByTrack(db)
            XCTAssertEqual(counts, [1: 3, 2: 1])
            XCTAssertNil(counts[3], "a track with no events is absent")
        }
    }
}
