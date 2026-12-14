import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore

/// The reads behind Brief of the day (the owner's targets, the calendar,
/// each source on its own) and the open-messages predicate the Inbox's
/// Messages read (`openMessageRows`, here over a 72 h window).
final class HomeFeedQueriesTests: XCTestCase {
    private var db: DatabaseQueue!
    private let calendar = Calendar.current
    /// Noon today, so "today" and "72 hours ago" never straddle a day edge.
    private var now: Date {
        calendar.date(bySettingHour: 12, minute: 0, second: 0, of: Date()) ?? Date()
    }

    override func setUpWithError() throws {
        db = try TestDatabase.create()
    }

    private func iso(_ date: Date) -> String { ISO8601DateFormatter().string(from: date) }

    private func hoursAgo(_ hours: Double) -> String { iso(now.addingTimeInterval(-hours * 3600)) }

    private var ticks = 0

    /// An inbox row with explicit stamps (the shared fixture takes none).
    @discardableResult
    private func insertItem(
        _ d: Database,
        trigger: String = "mention",
        createdAt: String? = nil,
        mentionedAt: String = "",
        status: String = "pending",
        itemClass: String = "actionable",
        snoozeUntil: String = "",
        channelID: String = "C001",
        sender: String = "U002",
        snippet: String = "Can you look?",
        readAt: String? = nil
    ) throws -> Int64 {
        ticks += 1
        let id = try TestDatabase.insertInboxItem(
            d, channelID: channelID, messageTS: "1700000000.\(String(format: "%06d", ticks))",
            senderUserID: sender, triggerType: trigger, snippet: snippet, status: status,
            snoozeUntil: snoozeUntil, readAt: readAt, itemClass: itemClass
        )
        try d.execute(
            sql: "UPDATE inbox_items SET created_at = ?, mentioned_at = ? WHERE id = ?",
            arguments: [createdAt ?? hoursAgo(1), mentionedAt, id]
        )
        return id
    }

    @discardableResult
    private func insertTarget(
        _ d: Database, _ text: String, status: String = "todo", dueDate: String = "", projectID: Int64? = nil
    ) throws -> Int64 {
        let today = HomeFeedBuilder.dayString(now, calendar: calendar)
        try d.execute(
            sql: """
                INSERT INTO targets (text, level, period_start, period_end, status, ownership, due_date,
                    source_type, project_id)
                VALUES (?, 'day', ?, ?, ?, 'mine', ?, 'manual', ?)
                """,
            arguments: [text, today, today, status, dueDate, projectID]
        )
        return d.lastInsertedRowID
    }

    private func dayString(_ offset: Int) throws -> String {
        let date = try XCTUnwrap(calendar.date(byAdding: .day, value: offset, to: now))
        return HomeFeedBuilder.dayString(date, calendar: calendar)
    }

    private func read() throws -> HomeFeedData {
        try db.read { HomeFeedQueries.read($0, now: self.now, calendar: self.calendar) }
    }

    /// The open messages of the last 72 hours, at most 200.
    private func messages() throws -> [HomeFeedInboxRow] {
        try db.read { try HomeFeedQueries.openMessageRows($0, now: self.now, since: self.hoursAgo(72), limit: 200) }
    }

    // MARK: - Messages

    func testInboxWindowIs72Hours() throws {
        try db.write { d in
            try self.insertItem(d, createdAt: self.hoursAgo(71))
            try self.insertItem(d, createdAt: self.hoursAgo(73))
        }
        let rows = try messages()
        XCTAssertEqual(rows.count, 1)
        XCTAssertEqual(rows.first.map { iso($0.stamp) }, hoursAgo(71))
    }

    func testOnlyActionablePendingFeedTriggers() throws {
        try db.write { d in
            try self.insertItem(d, trigger: "mention")
            try self.insertItem(d, trigger: "email_cc")
            try self.insertItem(d, trigger: "briefing_ready")
            try self.insertItem(d, trigger: "calendar_invite")
            try self.insertItem(d, trigger: "mention", status: "resolved")
            try self.insertItem(d, trigger: "mention", itemClass: "ambient")
            try self.insertItem(d, trigger: "dm", snoozeUntil: self.iso(self.now.addingTimeInterval(86400)))
        }
        XCTAssertEqual(try messages().map(\.item.triggerType), ["mention"])
    }

