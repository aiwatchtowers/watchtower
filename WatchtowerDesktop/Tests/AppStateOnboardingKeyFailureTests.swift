import Foundation
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// Onboarding's open (`openDatabaseForOnboarding`) meeting a key failure: the
/// database `workspace init` created cannot be unlocked. The key screen shows
/// in place of onboarding, with no raw text on the step, no daemon start and
/// no `onboarding_done`; Try Again resumes onboarding where it was.
@MainActor
final class AppStateOnboardingKeyFailureTests: XCTestCase {
    private var dbManager: DatabaseManager?
    private var dbPath: String?

    private static let failures: [DatabaseKeyFailure] = [
        .keyMissing, .wrongKey, .notThisBuild, .locked, .keychain(status: -25293), .sidecarCorrupt, .keyFileExposed
    ]
    /// Goals' Continue goes to Connect (and opens the database first).
    private static let toConnect = OnboardingRoute(goals: [.tasksAndJira])
    /// Goals' Continue is the last step: the finish runs.
    private static let toFinish = OnboardingRoute(goals: [.development])

    override func setUpWithError() throws {
        try super.setUpWithError()
        (dbManager, dbPath) = try TestDatabase.createDatabaseManager()
    }

    override func tearDown() async throws {
        await AppState.stopIsolatedSidebarCounts()
        if let dbPath { TestDatabase.cleanup(path: dbPath) }
    }

    private func makeAppState(_ opens: KeyOpenScript) -> (AppState, FakeDaemon) {
        let open: @Sendable () throws -> DatabaseManager = { try opens.open() }
        let appState = AppState.isolated(openDatabase: open)
        let daemon = FakeDaemon()
        appState.daemonControlOverride = daemon
        appState.needsOnboarding = true
        appState.onboarding.goTo(.purpose)
        return (appState, daemon)
    }

    private func screen(_ appState: AppState) -> NavigationRoot.Screen {
        NavigationRoot.screen(
            isLoading: false, ambiguousWorkspaces: appState.ambiguousWorkspaces,
            databaseKeyFailure: appState.databaseKeyFailure, needsOnboarding: appState.needsOnboarding
        )
    }

    func testGoalsContinueKeyFailureShowsKeyScreen() async throws {
        for failure in Self.failures {
            let (appState, daemon) = makeAppState(KeyOpenScript([.failure(failure)]))

            await appState.leaveOnboardingStep(.purpose, route: Self.toConnect) {}
            await appState.daemonStartChain?.value

            XCTAssertEqual(appState.databaseKeyFailure, failure)
            XCTAssertEqual(appState.databaseKeyFailureSource, .onboarding)
            XCTAssertNil(appState.onboardingStepError, "\(failure): no raw text")
            XCTAssertEqual(appState.onboarding.currentStep, .purpose, "\(failure): the step does not advance")
            XCTAssertEqual(screen(appState), .databaseKey)
            XCTAssertEqual(daemon.starts + daemon.restarts, 0, "\(failure)")
        }
    }

    func testFinishKeyFailureDoesNotMarkDoneOrStartDaemon() async throws {
        let (appState, daemon) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.locked)]))
        var retries = 0

        await appState.leaveOnboardingStep(.purpose, route: Self.toFinish) { retries += 1 }
        await appState.daemonStartChain?.value

        XCTAssertEqual(appState.databaseKeyFailure, .locked)
        XCTAssertNotEqual(appState.onboarding.currentStep, .complete, "not marked done")
        XCTAssertTrue(appState.needsOnboarding)
        XCTAssertNil(appState.onboardingStepError)
        XCTAssertEqual(retries, 0)
        XCTAssertEqual(daemon.starts + daemon.restarts, 0)
        XCTAssertFalse(appState.isFinishingOnboarding)

        // The finish's own start, called now, is refused too.
        appState.bringUpDaemonInBackground(startOnly: false)
        await appState.daemonStartChain?.value
        XCTAssertEqual(daemon.starts + daemon.restarts, 0)
    }

    /// The Connect step's retry shows `failure?.message` as "Could not open
    /// the database: …": a key failure gives it nothing.
    func testConnectRetryKeyFailureShowsNoRawText() async throws {
        let (appState, daemon) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.wrongKey)]))
        appState.onboarding.goTo(.connect)

        let failure = await appState.openDatabaseForOnboarding()
        await appState.daemonStartChain?.value

        XCTAssertEqual(failure, .key(.wrongKey))
        XCTAssertNil(failure?.message, "the Connect step's databaseError stays nil")
        XCTAssertEqual(appState.databaseKeyFailure, .wrongKey)
        XCTAssertEqual(screen(appState), .databaseKey)
        XCTAssertEqual(daemon.starts, 0)
    }

    func testOtherOpenErrorKeepsMessage() async throws {
        let error = CocoaError(.fileReadNoPermission)
        let (appState, _) = makeAppState(KeyOpenScript([.failure(error)]))

        await appState.leaveOnboardingStep(.purpose, route: Self.toConnect) {}

        XCTAssertEqual(appState.onboardingStepError, "Could not open the database: \(error.localizedDescription)")
        XCTAssertNil(appState.databaseKeyFailure)
        XCTAssertEqual(screen(appState), .onboarding)
        let retry = await appState.openDatabaseForOnboarding()
        XCTAssertEqual(retry?.message, error.localizedDescription, "the Connect step's text")
    }

    func testKeyFailureThenTryAgainResumesOnboarding() async throws {
        let manager = try XCTUnwrap(dbManager)
        let (appState, daemon) = makeAppState(KeyOpenScript([.failure(DatabaseKeyFailure.locked), .success(manager)]))
        await appState.leaveOnboardingStep(.purpose, route: Self.toConnect) {}
        XCTAssertEqual(screen(appState), .databaseKey)

        await appState.retryDatabaseKeyOpen()
        await appState.daemonStartChain?.value

        XCTAssertNil(appState.databaseKeyFailure)
        XCTAssertNotNil(appState.databaseManager)
        XCTAssertEqual(screen(appState), .onboarding)
        XCTAssertEqual(appState.onboarding.currentStep, .purpose, "the same step")
        XCTAssertEqual(daemon.startNoSync, [true], "the daemon starts once, without sync")
    }
}
