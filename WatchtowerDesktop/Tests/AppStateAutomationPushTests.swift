import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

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
        appState.ownerConfirmIsUp()
        XCTAssertTrue(center.isStarted)
    }

    /// The other order: a first run's wiring comes before the center.
    func testACenterBuiltAfterTheSocketStartsAtOnce() throws {
        appState.featureVisibility.isLoaded = true
        appState.ownerConfirmIsUp()
        appState.initAutomations(dbPool: pool)
        XCTAssertTrue(try XCTUnwrap(appState.automationPushCenter).isStarted)
    }

    /// A quit during the launch: what the launch still builds starts no
    /// child, for nobody would wait for it.
    func testNoCenterStartsOnceTheAppStopsForGood() async throws {
        appState.featureVisibility.isLoaded = true
        await appState.beginStopForGood()
        appState.initAutomations(dbPool: pool)
        appState.ownerConfirmIsUp()
        let center = try XCTUnwrap(appState.automationPushCenter)
        XCTAssertFalse(center.isStarted)
        XCTAssertFalse(runner.invocations.contains { $0.prefix(2) == ["automations", "push"] })

        // The wipe did not happen: the app goes on.
        await appState.releaseStopForGood()
        XCTAssertTrue(center.isStarted)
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
            XCTAssertEqual(vm.pendingPushRequest, AutomationPushRequest(path: "/w/acme/6.md", automationID: 6, place: wanted))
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
