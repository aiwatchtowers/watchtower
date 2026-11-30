import AppKit
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Help → Report a Problem… and Settings → System → Logs (#1527): the main
/// window comes forward first, one sheet per app, every close cancels.
@MainActor
final class ReportProblemPresentationTests: XCTestCase {
    private var defaultsSuite = ""

    private func makeAppState() throws -> AppState {
        defaultsSuite = "ReportProblemPresentationTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: defaultsSuite))
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        return AppState(onboardingDefaults: defaults, featureManager: features)
    }

    override func tearDown() {
        if !defaultsSuite.isEmpty { UserDefaults().removePersistentDomain(forName: defaultsSuite) }
        super.tearDown()
    }

    // MARK: - Arguments

    func testIPhoneArgumentFollowsMobileSync() async throws {
        // The Go hub serves Mobile and the organization allows it.
        XCTAssertTrue(AppState.reportProblemIPhoneOn(hubState: "running", mobileSyncMode: "allowed"))
        XCTAssertTrue(AppState.reportProblemIPhoneOn(hubState: "waiting", mobileSyncMode: "workbench_only"))
        // The policy's MobileSync = off wins over a hub still reporting.
        XCTAssertFalse(AppState.reportProblemIPhoneOn(hubState: "running", mobileSyncMode: "off"))
        // Mobile turned off, or no hub status yet.
        XCTAssertFalse(AppState.reportProblemIPhoneOn(hubState: "off", mobileSyncMode: "allowed"))
        XCTAssertFalse(AppState.reportProblemIPhoneOn(hubState: nil, mobileSyncMode: "allowed"))

        // End to end: no hub center (tests have none) → `--iphone off`.
        let appState = try makeAppState()
        let runner = blockingRunner()
        appState.openMainWindow = {}
        appState.reportProblem(windows: [], activate: {}, runner: runner)
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        await runner.untilInvocations(1)
        let args = try XCTUnwrap(runner.invocations.first)
        let appVersion = Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? "dev"
        XCTAssertEqual(args, ["diagnostics", "--json", "--app-version", appVersion, "--iphone", "off"])
    }

    func testMacOSVersionIsMajorMinor() {
        let version = OperatingSystemVersion(majorVersion: 15, minorVersion: 5, patchVersion: 1)
        XCTAssertEqual(AppState.reportProblemMacOS(version), "15.5")
    }

    // MARK: - Fronting the main window

    func testMenuFrontsMainWindow() throws {
        let appState = try makeAppState()
        var events: [String] = []
        appState.openMainWindow = {
            events.append(appState.reportProblemModel == nil ? "open" : "open after the sheet")
        }
        appState.reportProblem(windows: [], activate: { events.append("activate") }, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        XCTAssertEqual(events, ["activate", "open"], "no window: one opens before the sheet is set")
    }

    func testSettingsEntryFrontsVisibleMainWindow() throws {
        let appState = try makeAppState()
        var events: [String] = []
        let window = RecordingWindow(contentRect: .zero, styleMask: [.titled], backing: .buffered, defer: true)
        window.identifier = NSUserInterfaceItemIdentifier("main-AppWindow-1")
        window.onFront = { events.append(appState.reportProblemModel == nil ? "front" : "front after the sheet") }
        appState.openMainWindow = { events.append("open") }
        appState.reportProblem(
            windows: [window],
            activate: { events.append(appState.reportProblemModel == nil ? "activate" : "activate after the sheet") },
            runner: blockingRunner()
        )
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        XCTAssertEqual(events, ["activate", "front"], "the window behind Settings comes forward, then the sheet")
    }

    func testSecondOpenReusesSheet() async throws {
        let appState = try makeAppState()
        appState.openMainWindow = {}
        let runner = blockingRunner()
        appState.reportProblem(windows: [], activate: {}, runner: runner)
        let first = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(first) }
        first.text = "The sync stopped."
        var fronted = 0
        appState.openMainWindow = { fronted += 1 }
        let second = blockingRunner()
        appState.reportProblem(windows: [], activate: {}, runner: second)
        XCTAssertTrue(appState.reportProblemModel === first, "the same sheet, not a second one")
        XCTAssertEqual(first.text, "The sync stopped.")
        XCTAssertEqual(fronted, 1, "the second call still brings the window forward")
        await runner.untilInvocations(1)
        XCTAssertEqual(runner.invocations.count, 1)
        XCTAssertTrue(second.invocations.isEmpty, "no second collection")
    }

    // MARK: - Closing

    func testCloseCancelsTheRunAndDropsTheModel() async throws {
        let appState = try makeAppState()
        appState.openMainWindow = {}
        let runner = blockingRunner()
        appState.reportProblem(windows: [], activate: {}, runner: runner)
        let model = try XCTUnwrap(appState.reportProblemModel)
        await runner.untilInvocations(1)
        appState.closeReportProblem(model)
        XCTAssertNil(appState.reportProblemModel)
        XCTAssertNil(model.collection, "the run is cancelled: the runner terminates the child")
        XCTAssertEqual(model.phase, .collecting, "a cancelled run changes nothing")
    }

    /// A late `onDisappear` of a closed sheet never drops a newer one.
    func testLateCloseOfAnOldSheetKeepsTheNewOne() throws {
        let appState = try makeAppState()
        appState.openMainWindow = {}
        appState.reportProblem(windows: [], activate: {}, runner: blockingRunner())
        let old = try XCTUnwrap(appState.reportProblemModel)
        appState.closeReportProblem(old)
        appState.reportProblem(windows: [], activate: {}, runner: blockingRunner())
        let current = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(current) }
        appState.closeReportProblem(old)
        XCTAssertTrue(appState.reportProblemModel === current)
    }

    /// Opens the sheet over a run that never answers.
    private func openCollecting(_ appState: AppState) async throws -> ReportProblemModel {
        appState.openMainWindow = {}
        let runner = blockingRunner()
        appState.reportProblem(windows: [], activate: {}, runner: runner)
        let model = try XCTUnwrap(appState.reportProblemModel)
        await runner.untilInvocations(1)
        XCTAssertNotNil(model.collection)
        return model
    }

    /// Esc or a programmatic dismiss: SwiftUI clears the host's binding.
    func testBindingClearedCancels() async throws {
        let appState = try makeAppState()
        let model = try await openCollecting(appState)
        let window = ObjectIdentifier(NSObject())
        appState.claimReportProblem(for: window)
        ReportProblemSheetHost.presented(appState: appState, window: window).wrappedValue = nil
        XCTAssertNil(appState.reportProblemModel)
        XCTAssertNil(model.collection, "the run is cancelled")
    }

    /// Cancel (Esc presses it too) on the very view the host presents.
    func testCancelButtonCancels() async throws {
        let appState = try makeAppState()
        let model = try await openCollecting(appState)
        let sheet = ReportProblemSheetHost.sheet(for: model, appState: appState)
        try sheet.inspect().find(button: ReportProblemCopy.cancel).tap()
        XCTAssertNil(appState.reportProblemModel)
        XCTAssertNil(model.collection, "the run is cancelled")
    }

    /// The window closes under the sheet: the presented view leaves the
    /// hierarchy and its `onDisappear` closes it. The window is never
    /// ordered in.
    func testSheetLeavingTheWindowCancels() async throws {
        let appState = try makeAppState()
        let model = try await openCollecting(appState)
        let host = NSHostingView(rootView: AnyView(ReportProblemSheetHost.sheet(for: model, appState: appState)))
        host.frame = NSRect(x: 0, y: 0, width: 600, height: 700)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        XCTAssertTrue(appState.reportProblemModel === model, "on screen: nothing closed yet")
        let closed = expectation(description: "the sheet closed")
        withObservationTracking { _ = appState.reportProblemModel } onChange: { closed.fulfill() }
        host.rootView = AnyView(EmptyView())
        host.layoutSubtreeIfNeeded()
        await fulfillment(of: [closed], timeout: 2)
        XCTAssertNil(appState.reportProblemModel)
        XCTAssertNil(model.collection, "the run is cancelled")
    }

    func testMissingCLIFailsAsMissing() async throws {
        let appState = try makeAppState()
        appState.openMainWindow = {}
        let runner = FakeCLIRunner(error: CLIRunnerError.binaryNotFound)
        appState.reportProblem(windows: [], activate: {}, runner: runner)
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        await model.collection?.value
        XCTAssertEqual(model.phase, .failed(.missing))
    }

    // MARK: - Several main windows (File → New Window)

    private func mainWindow() -> RecordingWindow {
        let window = RecordingWindow(contentRect: .zero, styleMask: [.titled], backing: .buffered, defer: true)
        window.identifier = NSUserInterfaceItemIdentifier("main-AppWindow-1")
        return window
    }

    /// Two windows' hosts: only the fronted one presents the sheet, and the
    /// other one's binding never closes it.
    func testOnlyTheFrontedWindowPresents() throws {
        let appState = try makeAppState()
        let (front, other) = (mainWindow(), mainWindow())
        appState.reportProblem(windows: [front, other], activate: {}, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        let frontHost = ReportProblemSheetHost.presented(appState: appState, window: ObjectIdentifier(front))
        let otherHost = ReportProblemSheetHost.presented(appState: appState, window: ObjectIdentifier(other))
        XCTAssertTrue(frontHost.wrappedValue === model)
        XCTAssertNil(otherHost.wrappedValue, "one sheet, on one window")

        appState.claimReportProblem(for: ObjectIdentifier(other))
        otherHost.wrappedValue = nil
        XCTAssertTrue(appState.reportProblemModel === model, "the other window keeps the draft")
        XCTAssertNotNil(model.collection)
        XCTAssertNil(otherHost.wrappedValue)

        frontHost.wrappedValue = nil
        XCTAssertNil(appState.reportProblemModel)
    }

    /// No window was visible: the one `reportProblem()` opened claims the
    /// sheet when its host appears; a later window does not take it over.
    func testOpenedWindowClaimsTheSheet() throws {
        let appState = try makeAppState()
        appState.openMainWindow = {}
        appState.reportProblem(windows: [], activate: {}, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        // Both windows live for the whole test: a freed one's identifier could be reused.
        let (openedWindow, laterWindow) = (mainWindow(), mainWindow())
        let (opened, later) = (ObjectIdentifier(openedWindow), ObjectIdentifier(laterWindow))
        XCTAssertNil(appState.reportProblemModel(presentedIn: opened), "not claimed yet")
        appState.claimReportProblem(for: opened)
        appState.claimReportProblem(for: later)
        XCTAssertTrue(appState.reportProblemModel(presentedIn: opened) === model)
        XCTAssertNil(appState.reportProblemModel(presentedIn: later))
    }

    /// A second Report a Problem… fronts the window with the sheet, not
    /// merely the first main window.
    func testSecondOpenFrontsThePresentingWindow() throws {
        let appState = try makeAppState()
        let (first, presenting) = (mainWindow(), mainWindow())
        var fronted: [String] = []
        first.onFront = { fronted.append("first") }
        presenting.onFront = { fronted.append("presenting") }
        appState.reportProblem(windows: [presenting], activate: {}, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        fronted = []
        appState.reportProblem(windows: [first, presenting], activate: {}, runner: blockingRunner())
        XCTAssertEqual(fronted, ["presenting"])
    }

    /// A new report goes to the key main window, wherever it sits in the
    /// list (#2501).
    func testNewReportPicksTheKeyMainWindow() throws {
        let appState = try makeAppState()
        let (background, key) = (mainWindow(), mainWindow())
        key.key = true
        var fronted: [String] = []
        background.onFront = { fronted.append("background") }
        key.onFront = { fronted.append("key") }
        appState.reportProblem(windows: [background, key], activate: {}, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        XCTAssertEqual(fronted, ["key"])
        XCTAssertEqual(model.presentingWindow, ObjectIdentifier(key))
    }

    /// No key main window (Settings is key): the frontmost visible main
    /// window wins over a minimized one listed before it, which stays put.
    func testNewReportPrefersAVisibleWindowOverAMinimizedOne() throws {
        let appState = try makeAppState()
        let (minimized, front, behind) = (mainWindow(), mainWindow(), mainWindow())
        minimized.minimized = true
        var fronted: [String] = []
        minimized.onFront = { fronted.append("minimized") }
        front.onFront = { fronted.append("front") }
        behind.onFront = { fronted.append("behind") }
        appState.reportProblem(windows: [minimized, front, behind], activate: {}, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        XCTAssertEqual(fronted, ["front"], "the list is front-to-back: the first visible one")
        XCTAssertEqual(model.presentingWindow, ObjectIdentifier(front))
    }

    /// Only minimized main windows: one is restored and takes the sheet.
    func testNewReportRestoresAMinimizedWindowWhenNoneIsVisible() throws {
        let appState = try makeAppState()
        let minimized = mainWindow()
        minimized.minimized = true
        var opens = 0
        appState.openMainWindow = { opens += 1 }
        appState.reportProblem(windows: [minimized], activate: {}, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        XCTAssertEqual(opens, 0)
        XCTAssertEqual(model.presentingWindow, ObjectIdentifier(minimized))
    }

    /// The order rule on its own: key, then visible front-to-back, then
    /// minimized; non-main windows are left out.
    func testReportProblemWindowOrder() {
        let (minimized, visible, key) = (mainWindow(), mainWindow(), mainWindow())
        minimized.minimized = true
        key.key = true
        let settings = RecordingWindow(contentRect: .zero, styleMask: [.titled], backing: .buffered, defer: true)
        settings.key = true
        let ordered = AppState.reportProblemWindowOrder([settings, minimized, visible, key])
        XCTAssertEqual(ordered.map(ObjectIdentifier.init), [key, visible, minimized].map(ObjectIdentifier.init))
    }

    /// A dismissal that lands after the sheet was closed and reopened in the
    /// same window closes only the sheet it was made for.
    func testLateClearOfAnOldBindingKeepsTheReopenedSheet() throws {
        let appState = try makeAppState()
        appState.openMainWindow = {}
        let mainWindow = mainWindow()
        let window = ObjectIdentifier(mainWindow)
        appState.reportProblem(windows: [], activate: {}, runner: blockingRunner())
        appState.claimReportProblem(for: window)
        let old = try XCTUnwrap(appState.reportProblemModel)
        let oldBinding = ReportProblemSheetHost.presented(appState: appState, window: window)
        appState.closeReportProblem(old)
        appState.reportProblem(windows: [], activate: {}, runner: blockingRunner())
        appState.claimReportProblem(for: window)
        let reopened = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(reopened) }
        oldBinding.wrappedValue = nil
        XCTAssertTrue(appState.reportProblemModel === reopened)
        XCTAssertNotNil(reopened.collection)
        withExtendedLifetime(mainWindow) {}
    }

    /// The sheet's window closed before the sheet showed: the next Report a
    /// Problem… moves it to the window it fronts, or to the one it opens.
    func testSheetBoundToAClosedWindowMoves() throws {
        let appState = try makeAppState()
        let (closed, open) = (mainWindow(), mainWindow())
        var fronted: [String] = []
        open.onFront = { fronted.append("open") }
        appState.reportProblem(windows: [closed], activate: {}, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        XCTAssertEqual(model.presentingWindow, ObjectIdentifier(closed))

        appState.reportProblem(windows: [open], activate: {}, runner: blockingRunner())
        XCTAssertTrue(appState.reportProblemModel === model)
        XCTAssertEqual(model.presentingWindow, ObjectIdentifier(open))
        XCTAssertEqual(fronted, ["open"])

        // No window left: the one opened claims it.
        var opens = 0
        appState.openMainWindow = { opens += 1 }
        appState.reportProblem(windows: [], activate: {}, runner: blockingRunner())
        XCTAssertEqual(opens, 1)
        XCTAssertNil(model.presentingWindow)
        appState.claimReportProblem(for: ObjectIdentifier(closed))
        XCTAssertEqual(model.presentingWindow, ObjectIdentifier(closed))
    }

    /// The real host in a window that is never ordered in: it reads its
    /// window and claims the sheet `reportProblem()` opened a window for.
    func testHostedWindowClaimsTheSheet() throws {
        let appState = try makeAppState()
        appState.openMainWindow = {}
        appState.reportProblem(windows: [], activate: {}, runner: blockingRunner())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        XCTAssertNil(model.presentingWindow)

        let host = NSHostingView(rootView: Color.clear.modifier(ReportProblemSheetHost(appState: appState)))
        host.frame = NSRect(x: 0, y: 0, width: 600, height: 400)
        let window = NSWindow(contentRect: host.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        // The reader hands its window over on the next main-queue turn, and
        // the claim follows in that update: turn the run loop without waiting
        // (a count, never a clock) until it lands — one turn in practice.
        var turns = 0
        while model.presentingWindow == nil, turns < 1_000 {
            RunLoop.main.run(mode: .default, before: .distantPast)
            turns += 1
        }

        XCTAssertEqual(model.presentingWindow, ObjectIdentifier(window))
        XCTAssertTrue(appState.reportProblemModel(presentedIn: ObjectIdentifier(window)) === model)
    }

    // MARK: - Retry and the copy buttons

    /// The CLI was missing on the first run and is there on Retry: the
    /// runner is resolved again and the typed text stays.
    func testRetryFindsTheCLIInstalledAfterAMissingRun() async throws {
        let appState = try makeAppState()
        appState.openMainWindow = {}
        let runners = RunnerQueue([
            FakeCLIRunner(error: CLIRunnerError.binaryNotFound),
            FakeCLIRunner(stdout: answerJSON)
        ])
        appState.reportProblem(windows: [], activate: {}, runner: runners.next())
        let model = try XCTUnwrap(appState.reportProblemModel)
        defer { appState.closeReportProblem(model) }
        await model.collection?.value
        XCTAssertEqual(model.phase, .failed(.missing))
        model.text = "The sync stopped."
        model.retry()
        await model.collection?.value
        guard case .ready = model.phase else { return XCTFail("Retry found the CLI: \(model.phase)") }
        XCTAssertEqual(model.text, "The sync stopped.")
        XCTAssertTrue(runners.isEmpty)
    }

    /// Copy Link stays on screen after a failed Open but is disabled once
    /// the text is cleared, as its guard is.
    func testCopyLinkButtonFollowsItsGuard() async throws {
        let model = ReportProblemModel(
            runner: FakeCLIRunner(stdout: answerJSON), appVersion: "0.27.0", macOS: "15.5",
            iPhoneOn: false, openURL: { _ in false }, writePasteboard: { _ in true }
        )
        model.start()
        await model.collection?.value
        model.text = "The sync stopped."
        model.openIssue()
        let sheet = ReportProblemSheet(model: model) {}
        XCTAssertFalse(try sheet.inspect().find(button: ReportProblemCopy.copyLink).isDisabled())
        model.text = ""
        XCTAssertTrue(try sheet.inspect().find(button: ReportProblemCopy.copyLink).isDisabled())
    }
}

/// One line: the app decodes the last line of stdout.
private let answerJSON = Data((
    #"{"text":"Watchtower 0.27.0","version":"0.27.0","macos":"15.5","chip":"Apple M3","#
        + #""provider":"Claude","flavor":"default","sources":[],"partial":false}"#
).utf8)

/// Hands out one runner per lookup, in order, from any thread.
private final class RunnerQueue<Runner>: @unchecked Sendable {
    private let lock = NSLock()
    private var runners: [Runner]

    init(_ runners: [Runner]) { self.runners = runners }

    func next() -> Runner { lock.withLock { runners.removeFirst() } }
    var isEmpty: Bool { lock.withLock { runners.isEmpty } }
}

/// A runner that never answers until its task is cancelled. File scope, so
/// `reportProblem(runner:)`'s autoclosure captures no test case.
private func blockingRunner() -> FakeCLIRunner {
    let runner = FakeCLIRunner()
    runner.blockUntilCancelled = true
    return runner
}

/// Reports itself visible and records fronting, without a real window server.
private final class RecordingWindow: NSWindow {
    var onFront: () -> Void = {}
    var key = false
    var minimized = false
    override var isVisible: Bool { !minimized }
    override var isMiniaturized: Bool { minimized }
    override var isKeyWindow: Bool { key }
    override func deminiaturize(_ sender: Any?) {}
    override func makeKeyAndOrderFront(_ sender: Any?) { onFront() }
}
