import XCTest
import SwiftUI
import GRDB
import ViewInspector
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// Day (Home switches spec, "2 · Day"): the switch, the timelines, Week's
/// rows expanding in place, the scroll rules, the lines under the body and
/// the read failures. Dates are seeded from today, in UTC.
@MainActor
extension HomeViewTests {
    // MARK: - Fixtures

    /// Today at 11:20 UTC.
    private static var dayNow: Date {
        let start = utc.startOfDay(for: Date())
        return start.addingTimeInterval(11 * 3600 + 20 * 60)
    }

    private static func dayEvent(_ id: String, _ title: String, _ start: Date, minutes: Double) -> CalendarEvent {
        let iso = ISO8601DateFormatter()
        return CalendarEvent(row: Row([
            "id": id, "title": title, "start_time": iso.string(from: start),
            "end_time": iso.string(from: start.addingTimeInterval(minutes * 60)), "attendees": "[]"
        ]))
    }

    /// `hour:minute` on `day`.
    private static func time(_ day: Date, _ hour: Int, _ minute: Int = 0) -> Date {
        utc.startOfDay(for: day).addingTimeInterval(Double(hour * 3600 + minute * 60))
    }

    /// The week's first two days (0 = Monday) that are neither today nor
    /// tomorrow: the sample's week meetings sit there, so they never touch
    /// today's or tomorrow's whatever weekday the tests run on.
    private static func freeWeekdays(now: Date? = nil) -> (review: Int, planning: Int) {
        let now = now ?? dayNow
        let monday = HomeDayBuilder.weekStart(containing: now, calendar: utc)
        let busy = [utc.startOfDay(for: now), utc.startOfDay(for: now.addingTimeInterval(86400))]
        let free = (0..<7).filter { !busy.contains(monday.addingTimeInterval(Double($0) * 86400)) }
        return (free[0], free[1])
    }

    /// Today a standup at 10:00 and two overlapping meetings in the afternoon,
    /// tomorrow two overlapping ones, and two more days of this week one each
    /// (`freeWeekdays`).
    private static func sampleDay(now: Date? = nil, next: CalendarEvent? = nil) -> HomeDay {
        let now = now ?? dayNow
        let tomorrow = now.addingTimeInterval(86400)
        let monday = HomeDayBuilder.weekStart(containing: now, calendar: utc)
        let free = freeWeekdays(now: now)
        func weekday(_ offset: Int) -> Date { monday.addingTimeInterval(Double(offset) * 86400) }
        var data = HomeFeedData()
        data.events = [
            dayEvent("standup", "Standup", time(now, 10), minutes: 30),
            dayEvent("contractor", "Contractor call", time(now, 16), minutes: 60),
            dayEvent("budget", "Budget review", time(now, 16, 30), minutes: 60),
            dayEvent("design", "Design sync", time(tomorrow, 9), minutes: 60),
            dayEvent("vendor", "Vendor call", time(tomorrow, 9, 30), minutes: 30),
            dayEvent("review", "Week review", time(weekday(free.review), 10), minutes: 60),
            dayEvent("planning", "Week planning", time(weekday(free.planning), 14), minutes: 30)
        ]
        data.nextMeetingEvent = next
        return HomeDayBuilder.day(data, now: now, calendar: utc)
    }

    func dayContent(
        day: HomeDay? = nil,
        feed: HomeFeed? = nil,
        state: HomeBriefState = HomeBriefState(),
        view: HomeDayView = .today,
        expandedDay: Date? = nil,
        calendar: Calendar? = nil,
        onView: @escaping (HomeDayView) -> Void = { _ in },
        onRetry: @escaping (Set<HomeBriefPart>) -> Void = { _ in },
        onToggleDay: @escaping (Date) -> Void = { _ in },
        onScrollEvent: @escaping (HomeDayScrollEvent) -> Void = { _ in }
    ) -> HomeDayContent {
        let calendar = calendar ?? Self.utc
        return HomeDayContent(
            day: day ?? HomeDayBuilder.day(HomeFeedData(), now: Self.dayNow, calendar: calendar), feed: feed ?? Self.feed(),
            state: state, view: view, onView: onView, onLink: { _ in }, onOpenBrief: { _ in }, onRetry: onRetry,
            calendar: calendar, expandedDay: expandedDay, onToggleDay: onToggleDay,
            onScrollEvent: onScrollEvent)
    }

