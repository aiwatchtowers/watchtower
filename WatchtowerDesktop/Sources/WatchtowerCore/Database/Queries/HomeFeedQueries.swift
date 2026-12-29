import Foundation
import GRDB

/// One inbox row of the feed with the names it shows.
package struct HomeFeedInboxRow: Equatable, Sendable {
    package let item: InboxItem
    /// `MAX(created_at, mentioned_at)`.
    package let stamp: Date
    /// The sender: a name, the from address, or the Jira issue key.
    package let who: String
    /// "#eng", the mail subject, or the Jira reason; nil when there is none.
    package let whereText: String?
    /// The display names of an accumulated item's senders, keyed by their
    /// namespaced id; a sender with no name is left out.
    package var senderNames: [String: String] = [:]
}

/// Brief of the day's local sources as one read (`HomeFeedQueries.read`) left them.
package struct HomeFeedData: Equatable, Sendable {
    /// Overdue, due today or due tomorrow, never a workbench target (PROJ-01).
    package var targets: [Target] = []
    /// The current week and at least today and tomorrow (`HomeFeedQueries.window`),
    /// only the events `HomeFeedQueries.isShownEvent` accepts.
    package var events: [CalendarEvent] = []
    /// The same window's all-day events `HomeFeedQueries.isShownAllDay` accepts.
    package var allDayEvents: [CalendarEvent] = []
    /// The first shown timed event starting after now, within 14 days.
    package var nextMeetingEvent: CalendarEvent?
    /// Events with a prep, for the ones still to start today and the next day's.
    package var prepEventIDs: Set<String> = []
    /// A source whose read threw (logged).
    package var failed: Set<FeedSource> = []

    package init() {}
}

