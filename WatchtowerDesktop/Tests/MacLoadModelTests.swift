import DesignKit
import SwiftUI
import UserNotifications
import ViewInspector
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
import Yams
@testable import WatchtowerDesktop

/// The Mac app's side of the Mac's load (mac load spec §5): when it asks the
/// daemon, what the tab, the tray line and the switch do.
@MainActor
final class MacLoadModelTests: XCTestCase {
    /// A daemon that answers what the test sets, or holds its answer.
    @MainActor
    private final class FakeDaemon {
        var state: MacLoadState? = MacLoadState(enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 34)
        var points: [MacLoadPeriod: [MacLoadPoint]] = [:]
        var holds = false
        var holdsHistory = false
        var historyFails = false
        private(set) var gets = 0
        private(set) var periods: [MacLoadPeriod] = []
        private var held: [CheckedContinuation<Void, Never>] = []

        func get() async -> MacLoadState? {
            gets += 1
            if holds { await withCheckedContinuation { held.append($0) } }
            return state
        }

        func history(_ period: MacLoadPeriod) async -> MacLoadHistory? {
            periods.append(period)
            if holdsHistory { await withCheckedContinuation { held.append($0) } }
            guard let state, !historyFails else { return nil }
            guard state.enabled else { return MacLoadHistory(enabled: false) }
            return MacLoadHistory(
                enabled: true, start: "2026-12-26T10:00:00Z", end: "2026-12-27T10:00:00Z", stepSeconds: 480,
                points: points[period] ?? [MacLoadPoint(at: "2026-12-27T09:52:00Z", cpuPercent: 30)])
        }

        func release() {
            holds = false
            holdsHistory = false
            held.forEach { $0.resume() }
            held = []
        }
    }

    private let clock = TowerTestClock()
    private let daemon = FakeDaemon()
    private lazy var model = MacLoadModel(clock: clock, get: daemon.get, history: daemon.history)

    /// Lets the model's tasks run until `condition` holds.
    private func settle(_ message: String, _ condition: () -> Bool, line: UInt = #line) async {
        for _ in 0..<2_000 {
            if condition() { return }
            await Task.yield()
        }
        XCTFail("never: \(message)", line: line)
    }

    /// Enough turns for anything that is going to happen without time moving.
    private func turns() async {
        for _ in 0..<200 { await Task.yield() }
    }

    // MARK: - Asking

    func testNobodyLookingAsksNothing() async {
        _ = model
        await turns()
        clock.advance(by: .seconds(600))
        await turns()
        XCTAssertEqual(daemon.gets, 0)
        XCTAssertEqual(daemon.periods, [])
        XCTAssertEqual(clock.sleeperCount, 0)
    }

    func testTabAndTrayShareOneLoopThatEndsWithTheLastOfThem() async {
        model.appear(.tab)
        model.appear(.tray)
        await clock.waitForSleepers(2) // the loop's 2 s and the charts' minute
        XCTAssertEqual(daemon.gets, 1)
        clock.advance(by: .seconds(2))
        await settle("a second read") { daemon.gets == 2 }

        model.disappear(.tab)
        await clock.waitForSleeper(at: .seconds(4))
        clock.advance(by: .seconds(2))
        await settle("the tray still reads") { daemon.gets == 3 }

        model.disappear(.tray)
        await clock.waitForSleepers(0)
        clock.advance(by: .seconds(600))
        await turns()
        XCTAssertEqual(daemon.gets, 3)
        XCTAssertEqual(daemon.periods, [.day])
        XCTAssertEqual(model.live, .waiting, "old numbers are not shown to the next viewer")
        XCTAssertTrue(shows(.day), "the last charts stay for the return")
        XCTAssertFalse(chartsEndNow, "but not under \"now\"")
    }

    func testTheTrayAloneReadsNoHistory() async {
        model.appear(.tray)
        await clock.waitForSleeper(at: .seconds(2))
        XCTAssertEqual(daemon.periods, [])
    }