    private func tapWeekRow(_ title: String, in view: some View) throws {
        try view.inspect().find(text: title).find(ViewType.Button.self, relation: .parent).tap()
    }

    /// The texts in `order`, in drawing order, each once (ViewInspector
    /// reaches a button's label text twice).
    func drawn(_ all: [String], _ order: [String]) -> [String] {
        all.filter(order.contains).reduce(into: []) { if !$0.contains($1) { $0.append($1) } }
    }

    private func firstIndex(_ all: [String], _ prefix: String) throws -> Int {
        try XCTUnwrap(all.firstIndex { $0.hasPrefix(prefix) }, "\(prefix) in \(all)")
    }

    // MARK: - Week

    /// A click on a day row expands that day's timeline right under it; a
    /// second click collapses it; the switch is never touched.
    func testWeekDayExpandsInline() throws {
        let day = Self.sampleDay()
        let thursday = day.week.days[Self.freeWeekdays().review]
        var toggled: [Date] = []
        var views: [HomeDayView] = []
        let collapsed = dayContent(
            day: day, view: .week, onView: { views.append($0) }, onToggleDay: { toggled.append($0) })
        XCTAssertFalse(try texts(collapsed).contains { $0.hasPrefix("10:00 Week review") })
        try tapWeekRow(thursday.title, in: collapsed)
        XCTAssertEqual(toggled, [thursday.date])

        let expanded = HomeWeekExpansion.toggle(nil, tapped: thursday.date)
        let open = dayContent(day: day, view: .week, expandedDay: expanded) { views.append($0) } onToggleDay: {
            toggled.append($0)
        }
        let all = try texts(open)
        XCTAssertLessThan(try firstIndex(all, thursday.title), try firstIndex(all, "10:00 Week review"))
        XCTAssertLessThan(try firstIndex(all, "10:00 Week review"), try firstIndex(all, day.week.days[Self.freeWeekdays().review + 1].title))
        try tapWeekRow(thursday.title, in: open)
        XCTAssertNil(HomeWeekExpansion.toggle(expanded, tapped: try XCTUnwrap(toggled.last)))
        let closed = dayContent(day: day, view: .week, expandedDay: nil)
        XCTAssertFalse(try texts(closed).contains { $0.hasPrefix("10:00 Week review") })
        XCTAssertTrue(views.isEmpty, "a row never changes the switch")
    }

    func testWeekOneDayExpandedAtATime() throws {
        let day = Self.sampleDay()
        let thursday = day.week.days[Self.freeWeekdays().review].date
        let friday = day.week.days[Self.freeWeekdays().planning].date
        XCTAssertEqual(HomeWeekExpansion.toggle(thursday, tapped: friday), friday)
        let all = try texts(dayContent(day: day, view: .week, expandedDay: friday))
        XCTAssertTrue(all.contains { $0.hasPrefix("14:00 Week planning") })
        XCTAssertFalse(all.contains { $0.hasPrefix("10:00 Week review") })
    }

    /// The expanded day is view state: no defaults key is written, and a
    /// fresh view starts with every day collapsed.
    func testWeekExpandedDayNotRemembered() throws {
        let day = Self.sampleDay()
        let before = UserDefaults.standard.dictionaryRepresentation().keys.filter { $0.hasPrefix("home.") }
        let zone = HomeDayZoneView(
            day: day, feed: Self.feed(), view: .week, onView: { _ in XCTFail("no switch change") }, onLink: { _ in },
            calendar: Self.utc)
        try tapWeekRow(day.week.days[Self.freeWeekdays().review].title, in: zone)
        let after = UserDefaults.standard.dictionaryRepresentation().keys.filter { $0.hasPrefix("home.") }
        XCTAssertEqual(Set(after), Set(before))
        let fresh = HomeDayZoneView(day: day, feed: Self.feed(), view: .week, onView: { _ in }, onLink: { _ in },
                                    calendar: Self.utc)
        XCTAssertFalse(try texts(fresh).contains { $0.hasPrefix("10:00 Week review") })
    }