    /// A snooze that has elapsed no longer hides the row.
    /// An archived item is gone from Home, as from the briefing's
    /// `ListActionableOpen`.
    func testArchivedItemIsLeftOut() throws {
        try db.write { d in
            try self.insertItem(d, snippet: "kept")
            let archived = try self.insertItem(d, snippet: "archived")
            try d.execute(sql: "UPDATE inbox_items SET archived_at = ? WHERE id = ?",
                          arguments: [self.hoursAgo(0.5), archived])
        }
        XCTAssertEqual(try messages().map(\.item.snippet), ["kept"])
    }

    func testElapsedSnoozeIsShown() throws {
        try db.write { d in
            try self.insertItem(d, trigger: "dm", snoozeUntil: self.hoursAgo(1))
        }
        XCTAssertEqual(try messages().count, 1)
    }

    func testMentionedAtCountsAsTheStamp() throws {
        try db.write { d in
            try self.insertItem(d, createdAt: self.hoursAgo(5 * 24), mentionedAt: self.hoursAgo(1))
        }
        let rows = try messages()
        XCTAssertEqual(rows.count, 1)
        XCTAssertEqual(rows.first.map { iso($0.stamp) }, hoursAgo(1))
    }

    func testOldBacklogStaysOutAndCountIsBounded() throws {
        try db.write { d in
            for _ in 0..<500 {
                try self.insertItem(d, trigger: "email_received", createdAt: self.hoursAgo(240))
            }
            for _ in 0..<3 {
                try self.insertItem(d, trigger: "email_received")
            }
        }
        XCTAssertEqual(try messages().count, 3)
    }

    func testRowsAreCappedAt200NewestFirst() throws {
        try db.write { d in
            for hour in 0..<210 {
                try self.insertItem(d, createdAt: self.iso(self.now.addingTimeInterval(-Double(hour) * 60)))
            }
        }
        let rows = try messages()
        XCTAssertEqual(rows.count, 200)
        XCTAssertEqual(rows.map(\.stamp), rows.map(\.stamp).sorted(by: >))
    }

    func testReadRowStaysInTheFeed() throws {
        try db.write { d in
            try self.insertItem(d, readAt: self.hoursAgo(0.5))
        }
        let rows = try messages()
        XCTAssertEqual(rows.count, 1)
        XCTAssertFalse(rows[0].item.readAt.isEmpty)
    }

    func testSlackWhoAndWhere() throws {
        try db.write { d in
            try TestDatabase.insertUser(d, id: "U002", name: "ann", displayName: "Ann", realName: "Ann A")
            try TestDatabase.insertChannel(d, id: "C001", name: "eng")
            try self.insertItem(d, trigger: "mention", channelID: "C001", sender: "U002")
        }
        let row = try XCTUnwrap(try messages().first)
        XCTAssertEqual(row.who, "Ann")
        XCTAssertEqual(row.whereText, "#eng")
    }

    func testEmailWhoIsTheAddressAndWhereTheSubject() throws {
        try db.write { d in
            try self.insertItem(
                d, trigger: "email_received", channelID: "", sender: "bob@example.com",
                snippet: "Invoice 12 — please confirm the amount"
            )
        }
        let row = try XCTUnwrap(try messages().first)
        XCTAssertEqual(row.who, "bob@example.com")
        XCTAssertEqual(row.whereText, "Invoice 12")
    }

    private func insertJiraIssue(_ d: Database, key: String, deleted: Bool = false) throws {
        let acct = try TestDatabase.insertJiraAccount(d, cloudID: "c-\(key)")
        try d.execute(sql: """
            INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category,
                                     created_at, updated_at, synced_at, is_deleted)
            VALUES (?, ?, 'ACME', 'x', 'Open', 'todo', 't', 't', 't', ?)
            """, arguments: [acct, key, deleted ? 1 : 0])
    }

