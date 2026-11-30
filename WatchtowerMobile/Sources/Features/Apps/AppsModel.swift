import Foundation
import WatchtowerKit
import WatchtowerSync

/// One tile of the Apps grid: the screen it opens, its two lines, and an optional accent badge.
struct AppsTile: Equatable {
    let route: AppsRoute
    let title: String
    let subtitle: String
    let systemImage: String
    let badge: String?
}

/// What the Apps tab shows (three tabs spec §3): the next meeting, the same model the Inbox's meeting row shows, and
/// the four tiles in a fixed order.
struct AppsModel: Equatable {
    let meeting: NextMeetingCardModel?
    /// "14:30 – 15:00" for `meeting`.
    let meetingRange: String?
    let tiles: [AppsTile]

    init(
        events: [CalendarEvent],
        transcripts: [MeetingTranscript],
        seen: RecordingsSeen,
        linkedCount: Int,
        now: Date,
        calendar: Calendar,
        locale: Locale = .current
    ) {
        meeting = NextMeetingCardModel(events: events, now: now, calendar: calendar)
        let formatter = DateFormatter()
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        formatter.locale = locale
        formatter.setLocalizedDateFormatFromTemplate("jmm")
        meetingRange = meeting.map {
            "\(formatter.string(from: $0.meetingEvent.start)) – \(formatter.string(from: $0.meetingEvent.end))"
        }

        let next = NextMeetingCardModel.pick(events, now: now).flatMap { event in
            calendar.isDate(event.startDate, inSameDayAs: now) ? event : nil
        }
        let calendarSubtitle = next.map { "Next: \($0.title), \(formatter.string(from: $0.startDate))" } ?? "No more events today"
        let newCount = RecordingsListModel.newCount(transcripts: transcripts, seen: seen)
        tiles = [
            AppsTile(route: .calendar, title: "Calendar", subtitle: calendarSubtitle, systemImage: "calendar", badge: nil),
            AppsTile(
                route: .recordings, title: "Recordings", subtitle: "Recaps and voice notes", systemImage: "waveform",
                badge: newCount > 0 ? "\(newCount) new" : nil
            ),
            AppsTile(route: .macs, title: "Towers", subtitle: "\(linkedCount) linked", systemImage: "laptopcomputer", badge: nil),
            AppsTile(route: .settings, title: "Settings", subtitle: "Relay, diagnostics", systemImage: "gearshape", badge: nil)
        ]
    }
}
