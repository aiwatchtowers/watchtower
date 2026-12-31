import Foundation
import GRDB

/// Read/update access to a custom track's scan-produced timeline
/// (`track_events`). Ported from the removed `ObserverQueries` event methods,
/// re-keyed from `entity_type/entity_id` to `track_id`.
package enum TrackEventQueries {

    package static func fetchEvents(_ db: Database, trackId: Int, limit: Int = 100) throws -> [TrackEvent] {
        try TrackEvent.fetchAll(db, sql: """
            SELECT * FROM track_events WHERE track_id = ?
            ORDER BY created_at DESC, id DESC LIMIT ?
            """, arguments: [trackId, limit])
    }

    /// Event count per track (tracks with no events are absent).
    package static func countsByTrack(_ db: Database) throws -> [Int: Int] {
        let rows = try Row.fetchAll(db, sql: "SELECT track_id, COUNT(*) AS n FROM track_events GROUP BY track_id")
        return Dictionary(uniqueKeysWithValues: rows.map { (($0["track_id"] as Int), ($0["n"] as Int)) })
    }

    package static func unreadCount(_ db: Database, trackId: Int) throws -> Int {
        try Int.fetchOne(db, sql: """
            SELECT COUNT(*) FROM track_events
            WHERE track_id = ? AND (read_at IS NULL OR read_at = '')
            """, arguments: [trackId]) ?? 0
    }

    package static func exists(_ db: Database, id: Int) throws -> Bool {
        try Bool.fetchOne(db, sql: "SELECT EXISTS(SELECT 1 FROM track_events WHERE id = ?)", arguments: [id]) ?? false
    }

    /// Best-effort external link to an event's underlying source. An
    /// Inbox-sourced event resolves to its item's permalink, else to the copy
    /// the event keeps (`source_permalink`, written when the Inbox was cleared
    /// and its items deleted). Other source types have no single external URL
    /// (the event's own `source_refs` cover those).
    package static func sourcePermalink(
        _ db: Database, eventID: Int, sourceType: String, sourceId: String
    ) throws -> String? {
        guard sourceType == "inbox" else { return nil }
        let link = try Int(sourceId).flatMap { id in
            try String.fetchOne(db, sql: "SELECT permalink FROM inbox_items WHERE id = ?", arguments: [id])
        }
        if let link, !link.isEmpty { return link }
        let kept = try String.fetchOne(db, sql: "SELECT source_permalink FROM track_events WHERE id = ?", arguments: [eventID])
        guard let kept, !kept.isEmpty else { return nil }
        return kept
    }

    /// Merged timeline across all of a target's watches (custom tracks linked to
    /// it), newest-first. Reactive to inserts and to watch deletion (FK cascade).
    package static func fetchForTarget(_ db: Database, targetID: Int, limit: Int = 200) throws -> [TrackEvent] {
        try TrackEvent.fetchAll(db, sql: """
            SELECT e.* FROM track_events e
            JOIN tracks t ON t.id = e.track_id
            WHERE t.linked_target_id = ?
            ORDER BY e.created_at DESC, e.id DESC
            LIMIT ?
            """, arguments: [targetID, limit])
    }
}