    /// Sunday becomes Monday: the expanded day is not in the new week and
    /// collapses; the switch stays on Week.
    func testWeekRolloverCollapsesExpandedDay() throws {
        let thisWeek = Self.sampleDay()
        let thursday = thisWeek.week.days[3].date
        XCTAssertEqual(HomeWeekExpansion.kept(thursday, in: thisWeek.week), thursday)
        let nextWeek = Self.sampleDay(now: Self.dayNow.addingTimeInterval(7 * 86400))
        XCTAssertNil(HomeWeekExpansion.kept(thursday, in: nextWeek.week))
        XCTAssertNil(HomeWeekExpansion.kept(nil, in: thisWeek.week))
        var views: [HomeDayView] = []
        let all = try texts(dayContent(day: nextWeek, view: .week) { views.append($0) })
        XCTAssertTrue(all.contains(nextWeek.week.titleLine), "\(all)")
        XCTAssertTrue(views.isEmpty)
    }

    /// Expanding a day scrolls its row into view; Day's and Workbench's
    /// frames do not change.
    func testWeekExpandScrollsRowIntoView() throws {
        let day = Self.sampleDay()
        let thursday = day.week.days[3].date
        XCTAssertEqual(
            HomeDayScroll.target(.expanded(thursday), view: .week, today: day.today, tomorrow: day.tomorrow),
            .weekRow(thursday))
        func frames(dayNatural: CGFloat) -> [HomeGridSlot: CGRect] {
            HomeGridLayout.frames(width: 1_000, spacing: 20, heights: HomeGridHeights(
                waiting: 300, workbench: 200, dayFloor: 400, dayNatural: dayNatural, learn: nil, watchman: 60,
                numbers: 120))
        }
        let collapsed = frames(dayNatural: 500)
        let expanded = frames(dayNatural: 1_400)
        XCTAssertEqual(collapsed[.day], expanded[.day])
        XCTAssertEqual(collapsed[.workbench], expanded[.workbench])
    }

    // MARK: - Scrolling and height

    /// Collapsed → expanded raises `.expanded` (its row) whichever branch of
    /// the body is live: the change handler sits outside `ViewThatFits`, and
    /// the scroll view born by the expand scrolls to the row, not the top.
    func testWeekExpandRaisesTheRowScroll() throws {
        let day = Self.sampleDay()
        let row = day.week.days[Self.freeWeekdays().planning].date
        var events: [HomeDayScrollEvent] = []
        let record: (HomeDayScrollEvent) -> Void = { events.append($0) }
        let collapsed = dayContent(day: day, view: .week, onScrollEvent: record)
        try collapsed.inspect().find(ViewType.ViewThatFits.self).callOnChange(oldValue: Date?.none, newValue: Date?.some(row))
        XCTAssertEqual(events, [.expanded(row)])

        let expanded = dayContent(day: day, view: .week, expandedDay: row, onScrollEvent: record)
        try expanded.inspect().find(ViewType.ScrollView.self).callOnAppear()
        XCTAssertEqual(events.last, .expanded(row), "born by the expand: the row, not the top")
        XCTAssertEqual(
            HomeDayScroll.target(try XCTUnwrap(events.last), view: .week, today: day.today, tomorrow: day.tomorrow),
            .weekRow(row))

        try collapsed.inspect().find(ViewType.ScrollView.self).callOnAppear()
        XCTAssertEqual(events.last, .opened, "collapsed Week opens at the top")
        try collapsed.inspect().find(ViewType.ViewThatFits.self).callOnChange(oldValue: Date?.some(row), newValue: Date?.none)
        XCTAssertEqual(events.last, .collapsed)
    }

    /// Day keeps the left column's height however tall its content; its body
    /// is a scroll view, the header outside it.
    func testDayScrollsInsteadOfStretchingLeftColumn() throws {
        let frames = HomeGridLayout.frames(width: 1_000, spacing: 20, heights: HomeGridHeights(
            waiting: 300, workbench: 200, dayFloor: 420, dayNatural: 2_000, learn: nil, watchman: 60, numbers: 120))
        XCTAssertEqual(frames[.day]?.height, 520)
        XCTAssertEqual(frames[.workbench]?.height, 200)

        let zone = dayContent(day: Self.sampleDay())
        let scroll = try zone.inspect().find(ViewType.ScrollView.self)
        XCTAssertNoThrow(try zone.inspect().find(button: "Meetings ›"))
        XCTAssertThrowsError(try scroll.find(button: "Meetings ›"), "the header stays put")
        XCTAssertThrowsError(try scroll.find(text: "Day"))
        XCTAssertNoThrow(try scroll.find(text: "15:00"), "the timeline scrolls")
    }