    func testJiraRowOfAnIssueDeletedAtTheSourceLeavesTheFeed() throws {
        try db.write { d in
            try self.insertJiraIssue(d, key: "ACME-1")
            try self.insertJiraIssue(d, key: "ACME-2", deleted: true)
            try self.insertItem(d, trigger: "jira_assigned", channelID: "ACME-1")
            try self.insertItem(d, trigger: "jira_assigned", channelID: "ACME-2")
            // Gone entirely: DeleteJiraIssues hard-deletes the issue.
            try self.insertItem(d, trigger: "jira_comment_mention", channelID: "ACME-3", snippet: "")
        }
        XCTAssertEqual(try messages().map(\.who), ["ACME-1"])
    }

    func testJiraWhoIsTheIssueKeyAndWhereTheReason() throws {
        try db.write { d in
            try self.insertJiraIssue(d, key: "ACME-7")
            try self.insertJiraIssue(d, key: "ACME-8")
            try self.insertItem(d, trigger: "jira_assigned", channelID: "ACME-7")
            try self.insertItem(d, trigger: "jira_comment_mention", channelID: "ACME-8")
        }
        let rows = try messages()
        let byKey = Dictionary(uniqueKeysWithValues: rows.map { ($0.who, $0.whereText) })
        XCTAssertEqual(byKey["ACME-7"], "assigned to you")
        XCTAssertEqual(byKey["ACME-8"], "mentioned you")
    }

    func testLinearWhoIsTheIssueKeyAndWhereTheReason() throws {
        try db.write { d in
            try self.insertItem(d, trigger: "linear_assigned", channelID: "ACME-9")
            try self.insertItem(d, trigger: "linear_comment_mention", channelID: "ACME-10")
        }
        let rows = try messages()
        let byKey = Dictionary(uniqueKeysWithValues: rows.map { ($0.who, $0.whereText) })
        XCTAssertEqual(byKey["ACME-9"], "assigned to you")
        XCTAssertEqual(byKey["ACME-10"], "mentioned you")
    }

    // MARK: - Targets

    func testProj01_FeedNeverReturnsAProjectTarget() throws {
        try db.write { d in
            try d.execute(sql: "INSERT INTO projects (id, name, folder_path) VALUES (1, 'wb', '/tmp/wb')")
            try self.insertTarget(d, "Workbench overdue", dueDate: try self.dayString(-1) + "T09:00", projectID: 1)
            try self.insertTarget(d, "Mine overdue", dueDate: try self.dayString(-1) + "T09:00")
        }
        XCTAssertEqual(try read().targets.map(\.text), ["Mine overdue"])
    }

    func testInProgressWithoutDueIsNotATargetRow() throws {
        try db.write { d in
            try self.insertTarget(d, "Working on it", status: "in_progress")
            try self.insertTarget(d, "Due today", dueDate: try self.dayString(0) + "T15:00")
            try self.insertTarget(d, "Due in two days", dueDate: try self.dayString(2) + "T09:00")
        }
        XCTAssertEqual(try read().targets.map(\.text), ["Due today"])
    }

    /// The read reaches the end of tomorrow for Tomorrow's "Due tomorrow:"
    /// (a timed one late tomorrow too); a workbench target due tomorrow stays out (PROJ-01).
    func testDueTomorrowRead() throws {
        try db.write { d in
            try d.execute(sql: "INSERT INTO projects (id, name, folder_path) VALUES (1, 'wb', '/tmp/wb')")
            try self.insertTarget(d, "Tomorrow", dueDate: try self.dayString(1))
            try self.insertTarget(d, "Tomorrow night", dueDate: try self.dayString(1) + "T23:30")
            try self.insertTarget(d, "Workbench tomorrow", dueDate: try self.dayString(1), projectID: 1)
            try self.insertTarget(d, "Day after", dueDate: try self.dayString(2))
        }
        XCTAssertEqual(try read().targets.map(\.text), ["Tomorrow", "Tomorrow night"])
    }

