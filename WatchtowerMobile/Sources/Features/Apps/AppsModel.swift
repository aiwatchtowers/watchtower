import Foundation
import WatchtowerKit
import WatchtowerSync

/// One tile of the Apps grid: the screen it opens, its two lines (the second in its own tone), and an optional accent
/// badge.
struct AppsTile: Equatable {
    let route: AppsRoute
    let title: String
    let subtitle: String
    let systemImage: String
    let badge: String?
    let tone: PhoneTone
    /// The subtitle's colour: secondary, or the usage numbers' tone (orange near a limit, red at one).
    var subtitleTone: PhoneTone = .secondary
}

/// What the Apps tab shows (three tabs spec §3): the next meeting, the same model the Inbox's meeting row shows, and
/// the five tiles in a fixed order.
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
        locale: Locale = .current,
        usage: UsageSnapshot? = nil,
        usageContext: UsageContext? = nil
    ) {
        // Only a meeting that overlaps today (spec §3); the Inbox row keeps its own, unfiltered pick.
        let today = calendar.dateInterval(of: .day, for: now)
        let todays = events.filter { event in
            today.map { event.startDate < $0.end && event.endDate > $0.start } ?? true
        }
        meeting = NextMeetingCardModel(events: todays, now: now, calendar: calendar)
        let formatter = DateFormatter()
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        formatter.locale = locale
        formatter.setLocalizedDateFormatFromTemplate("jmm")
        meetingRange = meeting.map {
            "\(formatter.string(from: $0.meetingEvent.start)) – \(formatter.string(from: $0.meetingEvent.end))"
        }

        // The earliest event that starts later today: not the running one, not one that began yesterday.
        let next = events
            .filter { !$0.isAllDay && $0.startDate > now && calendar.isDate($0.startDate, inSameDayAs: now) }
            .min { $0.startDate != $1.startDate ? $0.startDate < $1.startDate : $0.id < $1.id }
        let calendarSubtitle = next.map { "Next: \($0.title), \(formatter.string(from: $0.startDate))" } ?? "No more events today"
        let newCount = RecordingsListModel.newCount(transcripts: transcripts, seen: seen)
        let usageLine = UsagePresentation.tileSubtitle(usage, usageContext ?? UsageContext(now: now, calendar: calendar))
        tiles = [
            AppsTile(route: .calendar, title: "Calendar", subtitle: calendarSubtitle, systemImage: "calendar", badge: nil, tone: .red),
            AppsTile(
                route: .recordings, title: "Recordings", subtitle: "Recaps and voice notes", systemImage: "waveform",
                badge: newCount > 0 ? "\(newCount) new" : nil, tone: .purple
            ),
            AppsTile(route: .macs, title: "Towers", subtitle: "\(linkedCount) linked", systemImage: "laptopcomputer", badge: nil, tone: .green),
            AppsTile(route: .settings, title: "Settings", subtitle: "Relay, diagnostics", systemImage: "gearshape", badge: nil, tone: .secondary),
            AppsTile(
                route: .usage, title: "Usage", subtitle: usageLine.text, systemImage: "gauge.with.dots.needle.33percent",
                badge: nil, tone: .teal, subtitleTone: PhoneTone.usage(usageLine.tone)
            )
        ]
    }

    /// The Towers tile's number: what Settings' Towers row and `MacsView` list — the registry's rows and the hubs
    /// whose saved link could not be read — never a session the app holds before its registry row exists.
    static func towersCount(links: [HubRow], unreadable: [String]) -> Int {
        links.count + unreadable.count
    }
}
