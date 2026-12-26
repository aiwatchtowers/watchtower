import Foundation
import GRDB

/// What the search reads of a recording besides its list row.
package struct RecordingFields: Equatable, Sendable {
    package let id: Int64
    package let notes: String?
    /// Names of the linked event's guests and organizer, without rooms.
    package let attendees: [String]

    package init(id: Int64, notes: String?, attendees: [String]) {
        self.id = id
        self.notes = notes
        self.attendees = attendees
    }
}

/// Everyone known to be in a recording.
package struct RecordingPeople: Equatable, Sendable {
    package let id: Int64
    package let speakers: Set<String>
    package let attendees: [String]
    /// The speakers, then the event's people, each name once.
    package let names: [String]

    package init(id: Int64, speakers: [String], attendees: [String]) {
        self.id = id
        self.speakers = Set(speakers)
        self.attendees = attendees
        var seen: Set<String> = []
        names = (speakers + attendees).filter { !$0.isEmpty && seen.insert($0).inserted }
    }
}

/// Reads of the search in recordings. The reader is the owner on this Mac, so
/// private recordings are included: nothing here may feed a model (MEETPRIV-02).
package enum RecordingSearchQueries {
    package static func fetchFields(_ db: Database) throws -> [RecordingFields] {
        try Row.fetchAll(
            db,
            sql: """
                SELECT t.id, t.notes_md, e.attendees, e.organizer_email
                FROM meeting_transcripts t
                LEFT JOIN calendar_events e ON e.id = t.event_id
                ORDER BY t.id
                """)
            .map { RecordingFields(id: $0["id"], notes: $0["notes_md"], attendees: attendeeNames($0)) }
    }

    /// Recordings whose transcript has a word that begins with `word`, one of
    /// `RecordingSearch.words`: the index refuses a term it would split in two.
    package static func transcriptMatches(_ db: Database, word: String) throws -> Set<Int64> {
        try Int64.fetchSet(
            db,
            sql: "SELECT rowid FROM transcripts_prefix_fts WHERE transcripts_prefix_fts MATCH ?",
            arguments: ["\"\(word)\"*"])
    }

    /// Parses the segments of every recording, so it is not for a routine refresh.
    /// Segments or guests that cannot be decoded add no names, as in the recording screen.
    package static func fetchPeople(_ db: Database) throws -> [RecordingPeople] {
        // A cursor: all segments at once would be the whole archive in memory.
        let rows = try Row.fetchCursor(
            db,
            sql: """
                SELECT t.id, t.segments_json, e.attendees, e.organizer_email
                FROM meeting_transcripts t
                LEFT JOIN calendar_events e ON e.id = t.event_id
                ORDER BY t.id
                """)
        return try Array(rows.map { row in
            let segments: String? = row["segments_json"]
            let speakers = (segments.flatMap(TranscriptSegments.decode) ?? []).filter { !$0.deleted }.map(\.speaker)
            return RecordingPeople(id: row["id"], speakers: speakers, attendees: attendeeNames(row))
        })
    }

    package static func fetchTranscript(_ db: Database, id: Int64) throws -> String? {
        try String.fetchOne(db, sql: "SELECT transcript_text FROM meeting_transcripts WHERE id = ?", arguments: [id])
    }

    /// The linked event's people, by the name the calendar gives, or the email
    /// when it gives none.
    private static func attendeeNames(_ row: Row) -> [String] {
        guard let json: String = row["attendees"],
              let attendees = try? JSONDecoder().decode([EventAttendee].self, from: Data(json.utf8)) else { return [] }
        return CalendarEvent.attendeesIncludingOrganizer(attendees, organizerEmail: row["organizer_email"] ?? "")
            .map { $0.displayName.isEmpty ? $0.email : $0.displayName }
    }
}