    /// The read takes every due target (its 200 bound), and every one reaches
    /// Brief of the day's due line, overdue ones first by `due_date`, a target
    /// due later today too (Task 15 review: none may vanish).
    func testEveryDueTargetReachesTheFeed() throws {
        try db.write { d in
            for day in 1...8 {
                try self.insertTarget(d, "Overdue \(day)", dueDate: try self.dayString(-day))
            }
            try self.insertTarget(d, "Due today", dueDate: try self.dayString(0))
            try self.insertTarget(d, "Later today", dueDate: try self.dayString(0) + "T23:59")
        }
        let data = try read()
        XCTAssertEqual(data.targets.count, 10)
        let feed = HomeFeedBuilder.feed(data, now: now, calendar: calendar)
        XCTAssertEqual(feed.due.count, 10)
        XCTAssertEqual(feed.due.suffix(2).map(\.title), ["Due today", "Later today"])
        XCTAssertEqual(feed.due.filter(\.overdue).count, 8)
    }

    // MARK: - Calendar

    private func insertEvent(
        _ d: Database,
        _ id: String,
        start: Date,
        minutes: Int = 30,
        allDay: Bool = false,
        status: String = "confirmed",
        attendees: String = "[]"
    ) throws {
        try TestDatabase.insertCalendarEvent(
            d, id: id, title: id, startTime: iso(start),
            endTime: iso(start.addingTimeInterval(Double(minutes) * 60)),
            isAllDay: allDay, attendees: attendees, eventStatus: status
        )
    }

    func testEventsDropAllDayCancelledAndDeclined() throws {
        let owner = "me@example.com"
        let declined = #"[{"email":"me@example.com","display_name":"","response_status":"declined","slack_user_id":""}]"#
        let accepted = #"[{"email":"me@example.com","display_name":"","response_status":"accepted","slack_user_id":""}]"#
        try db.write { d in
            let accountID = try TestDatabase.insertGoogleAccount(d, email: owner, calendarEnabled: true)
            try TestDatabase.ensureCalendar(d, id: "work", accountID: accountID)
            let start = self.now.addingTimeInterval(3600)
            try self.insertEvent(d, "keep", start: start)
            try self.insertEvent(d, "allday", start: start, allDay: true)
            try self.insertEvent(d, "cancelled", start: start, status: "cancelled")
            try TestDatabase.insertCalendarEvent(
                d, id: "declined", calendarID: "work", title: "declined", startTime: self.iso(start),
                endTime: self.iso(start.addingTimeInterval(1800)), attendees: declined
            )
            try TestDatabase.insertCalendarEvent(
                d, id: "accepted", calendarID: "work", title: "accepted", startTime: self.iso(start),
                endTime: self.iso(start.addingTimeInterval(1800)), attendees: accepted
            )
        }
        let ids = Set(try read().events.map(\.id))
        XCTAssertEqual(ids, ["keep", "accepted"])
    }

    func testIsShownEvent() throws {
        func event(allDay: Bool = false, status: String = "confirmed", response: String = "accepted") throws -> CalendarEvent {
            let attendees = #"[{"email":"Me@Example.com","display_name":"","response_status":"\#(response)","slack_user_id":""}]"#
            return try db.write { d in
                let accountID = try TestDatabase.insertGoogleAccount(d, email: "me@example.com", calendarEnabled: true)
                try TestDatabase.ensureCalendar(d, id: "cal\(accountID)", accountID: accountID)
                try TestDatabase.insertCalendarEvent(
                    d, id: "e\(accountID)", calendarID: "cal\(accountID)", isAllDay: allDay,
                    attendees: attendees, eventStatus: status
                )
                return try XCTUnwrap(try CalendarQueries.fetchEvent(d, id: "e\(accountID)"))
            }
        }
        XCTAssertTrue(HomeFeedQueries.isShownEvent(try event()))
        XCTAssertFalse(HomeFeedQueries.isShownEvent(try event(allDay: true)))
        XCTAssertFalse(HomeFeedQueries.isShownEvent(try event(status: "cancelled")))
        XCTAssertFalse(HomeFeedQueries.isShownEvent(try event(response: "declined")))
    }

