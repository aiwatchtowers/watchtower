import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Go whose pushes end when the gate opens, asked to stop or not.
private final class HeldPush: CLIRunnerProtocol, @unchecked Sendable {
    let gate = AsyncGate()
    private let lock = NSLock()
    private var count = 0
    var pushes: Int { lock.withLock { count } }

    func run(args: [String]) async throws -> Data {
        if args.prefix(2) == ["automations", "push"] {
            lock.withLock { count += 1 }
            await gate.wait()
        }
        return Data(#"{"busy":false,"results":[],"recipes":[]}"#.utf8)
    }
}

/// The app's side of `AutomationPushCenter`: when it starts it, and where a
/// click on an "Automation not pushed" notice goes. No process is spawned.
@MainActor
final class AppStateAutomationPushTests: XCTestCase {
    private var pool: DatabasePool!
    private var dbPath = ""
    private var workbenchID: Int64 = 0
    private var appState: AppState!
    private let runner = FakeCLIRunner(stdout: Data(#"{"busy":false,"results":[],"recipes":[]}"#.utf8))

    override func setUp() async throws {
        try await super.setUp()
        (pool, dbPath) = try TestDatabase.createPool()
        workbenchID = try await pool.write { try TestDatabase.insertWorkbench($0) }
        appState = AppState.isolated()
        appState.automationsRunnerOverride = runner
        appState.terminalCenter.makeProcess = { FakeTerminalSession() }
    }

    override func tearDown() async throws {
        await appState.automationPushCenter?.stopForQuit()
        appState.automationsViewModel?.stop()
        appState.automationSessionCenter?.stop()
        appState.sessionReportCenter?.stop()
        appState.sessionAgentStateCenter?.stop()
        appState.workbenchNotificationCenter?.stop()
        appState.workbenchesViewModel?.stop()
        appState.ownerPresenceCenter?.stop()
        appState = nil
        pool = nil
        TestDatabase.cleanup(path: dbPath)
        try await super.tearDown()
    }

    private func initWorkbenches() {
        appState.initWorkbenches(dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
                                 sessionNotifier: RecordingSessionNotifier())
    }

    private func target(_ place: AutomationPushPlace, _ automationID: Int64 = 6) -> AutomationPushTarget {
        AutomationPushTarget(place: place, path: "/w/acme/\(automationID).md", automationID: automationID,
                             workbenchID: workbenchID)
    }

    // MARK: - The start and the quit

    /// The launch run needs the owner-confirm socket, or Go refuses it.
    func testTheCenterStartsAfterTheOwnerConfirmSocket() throws {
        appState.featureVisibility.isLoaded = true
        appState.initAutomations(dbPool: pool)
        let center = try XCTUnwrap(appState.automationPushCenter)
        XCTAssertFalse(center.isStarted, "the socket is not there yet")
        appState.syncAutomationSessionCenter() // the features loaded meanwhile
        XCTAssertFalse(center.isStarted)
        appState.ownerConfirmTried(served: true)
        XCTAssertTrue(center.isStarted)
    }

    /// The other order: a first run's wiring comes before the center.
    func testACenterBuiltAfterTheSocketStartsAtOnce() throws {
        appState.featureVisibility.isLoaded = true
        appState.ownerConfirmTried(served: true)
        appState.initAutomations(dbPool: pool)
        XCTAssertTrue(try XCTUnwrap(appState.automationPushCenter).isStarted)
    }

    /// A quit during the launch: what the launch still builds starts no
    /// child, for nobody would wait for it.
    func testNoCenterStartsOnceTheAppStopsForGood() async throws {
        appState.featureVisibility.isLoaded = true
        await appState.beginStopForGood()
        appState.initAutomations(dbPool: pool)
        appState.ownerConfirmTried(served: true)
        let center = try XCTUnwrap(appState.automationPushCenter)
        XCTAssertFalse(center.isStarted)
        XCTAssertFalse(runner.invocations.contains { $0.prefix(2) == ["automations", "push"] })

        // The wipe did not happen: the app goes on.
        await appState.releaseStopForGood()
        XCTAssertTrue(center.isStarted)
    }

    /// A second copy of the app: the first one serves the socket and would be
    /// asked to confirm this one's pushes.
    func testNoCenterStartsWithoutItsOwnConfirmSocket() async throws {
        appState.featureVisibility.isLoaded = true
        appState.initAutomations(dbPool: pool)
        let center = try XCTUnwrap(appState.automationPushCenter)
        XCTAssertNil(center.lastError, "not tried yet")
        appState.ownerConfirmTried(served: false)
        XCTAssertFalse(center.isStarted)
        XCTAssertEqual(center.lastError, AutomationPushCenter.confirmNotServed)
        // A press answers with the same reason, not with "stopping or starting".
        let recorded = await center.resolve("/w/acme/6.md", .restore)
        XCTAssertFalse(recorded)
        await center.tryAgain("/w/acme/6.md")
        XCTAssertEqual(center.lastError, AutomationPushCenter.confirmNotServed)
        XCTAssertFalse(runner.invocations.contains { $0.first == "automations" && $0.dropFirst().first?.hasPrefix("push") == true })
    }

    func testASocketThatDoesNotStartIsNotServed() {
        let tooLong = "/" + String(repeating: "x", count: 200) + "/watchtower.db"
        XCTAssertFalse(appState.startOwnerConfirm(databasePath: tooLong))
        XCTAssertFalse(appState.startOwnerConfirm(databasePath: tooLong), "a second window's wiring hears the same")
    }

    // MARK: - The full reset

    /// The reset takes the data away only when no push works any more, and
    /// stops the daemon after it, as the quit does.
    func testTheResetWaitsForAPushUnderWay() async throws {
        let go = HeldPush(), daemon = FakeDaemon()
        let center = try startedCenter(go, daemon)
        await untilObserved { center.isPushing }
        var removed = false
        let reset = Task { await appState.stopDaemonAndRemoveEverything { removed = true } }
        let asked = await metWithinTurns { !center.isStarted }
        XCTAssertTrue(asked, "the push was asked to stop")
        for _ in 0..<1000 { await Task.yield() }
        XCTAssertFalse(removed, "the child still works")
        XCTAssertEqual(daemon.stops, 0)
        go.gate.release()
        let done = await reset.value
        XCTAssertTrue(done)
        XCTAssertTrue(removed)
        XCTAssertEqual(daemon.stops, 1)
        appState.syncAutomationPushCenter()
        XCTAssertFalse(center.isStarted, "nothing starts on a wiped workspace")
    }

    /// The daemon did not stop, nothing was removed: the pushes come back.
    func testAResetThatIsGivenUpBringsTheCenterBack() async throws {
        let go = HeldPush(), daemon = FakeDaemon()
        daemon.stopTimesOut = true
        go.gate.release()
        let center = try startedCenter(go, daemon)
        let launched = await metWithinTurns { go.pushes == 1 && !center.isPushing }
        XCTAssertTrue(launched)
        let done = await appState.stopDaemonAndRemoveEverything { XCTFail("nothing may be removed") }
        XCTAssertFalse(done)
        XCTAssertTrue(center.isStarted)
        let again = await metWithinTurns { go.pushes == 2 }
        XCTAssertTrue(again, "a start of its own, with its launch run")
    }

    private func startedCenter(_ go: HeldPush, _ daemon: FakeDaemon) throws -> AutomationPushCenter {
        daemon.running = true
        appState.daemonControlOverride = daemon
        appState.chatShutdownCLI = {}
        appState.automationsRunnerOverride = go
        appState.featureVisibility.isLoaded = true
        appState.initAutomations(dbPool: pool)
        appState.ownerConfirmTried(served: true)
        let center = try XCTUnwrap(appState.automationPushCenter)
        XCTAssertTrue(center.isStarted)
        return center
    }

    /// The window's visibility reaches the page's own reads.
    func testAHiddenWindowStopsThePagesReads() async throws {
        appState.featureVisibility.isLoaded = true
        appState.initAutomations(dbPool: pool)
        let center = try XCTUnwrap(appState.automationPushCenter)
        center.setPageVisible(true)
        appState.applyUIVisibility(false)
        XCTAssertFalse(center.readsForThePage)
        appState.applyUIVisibility(true)
        XCTAssertTrue(center.readsForThePage)
    }

    // MARK: - A click before the models exist (ruling R5)

    func testAnEarlyCardOrCompareClickWaitsForTheAutomations() throws {
        for (place, wanted) in [(AutomationPushPlace.card, AutomationPushRequest.Place.card), (.compare, .compare)] {
            let appState = AppState.isolated()
            appState.automationsRunnerOverride = runner
            appState.openAutomationPush(target(place))
            XCTAssertEqual(appState.selectedDestination, .automations)
            appState.initAutomations(dbPool: pool)
            let vm = try XCTUnwrap(appState.automationsViewModel)
            defer { vm.stop() }
            XCTAssertEqual(vm.pendingPushRequest, AutomationPushRequest(path: "/w/acme/6.md", automationID: 6, workbenchID: 1, place: wanted))
        }
    }

    func testAnEarlyProjectSetupClickWaitsForTheWorkbenches() throws {
        appState.openAutomationPush(target(.projectSetup))
        XCTAssertEqual(appState.selectedDestination, .workbench)
        initWorkbenches()
        let vm = try XCTUnwrap(appState.workbenchesViewModel)
        XCTAssertEqual(vm.selectedWorkbenchID, workbenchID)
        XCTAssertTrue(vm.projectSetupScreens.contains(workbenchID))

        // Once: wiring built again opens nothing by itself.
        vm.stop()
        initWorkbenches()
        XCTAssertEqual(appState.workbenchesViewModel?.projectSetupScreens, [])
    }

    func testTheNewestOfTwoEarlyClicksWins() throws {
        appState.openAutomationPush(target(.projectSetup))
        appState.openAutomationPush(target(.compare, 6))
        appState.openAutomationPush(target(.card, 7))
        appState.initAutomations(dbPool: pool)
        initWorkbenches()
        XCTAssertEqual(appState.automationsViewModel?.pendingPushRequest?.automationID, 7)
        XCTAssertEqual(appState.workbenchesViewModel?.projectSetupScreens, [])
    }

    /// A click that could be handed over at once forgets an earlier one.
    func testALaterClickThatOpensAtOnceForgetsTheEarlierOne() throws {
        appState.initAutomations(dbPool: pool)
        appState.openAutomationPush(target(.projectSetup))
        appState.openAutomationPush(target(.card))
        XCTAssertEqual(appState.automationsViewModel?.pendingPushRequest?.automationID, 6)
        initWorkbenches()
        XCTAssertEqual(appState.workbenchesViewModel?.projectSetupScreens, [])
    }
}