    func testHistoryIsReadOnAPeriodChangeAndOnceAMinute() async {
        model.appear(.tab)
        await settle("the first history") { daemon.periods == [.day] }
        await clock.waitForSleepers(2)
        model.period = .week
        await settle("the week") { daemon.periods == [.day, .week] }
        await clock.waitForSleepers(2)
        clock.advance(by: .seconds(60))
        await settle("a minute later") { daemon.periods == [.day, .week, .week] }
        await settle("the week shown") {
            if case .data(let data) = model.charts { data.period == .week } else { false }
        }
    }

    private func shows(_ period: MacLoadPeriod) -> Bool {
        if case .data(let data) = model.charts { data.period == period } else { false }
    }

    private var chartsEndNow: Bool {
        if case .data(let data) = model.charts { data.endsNow } else { false }
    }

    /// Back from behind another window: the charts are there at once, with
    /// their own times until the new read is in.
    func testTheLastChartsAreShownAtOnceOnReturn() async {
        model.appear(.tab)
        await settle("the charts") { chartsEndNow }
        model.disappear(.tab)
        daemon.holds = true
        model.appear(.tab)
        XCTAssertEqual(model.live, .waiting)
        let tab = MacLoadContent(live: model.live, charts: model.charts, period: .constant(.day))
        XCTAssertTrue(tab.showsPeriods)
        XCTAssertEqual(tab.drawnCharts?.endsNow, false)
        daemon.release()
        await settle("the new read") { chartsEndNow }
        XCTAssertEqual(daemon.periods, [.day, .day])
    }

    /// Lines that could not be read again do not stay under "now" either.
    func testAFailedReadLeavesTheChartsWithTheirOwnTimes() async {
        model.appear(.tab)
        await settle("the charts") { chartsEndNow }
        await clock.waitForSleepers(2)
        daemon.historyFails = true
        clock.advance(by: .seconds(60))
        await settle("the failure") { shows(.day) && !chartsEndNow }
    }

    func testChartsAreHiddenWithoutAnAnswer() {
        let tab = MacLoadContent(live: .noAnswer, charts: MacLoadShotFixtures.charts(), period: .constant(.day))
        XCTAssertFalse(tab.showsPeriods)
    }

    /// Off, by the daemon's word or by the app's switch: nothing is kept.
    func testSwitchingOffDropsTheCharts() async throws {
        model.appear(.tab)
        await settle("the charts") { chartsEndNow }
        await clock.waitForSleepers(2)
        daemon.state = MacLoadState(enabled: false)
        clock.advance(by: .seconds(2))
        await settle("the daemon is off") { model.charts == .waiting }

        let appState = appState(switchOn: true)
        let kept = MacLoadModel(charts: MacLoadShotFixtures.charts(), get: { nil }, history: { _ in nil })
        appState.dropMacLoadWhenSwitchedOff(kept)
        try appState.sharedConfig.save()
        await turns()
        XCTAssertNotEqual(kept.charts, .waiting, "an unrelated save keeps them")
        appState.sharedConfig.macLoadEnabled = false
        try appState.sharedConfig.save()
        await settle("the switch is off") { kept.charts == .waiting }
    }

    /// The day's answer comes after the owner picked the week.
    func testALateAnswerForAnOldPeriodIsDropped() async {
        daemon.holdsHistory = true
        model.appear(.tab)
        await settle("the day is asked") { daemon.periods == [.day] }
        daemon.holdsHistory = false
        model.period = .week
        await settle("the week shown") { shows(.week) }
        daemon.release()
        await turns()
        XCTAssertTrue(shows(.week))
    }

    /// A failed history read is tried again with the numbers' own pace.
    func testAFailedHistoryReadIsTriedAgainAfterTwoSeconds() async {
        daemon.historyFails = true
        model.appear(.tab)
        await settle("the first try") { daemon.periods == [.day] }
        await clock.waitForSleepers(2)
        clock.advance(by: .milliseconds(1_900))
        await turns()
        XCTAssertEqual(daemon.periods, [.day], "no sooner than the poll")
        daemon.historyFails = false
        clock.advance(by: .milliseconds(100))
        await settle("the charts") { shows(.day) }
        XCTAssertEqual(daemon.periods, [.day, .day])
    }

