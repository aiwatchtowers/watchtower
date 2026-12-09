import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// Watchman (Home switches spec, "5 · Watchman") and Numbers ("6 ·
/// Numbers"): the failure line (C11), Turn On as Home's only prominent
/// button (C7), the Today / Week switch, zeros as 0, no plan cell.
@MainActor
extension HomeViewTests {
    private static func watchmanTexts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    private static func snapshot(
        watchman: WatchmanNightCounts? = nil,
        off: Bool = false,
        failed: Bool = false,
        numbers: HomeNumbers? = HomeNumbers(),
        numbersWeek: HomeNumbers? = nil,
        summary: HomeWorkbenchSummary = HomeWorkbenchSummary(),
        coach: HomeCoachProposal? = nil
    ) -> HomeSnapshot {
        HomeSnapshot(
            gettingReady: .hidden, firstSync: nil,
            feed: HomeFeedBuilder.feed(HomeFeedData(), now: Date(), calendar: .current),
            workbenchSummary: summary, coach: coach,
            numbers: numbers, numbersWeek: numbersWeek,
            watchman: watchman, watchmanOff: off, watchmanFailed: failed)
    }

    /// Every number a source gave, all zero.
    private static var zeroNumbers: HomeNumbers {
        var numbers = HomeNumbers()
        numbers.messagesToMe = 0
        numbers.messagesSent = 0
        numbers.meetings = 0
        numbers.meetingHours = 0
        numbers.workbenchCreated = 0
        numbers.workbenchDone = 0
        numbers.meetingsRecorded = 0
        return numbers
    }

    // MARK: - Watchman

    /// A failed read: "Couldn't read last night." with Retry, which re-reads;
    /// never the quiet line, never Turn On — even with off set, failed wins.
    func testWatchmanReadFailed() throws {
        var retried = 0
        let row = WatchmanHomeRow(counts: nil, off: true, failed: true, onOpen: {}, onTurnOn: {},
                                  onRetry: { retried += 1 })
        let all = try Self.watchmanTexts(row)
        XCTAssertTrue(all.contains(WatchmanHomeRow.failedLine), "\(all)")
        XCTAssertFalse(all.contains(WatchmanHomeRow.quietLine))
        XCTAssertFalse(all.contains(WatchmanHomeRow.offLine))
        XCTAssertThrowsError(try row.inspect().find(button: "Turn On"))
        try row.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, 1)

