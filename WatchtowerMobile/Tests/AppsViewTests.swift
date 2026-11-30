import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Apps tab's model (three tabs spec §3). Fixed `now` and a fixed-zone calendar; no wall clock.
final class AppsViewTests: XCTestCase {
    private var calendar: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .gmt
        return calendar
    }

    private let locale = Locale(identifier: "en_GB")
    private let now = Date(timeIntervalSince1970: 1_800_000_000) // 2027-01-15 08:00 UTC
    private let iso: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return formatter
    }()

    private func event(_ title: String, at start: Date, minutes: Double = 30) -> CalendarEvent {
        CalendarEvent(
            id: title, startTime: iso.string(from: start), endTime: iso.string(from: start.addingTimeInterval(minutes * 60)),
            isAllDay: false, isRecurring: false, eventStatus: .confirmed, organizerEmail: "", htmlLink: "",
            conferenceURL: "", title: title, location: "", description: "", attendees: [], prepBullets: [], linkedTargets: []
        )
    }

    private func transcript(_ id: Int, created: Date) -> MeetingTranscript {
        MeetingTranscript(
            id: id, eventID: "e", title: "Recap", durationSec: 60, createdAt: iso.string(from: created),
            updatedAt: iso.string(from: created), speakers: [], summary: "", keyDecisions: [], actionItems: [], openQuestions: []
        )
    }

    private func model(
        events: [CalendarEvent] = [], transcripts: [MeetingTranscript] = [], linked: Int = 2
    ) -> AppsModel {
        AppsModel(
            events: events, transcripts: transcripts,
            seen: RecordingsSeen(baseline: now.addingTimeInterval(-3_600), opened: []),
            linkedCount: linked, now: now, calendar: calendar, locale: locale
        )
    }

    func testTilesInOrder() {
        let tiles = model().tiles
        XCTAssertEqual(tiles.map(\.route), [.calendar, .recordings, .macs, .settings])
        XCTAssertEqual(tiles.map(\.title), ["Calendar", "Recordings", "Towers", "Settings"])
        XCTAssertEqual(tiles.map(\.systemImage), ["calendar", "waveform", "laptopcomputer", "gearshape"])
    }

    func testCalendarSubtitleNamesTheNextEvent() {
        let weekly = event("Weekly sync", at: now.addingTimeInterval(6.5 * 3_600))
        XCTAssertEqual(model(events: [weekly]).tiles[0].subtitle, "Next: Weekly sync, 14:30")
        XCTAssertEqual(model().tiles[0].subtitle, "No more events today")
        let tomorrow = event("Tomorrow", at: now.addingTimeInterval(30 * 3_600))
        XCTAssertEqual(model(events: [tomorrow]).tiles[0].subtitle, "No more events today")
    }

    func testRecordingsBadge() {
        let fresh = transcript(1, created: now.addingTimeInterval(-60))
        let tile = model(transcripts: [fresh]).tiles[1]
        XCTAssertEqual(tile.badge, "1 new")
        XCTAssertEqual(tile.subtitle, "Recaps and voice notes")
        XCTAssertNil(model().tiles[1].badge)
    }

    func testTowersSubtitle() {
        XCTAssertEqual(model(linked: 2).tiles[2].subtitle, "2 linked")
        XCTAssertEqual(model(linked: 1).tiles[2].subtitle, "1 linked")
    }

    func testSettingsSubtitle() {
        XCTAssertEqual(model().tiles[3].subtitle, "Relay, diagnostics")
    }

    func testNextMeetingCardWithRecord() throws {
        let soon = event("Weekly sync", at: now.addingTimeInterval(8 * 60))
        let apps = model(events: [soon])
        let card = try XCTUnwrap(apps.meeting)
        XCTAssertEqual(card, NextMeetingCardModel(events: [soon], now: now, calendar: calendar))
        XCTAssertTrue(card.showsRecord)
        XCTAssertEqual(apps.meetingRange, "08:08 – 08:38")
        XCTAssertNil(model().meeting)
    }
}