    func testDayScrollKeptOnRefresh() {
        let day = Self.sampleDay()
        for view in [HomeDayView.today, .tomorrow, .week] {
            for event in [HomeDayScrollEvent.minuteTick, .dataReload, .collapsed] {
                XCTAssertNil(HomeDayScroll.target(event, view: view, today: day.today, tomorrow: day.tomorrow))
            }
        }
    }

    /// Day's scroll view is born whenever the body stops fitting; it
    /// scrolls only when open, a switch change, a date rollover or an expand
    /// armed it, never when a routine reload made a fitting body overflow.
    func testDayScrollViewBornByAReloadKeepsItsPlace() {
        var opened = HomeDayAppearScroll()
        XCTAssertTrue(opened.born(), "born on open: scrolls to now")
        XCTAssertFalse(opened.born(), "born again by a reload: keeps its place")

        var fitting = HomeDayAppearScroll()
        fitting.fitted()
        XCTAssertFalse(fitting.born(), "opened fitting, then a reload overflowed it")

        fitting.arm()
        XCTAssertTrue(fitting.born(), "a switch, a rollover or an expand scrolls")
        fitting.arm()
        fitting.fitted()
        XCTAssertFalse(fitting.born(), "armed, then shown fitting: a later reload does not scroll")
    }

    func testDayScrollsToNowOnOpenAndSwitch() {
        let day = Self.sampleDay()
        XCTAssertNotNil(day.today.nowLine)
        for event in [HomeDayScrollEvent.opened, .switched, .dateRolled] {
            XCTAssertEqual(HomeDayScroll.target(event, view: .today, today: day.today, tomorrow: day.tomorrow), .now)
            XCTAssertEqual(
                HomeDayScroll.target(event, view: .tomorrow, today: day.today, tomorrow: day.tomorrow),
                .meeting("design"), "Tomorrow: its first meeting")
            XCTAssertEqual(HomeDayScroll.target(event, view: .week, today: day.today, tomorrow: day.tomorrow), .top)
        }
    }

    /// Stretched, the hours share the body's height and the last row ends
    /// at its bottom: no empty band. Past 44 pt per hour the body scrolls.
    func testTimelineFillsDayHeight() {
        let layout = HomeTimelineLayout(hours: 5, stretch: true)
        let hourHeight = layout.hourHeight(proposedHeight: 300)
        XCTAssertEqual(hourHeight, 60)
        let rows = HomeTimelineLayout.rowFrames(hours: 5, hourHeight: hourHeight, width: 320)
        XCTAssertEqual(rows.last?.maxY, 300)
        XCTAssertEqual(HomeTimelineLayout(hours: 5, stretch: true).hourHeight(proposedHeight: nil), 44, "ideal: 44 pt")
        XCTAssertEqual(HomeTimelineLayout(hours: 5, stretch: false).hourHeight(proposedHeight: 300), 44)
        XCTAssertEqual(HomeTimelineLayout(hours: 10, stretch: true).hourHeight(proposedHeight: 300), 44)
    }

    /// Times follow the builder's calendar zone: 08:20 UTC is 17:20 in UTC+9.
    func testBriefTimesUseTheCalendarZone() throws {
        var tokyo = Calendar(identifier: .gregorian)
        tokyo.timeZone = try XCTUnwrap(TimeZone(secondsFromGMT: 9 * 3600))
        let start = Self.feedNow.addingTimeInterval(20 * 60)
        for (calendar, label) in [(tokyo, "17:20 Payments review"), (Self.utc, "08:20 Payments review")] {
            var data = HomeFeedData()
            data.events = [Self.dayEvent("p", "Payments review", start, minutes: 30)]
            let day = HomeDayBuilder.day(data, now: Self.feedNow, calendar: calendar)
            XCTAssertTrue(try texts(dayContent(day: day, calendar: calendar)).contains { $0.hasPrefix(label) }, label)
        }
    }

    // MARK: - The switch

    /// Midnight while Home shows Tomorrow: the day rebuilds, the title line
    /// is the new tomorrow, the switch stays where the owner left it.
    func testMidnightKeepsTheSwitch() throws {
        let beforeMidnight = Self.time(Self.dayNow, 23, 59)
        let before = Self.sampleDay(now: beforeMidnight)
        let after = Self.sampleDay(now: beforeMidnight.addingTimeInterval(120))
        var views: [HomeDayView] = []
        let all = try texts(dayContent(day: after, view: .tomorrow) { views.append($0) })
        XCTAssertTrue(all.contains(after.tomorrow.titleLine), "\(all)")
        XCTAssertFalse(all.contains(before.tomorrow.titleLine))
        XCTAssertTrue(after.tomorrow.titleLine.hasPrefix("Tomorrow  "))
        XCTAssertTrue(views.isEmpty)
    }