        // Through Home's page: the snapshot's flag draws the same line, and
        // its Retry reaches the center's re-read.
        var pageRetried = 0
        let page = HomeContent(
            snapshot: Self.snapshot(failed: true), today: Date(), onLink: { _ in }, onHideGettingReady: {},
            onRetryWatchman: { pageRetried += 1 })
        let pageTexts = try Self.watchmanTexts(page)
        XCTAssertTrue(pageTexts.contains(WatchmanHomeRow.failedLine))
        XCTAssertFalse(pageTexts.contains(WatchmanHomeRow.quietLine))
        try page.inspect().find(button: "Retry").tap()
        XCTAssertEqual(pageRetried, 1)
    }

    /// Off: the line and Turn On, `.kitPrimary` — the only prominent button
    /// anywhere on Home, with Waiting rows, a ready session and a coach
    /// proposal on the page (C7).
    func testWatchmanOffTurnOnIsTheOnlyPrimary() throws {
        let summary = HomeWorkbenchSummary.build(
            sessions: [SessionAgentStatus(
                sessionID: 1, workbenchID: 1, workbenchName: "acme", title: "Rate limiter",
                state: SessionSwitcherPresentation.State(kind: .readyToCheck, live: true), at: nil)],
            asks: WorkbenchAskRows(rows: [], unreadableIDs: []), now: Date())
        let coach = HomeCoachProposal(
            proposal: CoachProposalFixture.make(id: 5, title: "Specs have no Non-goals", after: "Line 1."),
            targetWorkbench: 2)
        let waiting = HomeWaitingModel(
            feed: InboxListFeeds.counted(try InboxListFeeds.mockup()), records: [:], now: InboxListFeeds.now)
        XCTAssertFalse(waiting.newRows.isEmpty, "Waiting has rows with buttons")
        let page = HomeContent(
            snapshot: Self.snapshot(off: true, summary: summary, coach: coach), today: Date(),
            onLink: { _ in }, onHideGettingReady: {}, inbox: HomeWaitingState(waiting: waiting))
        XCTAssertTrue(try Self.watchmanTexts(page).contains(WatchmanHomeRow.offLine))
        XCTAssertThrowsError(try page.inspect().find(button: "Journal ›"), "Journal › hides while off")
        XCTAssertTrue(try page.inspect().find(button: "Turn On").buttonStyle() is KitPrimaryButtonStyle)

        let buttons = try page.inspect().findAll(ViewType.Button.self)
        XCTAssertGreaterThan(buttons.count, 8, "the page has rows to check: \(buttons.count)")
        let primary = buttons.filter { (try? $0.buttonStyle()) is KitPrimaryButtonStyle }
        XCTAssertEqual(primary.count, 1, "Turn On is Home's only prominent button")
    }

    /// On, nothing decided or parked: the quiet line and Journal ›.
    func testWatchmanQuietLine() throws {
        var links: [HomeLink] = []
        let page = HomeContent(snapshot: Self.snapshot(), today: Date(), onLink: { links.append($0) },
                               onHideGettingReady: {})
        let all = try Self.watchmanTexts(page)
        XCTAssertTrue(all.contains("Quiet night, nothing to decide."))
        XCTAssertFalse(all.contains(WatchmanHomeRow.failedLine))
        XCTAssertThrowsError(try page.inspect().find(button: "Turn On"))
        try page.inspect().find(button: "Journal ›").tap()
        XCTAssertEqual(links, [.watchmanJournal])
    }

    /// Last night in one line, "Night: 4 decisions · 1 unsure", the unsure
    /// part amber and the rest not; it opens the journal.
    func testWatchmanNightLine() throws {
        let night = WatchmanNightCounts(start: Date(), decided: 4, unsure: 1, waiting: 0)
        let line = WatchmanHomeRow.nightLine(night)
        XCTAssertEqual(String(line.characters), "Night: 4 decisions · 1 unsure")
        let colours = line.runs.map { (String(line[$0.range].characters), $0.foregroundColor) }
        XCTAssertEqual(colours.filter { $0.1 == Tone.warning }.map(\.0), ["1 unsure"])
        XCTAssertNil(colours.first?.1, "the decisions keep the row's colour")
        let calm = WatchmanHomeRow.nightLine(WatchmanNightCounts(start: Date(), decided: 1, unsure: 0, waiting: 2))
        XCTAssertEqual(String(calm.characters), "Night: 1 decision")
        XCTAssertTrue(calm.runs.allSatisfy { $0.foregroundColor == nil })

        var links: [HomeLink] = []
        let page = HomeContent(snapshot: Self.snapshot(watchman: night), today: Date(), onLink: { links.append($0) },
                               onHideGettingReady: {})
        let all = try Self.watchmanTexts(page)
        XCTAssertTrue(all.contains("Night: 4 decisions · 1 unsure"), "\(all)")
        XCTAssertFalse(all.contains(WatchmanHomeRow.quietLine))
        let open = try page.inspect().find(ViewType.Button.self) {
            try $0.labelView().find(text: "Night: 4 decisions · 1 unsure") != nil
        }
        try open.tap()
        XCTAssertEqual(links, [.watchmanJournal])
    }

    // MARK: - Numbers

    /// All-zero numbers read "0", and Numbers stays on Today (D8): nothing
    /// switches by itself.
    func testNumbersZeroShowsZero() throws {
        var pressed: [HomeSwitches] = []
        let page = HomeContent(
            snapshot: Self.snapshot(numbers: Self.zeroNumbers), today: Date(), onLink: { _ in },
            onHideGettingReady: {}, onSwitches: { pressed.append($0) },
            aiSpend: HomeAISpend(value: "$0.00", tooltip: LLMUsagePresentation.homeAISpendTooltip))
        let cells = NumbersZoneView.cells(Self.zeroNumbers, aiSpend: .unavailable)
        XCTAssertEqual(cells.map(\.value), ["0 / 0", "0", "—", "0 / 0"])
        XCTAssertEqual(cells.map(\.caption), ["messages to me / sent", "meetings", "AI spend", "targets new / done"])

        let zone = try page.inspect().find(NumbersZoneView.self)
        let all = try zone.findAll(ViewType.Text.self).map { try $0.string() }
        XCTAssertTrue(all.contains("Numbers"), "\(all)")
        XCTAssertTrue(all.contains("0 / 0"))
        XCTAssertTrue(all.contains("$0.00"))
        XCTAssertFalse(all.contains("—"), "a zero is never a dash: \(all)")
        XCTAssertEqual(try zone.actualView().view, .today)
        XCTAssertTrue(pressed.isEmpty, "nothing switches to Week by itself")
    }

    /// The plan cell is gone; meetings recorded shows only above 0; the
    /// meetings cell is the count with the hours in its caption; a failed
    /// field is "—".
    func testNumbersNoPlanCellAndRecordedHiddenAtZero() throws {
        var numbers = Self.zeroNumbers
        numbers.messagesToMe = 38
        numbers.messagesSent = 12
        numbers.meetings = 4
        numbers.meetingHours = 3
        numbers.workbenchCreated = 2
        numbers.workbenchDone = 1
        let spend = HomeAISpend(value: "$2.00", tooltip: LLMUsagePresentation.homeAISpendTooltip)
        let cells = NumbersZoneView.cells(numbers, aiSpend: spend)
        XCTAssertEqual(cells.map(\.value), ["38 / 12", "4", "$2.00", "2 / 1"])
        XCTAssertEqual(cells.map(\.caption), ["messages to me / sent", "meetings · 3 h", "AI spend", "targets new / done"])
        XCTAssertFalse(cells.contains { $0.caption.contains("Claude") }, "no plan cell")
        XCTAssertFalse(HomeNumbers.fieldNames.contains("plan5h"))

        numbers.meetingsRecorded = 2
        numbers.meetingHours = 3.5
        let recorded = NumbersZoneView.cells(numbers, aiSpend: spend)
        XCTAssertEqual(recorded.last, NumbersZoneView.Cell(value: "2", caption: "meetings recorded"))
        XCTAssertEqual(recorded[1].caption, "meetings · 3.5 h")

        var failed = numbers
        failed.failed = ["messagesToMe", "messagesSent", "meetingHours"]
        let dashed = NumbersZoneView.cells(failed, aiSpend: spend)
        XCTAssertEqual(dashed[0].value, "— / —")
        XCTAssertEqual(dashed[1], NumbersZoneView.Cell(value: "4", caption: "meetings · —"))
    }

    /// The Numbers switch's press reaches `HomeSwitches.numbers` and the
    /// store writes only `home.numbers.view`; Week shows the week's numbers,
    /// and a week read not yet landed shows no cells — never today's.
    func testNumbersSwitchWritesOnlyNumbersKey() throws {
        var pressed: [HomeSwitches] = []
        let press: (HomeSwitches) -> Void = { pressed.append($0) }
        var today = Self.zeroNumbers
        today.messagesToMe = 7
        let page = HomeContent(
            snapshot: Self.snapshot(numbers: today), today: Date(), onLink: { _ in }, onHideGettingReady: {},
            switches: HomeSwitches(waiting: .older, day: .tomorrow), onSwitches: press)
        let zone = try page.inspect().find(NumbersZoneView.self)
        try zone.find(ViewType.Toggle.self) { try $0.labelView().find(text: "Week") != nil }.tap()
        XCTAssertEqual(pressed, [HomeSwitches(waiting: .older, day: .tomorrow, numbers: .week)])

        let name = "HomeViewTests.numbers.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: name))
        defer { UserDefaults.standard.removePersistentDomain(forName: name) }
        let store = HomeSwitchStore(defaults: defaults) { _ in }
        store.write(HomeSwitches(numbers: .week))
        XCTAssertEqual(defaults.string(forKey: HomeSwitchStore.numbersKey), "week")
        XCTAssertNil(defaults.object(forKey: HomeSwitchStore.waitingKey))
        XCTAssertNil(defaults.object(forKey: HomeSwitchStore.dayKey))

        // Week shown before its read lands: no cells, never today's 7.
        let pending = HomeContent(
            snapshot: Self.snapshot(numbers: today), today: Date(), onLink: { _ in }, onHideGettingReady: {},
            switches: HomeSwitches(numbers: .week))
        let pendingZone = try pending.inspect().find(NumbersZoneView.self)
        let pendingTexts = try pendingZone.findAll(ViewType.Text.self).map { try $0.string() }
        XCTAssertFalse(pendingTexts.contains("7 / 0"), "\(pendingTexts)")
        XCTAssertTrue(pendingTexts.contains("Numbers"))

        var week = Self.zeroNumbers
        week.messagesToMe = 40
        let landed = HomeContent(
            snapshot: Self.snapshot(numbers: today, numbersWeek: week), today: Date(), onLink: { _ in },
            onHideGettingReady: {}, switches: HomeSwitches(numbers: .week))
        let landedZone = try landed.inspect().find(NumbersZoneView.self)
        let landedTexts = try landedZone.findAll(ViewType.Text.self).map { try $0.string() }
        XCTAssertTrue(landedTexts.contains("40 / 0"), "\(landedTexts)")
        XCTAssertFalse(landedTexts.contains("7 / 0"))
    }

    /// The Usage → Watchtower tab keeps Today / 7 days / 30 days: Week is
    /// Home's period only.
    func testUsageTabHasNoWeekSegment() throws {
        XCTAssertEqual(LLMUsagePeriod.tabPeriods.map(\.title), ["Today", "7 days", "30 days"])
        XCTAssertEqual(LLMUsagePeriod.week.title, "Week")
        XCTAssertEqual(LLMUsagePeriod.week.rawValue, "week")
        let tab = WatchtowerUsageContent(screen: .loading, period: .constant(.sevenDays)) {}
        let picker = try tab.inspect().find(KitSegmentedPicker<LLMUsagePeriod>.self)
        let segments = try picker.findAll(ViewType.Toggle.self).map { try $0.labelView().find(ViewType.Text.self).string() }
        XCTAssertEqual(segments, ["Today", "7 days", "30 days"])
    }
}