    /// The daemon logs each read that fails: after the one quick try they
    /// come at the charts' own pace. A read that works brings the quick try
    /// back.
    func testAHistoryThatStaysUnreadableIsTriedOnceAMinute() async {
        daemon.historyFails = true
        model.appear(.tab)
        await clock.waitForSleepers(2)
        await pass(2)
        XCTAssertEqual(daemon.periods.count, 2, "the quick try")
        for minute in 1...2 {
            for _ in 0..<29 { await pass(2) }
            XCTAssertEqual(daemon.periods.count, minute + 1, "nothing for 58 s")
            await pass(2)
            XCTAssertEqual(daemon.periods.count, minute + 2, "a minute later")
        }
        XCTAssertTrue(model.historyFailed)

        daemon.historyFails = false
        for _ in 0..<30 { await pass(2) }
        XCTAssertTrue(shows(.day))
        daemon.historyFails = true
        for _ in 0..<30 { await pass(2) }
        let reads = daemon.periods.count
        await pass(2)
        XCTAssertEqual(daemon.periods.count, reads + 1, "the quick try again")
    }

    /// Moves time and waits until both loops sleep again.
    private func pass(_ seconds: Int) async {
        let gets = daemon.gets
        clock.advance(by: .seconds(seconds))
        await settle("the next numbers") { daemon.gets == gets + 1 }
        await clock.waitForSleepers(2)
        await turns()
    }

    private func tabSays(_ text: String) -> Bool {
        (try? MacLoadView(model: model).inspect().find(text: text)) != nil
    }

    /// The live numbers work, the history does not: the tab says so under
    /// the picker, until a read works.
    func testAHistoryThatCannotBeReadIsSaid() async throws {
        daemon.historyFails = true
        model.appear(.tab)
        await settle("the sentence") { tabSays(MacLoadPresentation.historyFailed) }
        XCTAssertTrue(tabSays("34%"), "the live numbers stay")
        XCTAssertNoThrow(try MacLoadView(model: model).inspect().find(KitSegmentedPicker<MacLoadPeriod>.self))
        await clock.waitForSleepers(2)
        daemon.historyFails = false
        clock.advance(by: .seconds(2))
        await settle("the charts") { shows(.day) }
        XCTAssertFalse(tabSays(MacLoadPresentation.historyFailed))
    }

    /// The failure belongs to one period and to one look.
    func testTheFailureIsForgottenWithItsPeriodAndItsLook() async {
        daemon.historyFails = true
        for (cause, leave) in [
            ("another period", { self.model.period = .week }), ("the tab is left", { self.model.disappear(.tab) }),
            ("the switch", { self.model.drop() })
        ] as [(String, () -> Void)] {
            model.appear(.tab)
            await settle("the failure before \(cause)") { model.historyFailed }
            leave()
            XCTAssertFalse(model.historyFailed, cause)
            model.disappear(.tab)
            await clock.waitForSleepers(0)
        }
    }

    /// "History starts now" is not said of a history that cannot be read.
    func testAFailureReplacesTheFindingOfNoHistory() async {
        daemon.points = [.day: [], .year: []]
        model.appear(.tab)
        await settle("no history") { model.charts == .empty }
        await clock.waitForSleepers(2)
        daemon.historyFails = true
        clock.advance(by: .seconds(60))
        await settle("the sentence") { tabSays(MacLoadPresentation.historyFailed) }
        XCTAssertFalse(tabSays(MacLoadPresentation.historyStarts))
    }

    /// Another period's charts never stand under the picked one, and the
    /// picker is there to leave it.
    func testOnlyThePickedPeriodsChartsAreDrawn() {
        let load = MacLoadState(enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 34)
        let day = MacLoadShotFixtures.charts(.day)
        XCTAssertNotNil(MacLoadContent(live: .answered(load), charts: day, period: .constant(.day)).drawnCharts)
        let week = MacLoadContent(live: .answered(load), charts: day, period: .constant(.week))
        XCTAssertNil(week.drawnCharts)
        XCTAssertTrue(week.showsPeriods)
        let failed = MacLoadContent(live: .answered(load), charts: .waiting, period: .constant(.day))
        XCTAssertTrue(failed.showsPeriods)
        XCTAssertFalse(MacLoadContent(live: .answered(load), charts: .empty, period: .constant(.day)).showsPeriods)
    }