/// The read behind Brief of the day before today's brief exists (the
/// targets and the calendar), each source on its own, so one failure hides
/// only that source; and the open-messages predicate the Inbox's Messages
/// share.
package enum HomeFeedQueries {
    /// Tables the feed read uses, for HomeCenter's ValueObservation region.
    package static let observedTables: [String] = [
        "targets", "calendar_events", "calendar_calendars", "google_accounts", "meeting_prep_cache"
    ]

    /// Every source's row bound; the builder caps what shows.
    private static let rowLimit = 200
    private static let nextDayHorizon = 3
    /// The triggers of a Messages row; the Inbox's Messages list reads the same set.
    package static let feedTriggers = [
        "mention", "dm", "thread_reply", "reaction",
        "jira_assigned", "jira_comment_mention", "linear_assigned", "linear_comment_mention",
        "email_received"
    ]

    /// Both sources in one read. A source's error is logged and the
    /// source added to `failed`; the others still read. A table missing
    /// mid-migration reads as that source having no content.
    package static func read(_ db: Database, now: Date, calendar: Calendar) -> HomeFeedData {
        var data = HomeFeedData()
        let tomorrow = calendar.date(byAdding: .day, value: 1, to: calendar.startOfDay(for: now)) ?? now
        let tomorrowDay = HomeFeedBuilder.dayString(tomorrow, calendar: calendar)
        data.targets = readSource(.targets, db, tables: ["targets"], failed: &data.failed) {
            try dueTargets(db, tomorrow: tomorrowDay)
        } ?? []
        let calendarTables = ["calendar_events", "calendar_calendars", "google_accounts", "meeting_prep_cache"]
        if let value = readSource(.calendar, db, tables: calendarTables, failed: &data.failed, {
            try events(db, now: now, calendar: calendar)
        }) {
            data.events = value.events
            data.allDayEvents = value.allDay
            data.prepEventIDs = value.prep
            data.nextMeetingEvent = value.next
        }
        return data
    }

    // MARK: - Messages

    /// The open messages clause every Messages read shares (the Inbox's
    /// Messages list and its badge): pending actionable rows of the
    /// feed triggers that are not archived or snoozed, and that no rule of
    /// the owner's folds. One `?`: the current time. Go twin:
    /// `openInboxClause` (internal/db/inbox_open.go).
    package static let openMessageClause = """
        status = 'pending' AND item_class = 'actionable' AND archived_at IS NULL
        AND trigger_type IN (\(feedTriggers.map { "'\($0)'" }.joined(separator: ", ")))
        AND (snooze_until = '' OR snooze_until <= ?)
        AND (substr(trigger_type, 1, 5) != 'jira_' OR EXISTS (
          SELECT 1 FROM jira_issues j WHERE j.key = inbox_items.channel_id AND j.is_deleted = 0))
        AND rule_action != 'fold'
        """

    /// The open messages' one order: the ones the owner's rules raise, then
    /// newest first. Every read that caps them cuts by it. Go twin:
    /// `OpenInboxOrder`.
    package static let openMessageOrder = "rule_action = 'top' DESC, MAX(created_at, mentioned_at) DESC, id DESC"

    /// The open messages in `openMessageOrder`,
    /// optionally only those at or after `since` (RFC 3339 UTC).
    package static func openMessageRows(
        _ db: Database, now: Date, since: String?, limit: Int
    ) throws -> [HomeFeedInboxRow] {
        var arguments: [any DatabaseValueConvertible] = [ISO8601DateFormatter().string(from: now)]
        var sinceClause = ""
        if let since {
            sinceClause = " AND MAX(created_at, mentioned_at) >= ?"
            arguments.append(since)
        }
        arguments.append(limit)
        let rows = try Row.fetchAll(db, sql: """
            SELECT *, MAX(created_at, mentioned_at) AS stamp FROM inbox_items
            WHERE \(openMessageClause)\(sinceClause)
            ORDER BY \(openMessageOrder)
            LIMIT ?
            """, arguments: StatementArguments(arguments))
        return try messageRows(db, rows, now: now)
    }

    /// The messages `ids` as the Inbox draws them, whatever their status
    /// (the tower's feed decides which are listed).
    package static func messageRows(_ db: Database, ids: [Int64], now: Date) throws -> [HomeFeedInboxRow] {
        guard !ids.isEmpty else { return [] }
        let rows = try Row.fetchAll(db, sql: """
            SELECT *, MAX(created_at, mentioned_at) AS stamp FROM inbox_items
            WHERE id IN (\(ids.map(String.init).joined(separator: ",")))
            ORDER BY id
            """)
        return try messageRows(db, rows, now: now)
    }

    private static func messageRows(_ db: Database, _ rows: [Row], now: Date) throws -> [HomeFeedInboxRow] {
        try rows.map { row in
            let item = InboxItem(row: row)
            let stamp: String = row["stamp"] ?? ""
            let names = try senderNames(db, item)
            return HomeFeedInboxRow(
                item: item,
                stamp: parse(stamp) ?? now,
                who: try who(db, item, senderNames: names),
                whereText: try whereText(db, item),
                senderNames: names
            )
        }
    }

    private static func isSlack(_ item: InboxItem) -> Bool {
        ["mention", "dm", "thread_reply", "reaction"].contains(item.triggerType)
    }

    /// The sender; an accumulated item's from its `senderNames`.
    package static func who(_ db: Database, _ item: InboxItem, senderNames: [String: String]) throws -> String {
        if item.triggerType.hasPrefix("jira_") || item.triggerType.hasPrefix("linear_") { return item.channelID }
        if item.triggerType == "email_received" { return item.senderUserID }
        if item.isAccumulated {
            return item.mentionSendersLabel(names: senderNames)
        }
        // fetchByID, not fetchDisplayName: a raw id would read as noise.
        return try UserQueries.fetchByID(db, id: item.senderUserID)?.bestName ?? ""
    }

    /// An accumulated item's sender names (`who`'s and the message card's).
    package static func senderNames(_ db: Database, _ item: InboxItem) throws -> [String: String] {
        guard item.isAccumulated else { return [:] }
        var names: [String: String] = [:]
        for id in Set(item.mentionList.map(\.sender)) {
            if let name = try UserQueries.fetchByID(db, id: id)?.bestName, !name.isEmpty {
                names[id] = name
            }
        }
        return names
    }

    package static func whereText(_ db: Database, _ item: InboxItem) throws -> String? {
        switch item.triggerType {
        case "jira_assigned", "linear_assigned": return "assigned to you"
        case "jira_comment_mention", "linear_comment_mention": return "mentioned you"
        case "email_received":
            let subject = item.snippet.components(separatedBy: " — ").first ?? ""
            return subject.isEmpty ? nil : subject
        default:
            // A DM names no channel.
            guard isSlack(item), item.triggerType != "dm",
                  let name = try ChannelQueries.fetchByID(db, id: item.channelID)?.name, !name.isEmpty
            else { return nil }
            return "#\(name)"
        }
    }

    package static func parse(_ stamp: String) -> Date? {
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return fractional.date(from: stamp) ?? ISO8601DateFormatter().date(from: stamp)
    }

    // MARK: - Targets

    /// The owner's open targets that are overdue, due today or due tomorrow
    /// (a timed one due later tomorrow too). `tomorrow` is "yyyy-MM-dd".
    private static func dueTargets(_ db: Database, tomorrow: String) throws -> [Target] {
        // BEHAVIOR PROJ-01 — project targets live only on their board
        // (WorkbenchQueries.board); Home never sees one.
        try Target.fetchAll(db, sql: """
            SELECT * FROM targets
            WHERE project_id IS NULL AND ownership = 'mine'
            AND status IN ('todo', 'in_progress', 'in_review', 'blocked')
            AND (due_date != '' AND due_date < ?)
            ORDER BY due_date, id
            LIMIT ?
            """, arguments: [tomorrow + "T24:00", rowLimit])
    }

    // MARK: - Calendar

    /// The calendar read: from the Monday of the current week (or today, if
    /// earlier) to the later of the next Monday and the day after tomorrow.
    package static func window(now: Date, calendar: Calendar) -> (start: Date, end: Date) {
        let today = calendar.startOfDay(for: now)
        let monday = HomeDayBuilder.weekStart(containing: now, calendar: calendar)
        let nextMonday = calendar.date(byAdding: .day, value: 7, to: monday) ?? monday
        let afterTomorrow = calendar.date(byAdding: .day, value: 2, to: today) ?? today
        return (min(monday, today), max(nextMonday, afterTomorrow))
    }

    private struct CalendarRead {
        var events: [CalendarEvent]
        var allDay: [CalendarEvent]
        var prep: Set<String>
        var next: CalendarEvent?
    }

    private static func events(_ db: Database, now: Date, calendar: Calendar) throws -> CalendarRead {
        let window = window(now: now, calendar: calendar)
        let all = try CalendarQueries.fetchEvents(db, from: window.start, to: window.end)
        let events = all.filter(isShownEvent)
        // Prep is read for the events still to start today and the next day's only.
        let startOfDay = calendar.startOfDay(for: now)
        let nextDay = (1...nextDayHorizon).lazy
            .compactMap { calendar.date(byAdding: .day, value: $0, to: startOfDay) }
            .first { day in events.contains { calendar.isDate($0.startDate, inSameDayAs: day) } }
        let wanted = events.filter { event in
            if calendar.isDate(event.startDate, inSameDayAs: now) { return event.startDate > now }
            return nextDay.map { calendar.isDate(event.startDate, inSameDayAs: $0) } ?? false
        }
        var prep = Set<String>()
        for event in wanted where try CalendarQueries.hasPrep(db, eventID: event.id) {
            prep.insert(event.id)
        }
        return CalendarRead(
            events: events, allDay: all.filter(isShownAllDay), prep: prep,
            next: try nextMeeting(db, now: now, calendar: calendar))
    }

    /// The first shown timed event starting after `now` and before the
    /// look-ahead's end (`HomeDayBuilder.lookAheadDays`).
    private static func nextMeeting(_ db: Database, now: Date, calendar: Calendar) throws -> CalendarEvent? {
        let horizon = calendar.date(byAdding: .day, value: HomeDayBuilder.lookAheadDays, to: now) ?? now
        return try CalendarQueries.fetchEvents(db, from: now, to: horizon)
            .filter { isShownEvent($0) && $0.startDate > now && $0.startDate < horizon }
            .min { ($0.startDate, $0.id) < ($1.startDate, $1.id) }
    }

    /// Whether Home shows an event: timed, not cancelled, not declined by the owner.
    package static func isShownEvent(_ event: CalendarEvent) -> Bool {
        !event.isAllDay && event.eventStatus != "cancelled" && !ownerDeclined(event)
    }

    /// Whether Day's all-day line shows an event: all-day, not cancelled,
    /// not declined by the owner.
    package static func isShownAllDay(_ event: CalendarEvent) -> Bool {
        event.isAllDay && event.eventStatus != "cancelled" && !ownerDeclined(event)
    }

    /// The owner is the attendee whose email is the event's account email.
    private static func ownerDeclined(_ event: CalendarEvent) -> Bool {
        guard let owner = event.accountEmail, !owner.isEmpty else { return false }
        return event.parsedAttendees.contains {
            $0.email.caseInsensitiveCompare(owner) == .orderedSame && $0.responseStatus == "declined"
        }
    }

    // MARK: - Source read

    /// One source's read: nil when a table it needs is missing (no content)
    /// or when it throws (logged, `source` added to `failed`).
    private static func readSource<T>(
        _ source: FeedSource,
        _ db: Database,
        tables: [String],
        failed: inout Set<FeedSource>,
        _ body: () throws -> T
    ) -> T? {
        do {
            for table in tables where try !db.tableExists(table) {
                return nil
            }
            return try body()
        } catch {
            NSLog("HomeFeedQueries: the %@ read failed: %@", "\(source)", "\(error)")
            failed.insert(source)
            return nil
        }
    }
}