    /// The owner's press on a segment reaches `HomeSwitches.day` through Home's page.
    func testDaySwitchPressReachesTheSwitches() throws {
        var pressed: [HomeSwitches] = []
        let press: (HomeSwitches) -> Void = { pressed.append($0) }
        let page = HomeContent(
            snapshot: HomeSnapshot(gettingReady: .hidden, firstSync: nil, feed: Self.feed(), day: Self.sampleDay()),
            today: Self.dayNow, calendar: Self.utc, onLink: { _ in }, onHideGettingReady: {},
            switches: HomeSwitches(waiting: .older, day: .today), onSwitches: press)
        let toggle = try page.inspect().find(ViewType.Toggle.self) { try $0.labelView().find(text: "Week") != nil }
        try toggle.tap()
        XCTAssertEqual(pressed, [HomeSwitches(waiting: .older, day: .week)])
    }

    // MARK: - States

    /// The calendar read failed: "Couldn't read today's plan." with Retry,
    /// in every view; never "No meetings".
    func testDayReadFailedNeverEmpty() throws {
        for view in [HomeDayView.today, .tomorrow, .week] {
            var retried: [Set<HomeBriefPart>] = []
            let retry: (Set<HomeBriefPart>) -> Void = { retried.append($0) }
            let zone = dayContent(feed: Self.feed(failed: [.calendar]), view: view, onRetry: retry)
            let all = try texts(zone)
            XCTAssertEqual(all.filter { $0 == HomeDayZoneView.failedLine }.count, 1, "\(view)")
            XCTAssertFalse(all.contains { $0.contains("No meetings") }, "\(view): \(all)")
            try zone.inspect().find(button: "Retry").tap()
            XCTAssertEqual(retried, [[.calendar]])
        }
        // The Inbox read is Today's only.
        let briefFailed = HomeBriefState(briefFailed: true)
        XCTAssertEqual(HomeDayZoneView.failedParts(Self.feed(), briefFailed, view: .today), [.brief])
        XCTAssertEqual(HomeDayZoneView.failedParts(Self.feed(), briefFailed, view: .week), [])
        XCTAssertEqual(HomeDayZoneView.failedParts(Self.feed(failed: [.targets]), HomeBriefState(), view: .week), [.targets])
    }