    /// The calendar window: from this week's Monday (or today, if earlier)
    /// to the later of next Monday and the day after tomorrow.
    func testWindowCoversWeekAndTwoDays() throws {
        let monday = HomeDayBuilder.weekStart(containing: now, calendar: calendar)
        let nextMonday = try XCTUnwrap(calendar.date(byAdding: .day, value: 7, to: monday))
        let afterTomorrow = try XCTUnwrap(calendar.date(byAdding: .day, value: 2, to: calendar.startOfDay(for: now)))
        let window = HomeFeedQueries.window(now: now, calendar: calendar)
        XCTAssertEqual(window.start, monday)
        XCTAssertEqual(window.end, max(nextMonday, afterTomorrow))
        XCTAssertEqual(calendar.component(.weekday, from: monday), 2)

        // A Sunday: the window reaches Tuesday, past next Monday.
        let sunday = try XCTUnwrap(calendar.date(byAdding: .hour, value: 12, to: try XCTUnwrap(
            calendar.date(byAdding: .day, value: 6, to: monday))))
        let sundayWindow = HomeFeedQueries.window(now: sunday, calendar: calendar)
        XCTAssertEqual(sundayWindow.start, monday)
        XCTAssertEqual(sundayWindow.end, calendar.date(byAdding: .day, value: 2, to: calendar.startOfDay(for: sunday)))

        try db.write { d in
            try self.insertEvent(d, "monday", start: monday.addingTimeInterval(3600))
            try self.insertEvent(d, "tomorrow", start: self.now.addingTimeInterval(24 * 3600))
            try self.insertEvent(d, "outside", start: window.end.addingTimeInterval(3600))
            try self.insertEvent(d, "allday", start: monday.addingTimeInterval(86400), allDay: true)
            try self.insertEvent(d, "cancelledAllDay", start: monday, allDay: true, status: "cancelled")
        }
        let data = try read()
        XCTAssertEqual(Set(data.events.map(\.id)), ["monday", "tomorrow"])
        XCTAssertEqual(data.allDayEvents.map(\.id), ["allday"])
    }

    /// The next meeting: the first shown timed event after now, within 14 days.
    func testNextMeetingLooksAheadFourteenDays() throws {
        try db.write { d in
            try self.insertEvent(d, "started", start: self.now.addingTimeInterval(-600))
            try self.insertEvent(d, "cancelled", start: self.now.addingTimeInterval(3600), status: "cancelled")
            try self.insertEvent(d, "allday", start: self.now.addingTimeInterval(1800), allDay: true)
            try self.insertEvent(d, "next", start: self.now.addingTimeInterval(10 * 86400))
        }
        XCTAssertEqual(try read().nextMeetingEvent?.id, "next")
        try db.write { d in try d.execute(sql: "DELETE FROM calendar_events WHERE id = 'next'") }
        try db.write { d in try self.insertEvent(d, "far", start: self.now.addingTimeInterval(15 * 86400)) }
        XCTAssertNil(try read().nextMeetingEvent)
    }

    func testPrepIsReadForTodayAndTheNextDayOnly() throws {
        try db.write { d in
            try self.insertEvent(d, "today", start: self.now.addingTimeInterval(3600))
            try self.insertEvent(d, "tomorrow", start: self.now.addingTimeInterval(26 * 3600))
            try self.insertEvent(d, "later", start: self.now.addingTimeInterval(50 * 3600))
            for id in ["today", "tomorrow", "later"] {
                try d.execute(
                    sql: "INSERT INTO meeting_prep_cache (event_id, result_json) VALUES (?, '{\"a\":1}')",
                    arguments: [id]
                )
            }
        }
        XCTAssertEqual(try read().prepEventIDs, ["today", "tomorrow"])
    }

    // MARK: - Failure

    /// One source that throws is named in `failed` and hides only itself.
    func testOneFailingSourceMarksOnlyItself() throws {
        try db.write { d in
            try self.insertTarget(d, "Due today", dueDate: try self.dayString(0))
            // The column the calendar read needs is gone.
            try d.execute(sql: "DROP TABLE calendar_events")
            try d.execute(sql: "CREATE TABLE calendar_events (id TEXT PRIMARY KEY)")
        }
        let data = try read()
        XCTAssertEqual(data.failed, [.calendar])
        XCTAssertEqual(data.targets.map(\.text), ["Due today"])
    }

    /// A table missing mid-migration is no content, not a failure.
    func testMissingTableReadsAsEmpty() throws {
        try db.write { d in
            try d.execute(sql: "DROP TABLE targets")
        }
        let data = try read()
        XCTAssertTrue(data.failed.isEmpty)
        XCTAssertTrue(data.targets.isEmpty)
    }
}