    // MARK: - No history

    func testNoHistoryAnywhereSaysThatItStartsNow() async {
        daemon.points = [.day: [], .year: []]
        model.appear(.tab)
        await settle("no history") { model.charts == .empty }
        XCTAssertEqual(model.live.note(charts: model.charts), MacLoadPresentation.historyStarts)
    }

    /// No picker flashes on a return: it is known that there is nothing.
    func testNoHistoryIsRememberedUntilPointsArrive() async {
        daemon.points = [.day: [], .year: []]
        model.appear(.tab)
        await settle("no history") { model.charts == .empty }
        model.disappear(.tab)
        model.appear(.tab)
        for _ in 0..<200 {
            XCTAssertFalse(MacLoadContent(live: model.live, charts: model.charts, period: .constant(.day)).showsPeriods)
            await Task.yield()
        }
        await clock.waitForSleepers(2)
        daemon.points = [:]
        clock.advance(by: .seconds(60))
        await settle("the first points") { shows(.day) }
    }

    /// Nobody waits for the year any more, so it is not asked for.
    func testTheExtraYearReadIsNotSentForNobody() async {
        for leaves in [true, false] {
            let daemon = FakeDaemon()
            daemon.points = [.day: []]
            daemon.holdsHistory = true
            let model = MacLoadModel(clock: clock, get: daemon.get, history: daemon.history)
            model.appear(.tab)
            await settle("the day is asked") { daemon.periods == [.day] }
            if leaves { model.disappear(.tab) } else { model.period = .week }
            await turns()
            daemon.release()
            await turns()
            XCTAssertEqual(daemon.periods, leaves ? [.day] : [.day, .week])
            if !leaves { model.disappear(.tab) }
        }
    }

    /// The Mac slept through the period: the other periods stay in reach.
    func testAnEmptyPeriodWithOlderHistoryKeepsTheCharts() async {
        daemon.points = [.day: []]
        model.appear(.tab)
        await settle("the empty day") {
            if case .data(let data) = model.charts { data.isEmpty && data.period == .day } else { false }
        }
    }

    // MARK: - No answer

    func testNoAnswerThenAnAnswerBringsTheNumbersBack() async {
        daemon.state = nil
        model.appear(.tab)
        await settle("no answer") { model.live == .noAnswer }
        XCTAssertNil(model.live.trayState)
        XCTAssertEqual(daemon.periods, [])
        await clock.waitForSleepers(1)

        daemon.state = MacLoadState(enabled: true, at: "2026-12-27T10:00:02Z", cpuPercent: 12)
        clock.advance(by: .seconds(2))
        await settle("the numbers") { model.live.trayState?.cpuPercent == 12 }
        await settle("the charts") { daemon.periods == [.day] }
    }

    /// A read that hangs is not waited out: the screen says so, and no
    /// second read starts beside it.
    func testAReadThatHangsCountsAsNoAnswer() async {
        daemon.holds = true
        model.appear(.tab)
        await clock.waitForSleepers(1)
        XCTAssertEqual(model.live, .waiting)
        clock.advance(by: MacLoadModel.answerLimit)
        await settle("no answer") { model.live == .noAnswer }
        clock.advance(by: .seconds(10))
        await turns()
        XCTAssertEqual(daemon.gets, 1)
        daemon.release()
        await settle("the late answer") { model.live.trayState?.cpuPercent == 34 }
    }

    /// Closed while a read hangs: its late answer changes nothing.
    func testAnAnswerAfterTheLastViewerLeftIsDropped() async {
        daemon.holds = true
        model.appear(.tray)
        await clock.waitForSleepers(1)
        model.disappear(.tray)
        daemon.release()
        await turns()
        XCTAssertEqual(model.live, .waiting)
        XCTAssertEqual(clock.sleeperCount, 0)
    }