    /// The Inbox read failed on Today while the calendar read: the timeline
    /// shows, the failure line's Retry names the brief, no empty "Urgent:".
    func testDayBriefFailedKeepsTimeline() throws {
        var retried: [Set<HomeBriefPart>] = []
        let retry: (Set<HomeBriefPart>) -> Void = { retried.append($0) }
        let zone = dayContent(day: Self.sampleDay(), state: HomeBriefState(briefFailed: true), onRetry: retry)
        let all = try texts(zone)
        XCTAssertTrue(all.contains(HomeDayZoneView.failedLine))
        XCTAssertTrue(all.contains { $0.hasPrefix("16:30 Budget review") }, "\(all)")
        XCTAssertFalse(all.contains { $0.hasPrefix("Urgent:") })
        try zone.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, [[.brief]])
    }

    func testDayNoMeetings() throws {
        let next = Self.dayEvent("r", "Release sync", Self.time(Self.dayNow.addingTimeInterval(5 * 86400), 9, 30),
                                 minutes: 30)
        var data = HomeFeedData()
        data.nextMeetingEvent = next
        let day = HomeDayBuilder.day(data, now: Self.dayNow, calendar: Self.utc)
        let all = try texts(dayContent(day: day))
        XCTAssertTrue(all.contains("No meetings"))
        XCTAssertTrue(all.contains(try XCTUnwrap(day.nextMeeting?.line)), "\(all)")
        XCTAssertTrue(all.contains { $0.hasPrefix("Next meeting: ") && $0.hasSuffix(", 09:30 Release sync") })
        XCTAssertFalse(all.contains(HomeDayZoneView.failedLine))
    }

    /// C145: today's brief was made and is not there (the Inbox was cleared
    /// after it): Home names tomorrow's, in the hour's own format, and never
    /// an hour of today that has passed.
    func testNextBriefTomorrowLine() throws {
        let tomorrow = Readiness.scheduled(.at(hour: 8, tomorrow: true))
        XCTAssertEqual(HomeDayZoneView.readinessLine(tomorrow, briefingHour: 8, madeToday: true), "Next brief tomorrow at 8:00 AM")
        XCTAssertEqual(HomeDayZoneView.readinessLine(tomorrow, briefingHour: 13), "Next brief tomorrow at 1:00 PM")
        // Older briefs are there, today's is not.
        XCTAssertEqual(HomeDayZoneView.readinessLine(.ready, briefingHour: 8, madeToday: true), "Next brief tomorrow at 8:00 AM")
        // Why no brief comes still wins over when.
        XCTAssertEqual(HomeDayZoneView.readinessLine(.off, briefingHour: 8, madeToday: true),
                       "The brief is off — turn it on in Automations → Built in.")

        let line = "Next brief tomorrow at 8:00 AM"
        let all = try texts(dayContent(day: Self.sampleDay(), state: HomeBriefState(readiness: line)))
        XCTAssertTrue(all.contains(line), "\(all)")
        XCTAssertFalse(all.contains { $0.hasPrefix("Brief at") })
    }

    /// Before today's brief: the readiness line takes Urgent's place, the due
    /// lines come from the targets, Whole brief › hides.
    func testDayBeforeBrief() throws {
        XCTAssertEqual(HomeDayZoneView.readinessLine(.ready, briefingHour: 8), "Brief at 8:00 AM")
        XCTAssertEqual(HomeDayZoneView.readinessLine(.scheduled(.at(hour: 13, tomorrow: false)), briefingHour: 13),
                       "Brief at 1:00 PM")
        XCTAssertEqual(HomeDayZoneView.readinessLine(.scheduled(.nextCycle(minutes: 15)), briefingHour: 8),
                       "Brief within ~15 min")
        XCTAssertEqual(HomeDayZoneView.readinessLine(.off, briefingHour: 8),
                       "The brief is off — turn it on in Automations → Built in.")
        XCTAssertEqual(HomeDayZoneView.readinessLine(.preparing(detail: nil), briefingHour: 8), "Brief: Preparing now")
        XCTAssertNil(HomeDayZoneView.readinessLine(nil, briefingHour: 8))

        let feed = Self.feed(due: [FeedDue(id: 1, title: "Q1 budget", overdue: false),
                                   FeedDue(id: 2, title: "Old plan", overdue: true)])
        let zone = dayContent(day: Self.sampleDay(), feed: feed, state: HomeBriefState(readiness: "Brief at 8:00 AM"))
        let all = try texts(zone)
        let order = ["Brief at 8:00 AM", "Due today: Q1 budget", "Overdue: Old plan",
                     "16:00 Contractor call overlaps Budget review"]
        XCTAssertEqual(drawn(all, order), order)
        XCTAssertFalse(all.contains { $0.hasPrefix("Urgent:") })
        XCTAssertThrowsError(try zone.inspect().find(button: "Whole brief ›"), "no brief yet")
        XCTAssertFalse(all.contains(HomeDayZoneView.failedLine))
        // No target overdue: no Overdue line.
        let onTime = try texts(dayContent(feed: Self.feed(due: [FeedDue(id: 1, title: "Q1 budget", overdue: false)])))
        XCTAssertFalse(onTime.contains { $0.hasPrefix("Overdue:") })
    }

    /// Under Tomorrow's timeline: "Due tomorrow:" and the overlaps only.
    func testTomorrowLines() throws {
        let feed = HomeFeed(
            ongoing: nil, laterToday: [], due: [FeedDue(id: 1, title: "Q1 budget", overdue: false),
                                                FeedDue(id: 2, title: "Old plan", overdue: true)],
            dueTomorrow: [FeedDue(id: 3, title: "Release notes", overdue: false)], nextDay: nil, failed: [])
        let all = try texts(dayContent(
            day: Self.sampleDay(), feed: feed,
            state: HomeBriefState(readiness: "Brief at 8:00 AM"), view: .tomorrow))
        XCTAssertTrue(all.contains("Due tomorrow: Release notes"), "\(all)")
        XCTAssertTrue(all.contains("09:00 Design sync overlaps Vendor call"))
        for absent in ["Due today:", "Overdue:", "Urgent:", "Brief at", "Next meeting:", "Budget review"] {
            XCTAssertFalse(all.contains { $0.hasPrefix(absent) }, absent)
        }
        XCTAssertTrue(all.contains { $0.hasPrefix("Tomorrow  ") })
    }
}