    /// A popup opened and closed again and again over a daemon that does not
    /// answer: one read waits, and the viewer who stays gets its answer.
    func testViewingsShareTheOutstandingRead() async {
        daemon.holds = true
        for _ in 0..<3 {
            model.appear(.tray)
            await clock.waitForSleepers(1)
            model.disappear(.tray)
            await clock.waitForSleepers(0)
        }
        model.appear(.tray)
        await clock.waitForSleepers(1)
        XCTAssertEqual(daemon.gets, 1)
        daemon.release()
        await settle("the shared answer") { model.live.trayState?.cpuPercent == 34 }
        await clock.waitForSleeper(at: .seconds(2))
        clock.advance(by: .seconds(2))
        await settle("the next read is a new one") { daemon.gets == 2 }
    }

    func testHistoryReadsAreSharedAcrossViewingsToo() async {
        daemon.holdsHistory = true
        for _ in 0..<3 {
            model.appear(.tab)
            await clock.waitForSleeper(at: .seconds(2))
            model.disappear(.tab)
            await clock.waitForSleepers(0)
        }
        XCTAssertEqual(daemon.periods, [.day])
        model.appear(.tab)
        await clock.waitForSleeper(at: .seconds(2)) // the charts' read is started before it
        await turns()
        XCTAssertEqual(model.charts, .waiting)
        daemon.release()
        await settle("the shared answer") { shows(.day) }
        XCTAssertEqual(daemon.periods, [.day], "no read of its own")
    }

    /// The memory chart's scale does not jump when a reading fails.
    func testTheInstalledMemoryIsRemembered() async {
        daemon.state?.memTotal = 64 << 30
        model.appear(.tab)
        await settle("the numbers") { model.installedMemory == 64 << 30 }
        await clock.waitForSleepers(2)
        daemon.state = MacLoadState(enabled: true)
        clock.advance(by: .seconds(2))
        await settle("a failed reading") { model.live == .answered(MacLoadState(enabled: true)) }
        XCTAssertEqual(model.installedMemory, 64 << 30)
    }

    /// The daemon has not noticed the switch yet: dashes, not the sentence.
    func testADaemonStillOffShowsDashesOnly() async {
        daemon.state = MacLoadState(enabled: false)
        model.appear(.tab)
        await clock.waitForSleeper(at: .seconds(2))
        XCTAssertNil(model.live.note(charts: model.charts))
        XCTAssertEqual(daemon.periods, [])
    }

    // MARK: - Who counts as a viewer

    /// Never ordered in; says what the test wants of its place on screen.
    private final class StubWindow: NSWindow {
        var shown = true
        override var isVisible: Bool { shown }
        override var occlusionState: NSWindow.OcclusionState { shown ? .visible : [] }
    }

    @Observable
    final class Switch {
        var isOn = true
    }

    private struct Viewer: View {
        let flag: Switch
        let model: MacLoadModel

        var body: some View {
            Color.clear.macLoadViewer(.tray, of: flag.isOn ? model : nil)
        }
    }

    /// The popup keeps its view when it closes, so its window decides.
    func testOnlyAViewOnScreenWithTheSwitchOnIsAViewer() {
        let window = StubWindow(contentRect: NSRect(x: 0, y: 0, width: 50, height: 50), styleMask: [], backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let flag = Switch()
        window.contentView = NSHostingView(rootView: Viewer(flag: flag, model: model))
        func waits(_ sleepers: Int, _ message: String, line: UInt = #line) {
            // About 10 s at most; it ends as soon as the count is right.
            for _ in 0..<2_000 where clock.sleeperCount != sleepers {
                window.contentView?.layoutSubtreeIfNeeded()
                RunLoop.main.run(until: Date().addingTimeInterval(0.005))
            }
            XCTAssertEqual(clock.sleeperCount, sleepers, message, line: line)
        }
        func show(_ shown: Bool) {
            window.shown = shown
            NotificationCenter.default.post(name: NSWindow.didChangeOcclusionStateNotification, object: window)
        }
        waits(1, "on screen: the loop runs")
        show(false)
        waits(0, "closed: it stops")
        show(true)
        waits(1, "open again")
        flag.isOn = false
        waits(0, "the switch goes off")
        flag.isOn = true
        waits(1, "and on")
        window.contentView = nil
        waits(0, "the view is gone")
    }

    // MARK: - The tab

    func testTheTabIsListedOnlyWhileTheSwitchIsOn() {
        XCTAssertEqual(UsageView.Tab.listed(macLoad: false), [.plan, .watchtower, .progress, .usage])
        XCTAssertEqual(UsageView.Tab.listed(macLoad: true).last?.title, "This Mac")
        XCTAssertEqual(UsageView.Tab.thisMac.shown(macLoad: false), .plan)
        XCTAssertEqual(UsageView.Tab.thisMac.shown(macLoad: true), .thisMac)
        XCTAssertEqual(UsageView.Tab.progress.shown(macLoad: false), .progress)
    }

    func testTheTabShowsTheNumbersOrTheSentence() throws {
        let load = MacLoadState(enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 34)
        let shown = MacLoadContent(live: .answered(load), charts: .empty, period: .constant(.day))
        XCTAssertNoThrow(try shown.inspect().find(text: "34%"))
        XCTAssertNoThrow(try shown.inspect().find(text: MacLoadPresentation.historyStarts))
        let down = MacLoadContent(live: .noAnswer, charts: .waiting, period: .constant(.day))
        XCTAssertNoThrow(try down.inspect().find(text: MacLoadPresentation.noService))
        XCTAssertEqual(try down.inspect().findAll(ViewType.Text.self) { try $0.string() == "–" }.count, 3)
    }

    // MARK: - Navigation

    private func keepingSelectedTab() {
        let defaults = UserDefaults.standard
        let saved = defaults.object(forKey: UsageView.selectedTabKey)
        addTeardownBlock { @MainActor in defaults.set(saved, forKey: UsageView.selectedTabKey) }
        defaults.set(UsageView.Tab.progress.rawValue, forKey: UsageView.selectedTabKey)
    }

    private var selectedTab: String? { UserDefaults.standard.string(forKey: UsageView.selectedTabKey) }

    private func appState(switchOn: Bool) -> AppState {
        let appState = AppState.isolated()
        appState.sharedConfig = ConfigService(configPath: tempConfig("mac_load: {enabled: \(switchOn)}"))
        return appState
    }

    /// The deck's press arrives forwarded; the tab opens, or Plans when off.
    func testMacLoadNavigationOpensTheTabOrPlans() async {
        keepingSelectedTab()
        for (isOn, tab) in [(true, UsageView.Tab.thisMac), (false, .plan)] {
            let appState = appState(switchOn: isOn)
            await NotificationDelegate.route(actionID: UNNotificationDefaultActionIdentifier, userInfo: ["type": "mac_load"],
                                             appState: appState, forwarded: true)
            XCTAssertEqual(appState.selectedDestination, .usage)
            XCTAssertEqual(selectedTab, tab.rawValue)
        }
    }

    func testAClickOnTheTrayLineOpensTheTabAndClosesThePopup() throws {
        keepingSelectedTab()
        let appState = appState(switchOn: true)
        var steps: [String] = []
        let load = MacLoadState(enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 34)
        let panel = PlansMenuPanel(
            model: PlansPopupPresentation(screen: PlansShotFixtures.model()), showInMenuBar: .constant(true),
            macLoad: MacLoadModel(live: .answered(load), get: { nil }, history: { _ in nil }),
            openMacLoad: {
                appState.openMacLoadFromTray(closePopup: { steps.append("close") }, showWindow: { steps.append("window") })
            },
            openPlans: {}, refresh: { _ in }, refreshAll: {})
        try panel.inspect().find(MacLoadTrayLine.self).find(ViewType.Button.self).tap()
        XCTAssertEqual(steps, ["close", "window"])
        XCTAssertEqual(appState.selectedDestination, .usage)
        XCTAssertEqual(selectedTab, UsageView.Tab.thisMac.rawValue)
    }

    func testTheTrayLineIsHiddenWithoutAnAnswer() throws {
        let line = MacLoadTrayLine(model: MacLoadModel(live: .noAnswer, get: { nil }, history: { _ in nil })) {}
        XCTAssertThrowsError(try line.inspect().find(ViewType.Button.self))
    }

    // MARK: - The switch

    private func tempConfig(_ yaml: String) -> String {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("watchtower-macload-\(UUID().uuidString)")
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        try? yaml.write(toFile: path, atomically: true, encoding: .utf8)
        return path
    }

    private func onDisk(_ path: String) throws -> [String: Any] {
        try XCTUnwrap(try Yams.load(yaml: String(contentsOfFile: path, encoding: .utf8)) as? [String: Any])
    }

    func testTheSwitchIsOnByDefaultAndOffSurvivesASave() throws {
        let path = tempConfig("mac_load: {other: kept}\ncustom: {a: 1}\nsync: {workers: 2}")
        let config = ConfigService(configPath: path)
        XCTAssertTrue(config.macLoadEnabled, "on by default")
        XCTAssertTrue(config.savedMacLoadEnabled, "on by default")
        config.macLoadEnabled = false
        XCTAssertTrue(config.savedMacLoadEnabled, "the screens follow the saved value")
        XCTAssertTrue(config.hasUnsavedEdits)
        try config.save()
        XCTAssertFalse(config.savedMacLoadEnabled)

        let yaml = try onDisk(path)
        let section = yaml["mac_load"] as? [String: Any]
        XCTAssertEqual(section?["enabled"] as? Bool, false)
        XCTAssertEqual(section?["other"] as? String, "kept")
        XCTAssertEqual((yaml["custom"] as? [String: Any])?["a"] as? Int, 1)
        XCTAssertEqual((yaml["sync"] as? [String: Any])?["workers"] as? Int, 2)

        config.reload()
        XCTAssertFalse(config.macLoadEnabled)
        XCTAssertFalse(ConfigService(configPath: path).savedMacLoadEnabled)
    }

    /// No file, or one that is not YAML: on, as the daemon's default is.
    func testAnUnreadableConfigReadsAsOn() {
        let missing = tempConfig("") + ".missing"
        let broken = tempConfig("mac_load: {enabled: false")
        for path in [missing, broken] {
            let config = ConfigService(configPath: path)
            XCTAssertTrue(config.macLoadEnabled, path)
            XCTAssertTrue(config.savedMacLoadEnabled, path)
        }
    }

    /// The daemon decodes weakly, so a hand-written value reads as it does
    /// there. One that Go's rules cannot read either stays on, like no key.
    func testAValueThatIsNotABoolReadsByTheDaemonsRules() {
        let cases: [(yaml: String, on: Bool)] = [
            ("enabled: 0", false), (#"enabled: "false""#, false), (#"enabled: "0""#, false),
            ("enabled: f", false), ("enabled: False", false),
            ("enabled: 1", true), (#"enabled: "true""#, true),
            ("other: 1", true), ("enabled: null", true), ("enabled: banana", true)
        ]
        for (yaml, on) in cases {
            let config = ConfigService(configPath: tempConfig("mac_load: {\(yaml)}"))
            XCTAssertEqual(config.savedMacLoadEnabled, on, yaml)
            XCTAssertEqual(config.macLoadEnabled, on, yaml)
        }
    }

    /// As the daemon's switch does.
    func testAReloadOfAFileThatStoppedParsingKeepsTheLastValue() throws {
        let path = tempConfig("mac_load: {enabled: false}")
        let config = ConfigService(configPath: path)
        try "mac_load: {enabled: true".write(toFile: path, atomically: true, encoding: .utf8)
        config.reload()
        XCTAssertNotNil(config.parseError)
        XCTAssertFalse(config.savedMacLoadEnabled)
        XCTAssertFalse(config.macLoadEnabled)
    }

    /// An unrelated Save neither creates the key nor undoes another writer.
    func testAnUntouchedSwitchIsNotWritten() throws {
        let path = tempConfig("sync: {workers: 2}")
        let config = ConfigService(configPath: path)
        try config.save()
        XCTAssertNil(try onDisk(path)["mac_load"])
        // Not the default, so a Save that overwrote it would show.
        try "mac_load: {enabled: false}".write(toFile: path, atomically: true, encoding: .utf8)
        try config.save()
        XCTAssertEqual((try onDisk(path)["mac_load"] as? [String: Any])?["enabled"] as? Bool, false)
        XCTAssertFalse(config.savedMacLoadEnabled)
        XCTAssertFalse(config.macLoadEnabled)
    }
}
