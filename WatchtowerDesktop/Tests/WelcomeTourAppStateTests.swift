import Foundation
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The welcome tour's show rule on `AppState`: auto-show, Help, close, and
/// how it and the other launch prompts (What's New, the background AI
/// consent sheet) wait for each other without either waiting forever.
@MainActor
final class WelcomeTourAppStateTests: XCTestCase {
    /// An isolated AppState past onboarding, with a throwaway config.yaml
    /// (`config` nil: none, so the consent answer is due) and its own
    /// update defaults; What's New not settled until a pass runs.
    private func appState(config: String? = "ai: {model: m, background_runs: allowed}\n") throws -> AppState {
        ProviderCatalogFixture.seedShared()
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-tour-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let path = dir.appendingPathComponent("config.yaml").path
        if let config { try config.write(toFile: path, atomically: true, encoding: .utf8) }
        let state = AppState.isolated()
        state.sharedConfig = ConfigService(configPath: path)
        state.onboarding.goTo(.complete)
        state.needsOnboarding = false
        let suite = "WelcomeTourAppStateTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { defaults.removePersistentDomain(forName: suite) }
        state.welcomeTourDefaults = defaults
        state.updateService.buildFlavor = ""
        state.updateService.defaults = defaults
        state.updateService.isBusy = { false }
        return state
    }

    private func dismissedFlag(_ state: AppState) -> Bool {
        state.welcomeTourDefaults.bool(forKey: WelcomeTourPresenter.dismissedKey)
    }

    /// Release notes for 1.1.0 are due (last launched 1.0.0); `presented`
    /// counts the update window's openings.
    private func releaseNotesDue(_ state: AppState, presented: @escaping () -> Void) {
        state.welcomeTourDefaults.set("1.0.0", forKey: "lastLaunchedAppVersion")
        state.updateService.fetchInstalledNotes = { _ in "## New" }
        state.updateService.presentUpdateWindow = {
            presented()
            return true
        }
    }

    private func settleWhatsNew(_ state: AppState) async {
        state.updateService.fetchInstalledNotes = { _ in nil }
        await state.updateService.showWhatsNewIfUpdated(currentVersion: "1.0.0")
    }

    func testAutoShowsOnceSettledAndNotAfterClose() async throws {
        let state = try appState()
        state.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(state.isWelcomeTourShown, "What's New may still open")
        await settleWhatsNew(state)
        state.evaluateWelcomeTourAutoShow()
        XCTAssertTrue(state.isWelcomeTourShown)
        state.closeWelcomeTour(dontShowAgain: false)
        state.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(state.isWelcomeTourShown, "closed for this launch")
        XCTAssertFalse(dismissedFlag(state))
    }

    func testHelpOpensEvenWhenDismissed() throws {
        let state = try appState()
        state.welcomeTourDefaults.set(true, forKey: WelcomeTourPresenter.dismissedKey)
        state.openWelcomeTour()
        XCTAssertTrue(state.isWelcomeTourShown)
        XCTAssertTrue(dismissedFlag(state))
    }

    func testCloseDoesNotSetFlagDontShowAgainDoes() throws {
        let state = try appState()
        state.openWelcomeTour()
        state.closeWelcomeTour(dontShowAgain: false)
        XCTAssertFalse(state.isWelcomeTourShown)
        XCTAssertFalse(dismissedFlag(state))
        state.openWelcomeTour()
        state.closeWelcomeTour(dontShowAgain: true)
        XCTAssertFalse(state.isWelcomeTourShown)
        XCTAssertTrue(dismissedFlag(state))
    }

    func testTourDoesNotReplaceMainScreen() throws {
        let state = try appState()
        state.openWelcomeTour()
        XCTAssertTrue(state.isWelcomeTourShown)
        XCTAssertEqual(NavigationRoot.screen(isLoading: false, ambiguousWorkspaces: [], databaseKeyFailure: nil, needsOnboarding: false), .main)
    }

    func testCommandsOffWhileTourShown() throws {
        let state = try appState()
        XCTAssertTrue(state.mainCommandsEnabled)
        state.openWelcomeTour()
        XCTAssertFalse(state.mainCommandsEnabled)
        state.closeWelcomeTour(dontShowAgain: false)
        XCTAssertTrue(state.mainCommandsEnabled)
    }

    func testAskWatchtowerAndNavLinksWaitWhileTourShown() throws {
        let state = try appState()
        state.selectedDestination = .home
        state.openWelcomeTour()
        state.askWatchtower()
        XCTAssertFalse(state.isHelpChatShown)
        state.openNavLink(try XCTUnwrap(URL(string: "watchtower-nav://inbox")))
        XCTAssertEqual(state.selectedDestination, .home)
    }

    func testOpenModuleFromTourClosesThenNavigates() throws {
        let state = try appState()
        state.selectedDestination = .home
        state.openWelcomeTour()
        state.openModuleFromTour("inbox", opens: "inbox")
        XCTAssertFalse(state.isWelcomeTourShown)
        XCTAssertFalse(dismissedFlag(state))
        XCTAssertEqual(state.selectedDestination, .inbox)
        state.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(state.isWelcomeTourShown, "closed for this launch")
    }

    func testWhatsNewWaitsWhileTourShown() async throws {
        let state = try appState()
        var presented = 0
        releaseNotesDue(state) { presented += 1 }
        state.openWelcomeTour()
        await state.updateService.showWhatsNewIfUpdated(currentVersion: "1.1.0")
        XCTAssertEqual(presented, 0, "never over the tour")
        XCTAssertNil(state.updateService.installedRelease)
        XCTAssertFalse(state.updateService.isWhatsNewSettled, "a window is still to come")

        state.closeWelcomeTour(dontShowAgain: false)
        for _ in 0..<200 where presented == 0 { await Task.yield() }
        XCTAssertEqual(presented, 1)
        XCTAssertEqual(state.updateService.installedRelease?.version, "1.1.0")
    }

    func testConsentWaitsWhileTourShown() async throws {
        let state = try appState(config: nil)
        await settleWhatsNew(state)
        state.openWelcomeTour()
        state.syncBackgroundAIConsentSheet()
        XCTAssertFalse(state.isBackgroundAIConsentPresented, "never over the tour")
        state.closeWelcomeTour(dontShowAgain: false)
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .upgrade)
    }

    func testHelpDoesNotCoverAnOpenConsentSheet() async throws {
        let state = try appState(config: nil)
        await settleWhatsNew(state)
        state.syncBackgroundAIConsentSheet()
        XCTAssertTrue(state.isBackgroundAIConsentPresented)
        state.openWelcomeTour()
        XCTAssertFalse(state.isWelcomeTourShown)
    }

    /// A sheet or alert from inside the main screen (attached to the main
    /// window) holds both Help and auto-show; once it is gone the tour
    /// can open.
    func testTourWaitsForASheetOnTheMainWindow() async throws {
        let state = try appState()
        await settleWhatsNew(state)
        var sheet = true
        state.mainWindowHasSheet = { sheet }
        XCTAssertFalse(state.canOpenWelcomeTour)
        state.openWelcomeTour()
        XCTAssertFalse(state.isWelcomeTourShown, "Help does not cover the sheet")
        state.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(state.isWelcomeTourShown, "nor does auto-show")

        sheet = false
        state.evaluateWelcomeTourAutoShow() // the sheet's end re-runs it
        XCTAssertTrue(state.isWelcomeTourShown)
    }

    /// A revoked, unanswered Google auth makes the calendar reconnect popup
    /// due; the view model reads it from the database on its own load.
    private func calendarReconnectDue(_ state: AppState) async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        try await manager.dbPool.write { db in
            _ = try TestDatabase.insertGoogleAccount(
                db, email: "owner@example.com", calendarEnabled: true, status: "revoked",
                createdAt: ISO8601DateFormatter().string(from: Date()))
        }
        // Never this Mac's answered-revocation key.
        state.initCalendar(dbPool: manager.dbPool, defaults: state.welcomeTourDefaults)
        let calendar = try XCTUnwrap(state.calendarViewModel)
        addTeardownBlock { await calendar.stopObserving() }
        let deadline = Date().addingTimeInterval(60)
        while !calendar.reconnectDue, Date() < deadline { try await Task.sleep(for: .milliseconds(50)) }
        XCTAssertTrue(calendar.reconnectDue)
    }

    func testCalendarReconnectWaitsWhileTourShown() async throws {
        let state = try appState()
        state.openWelcomeTour()
        try await calendarReconnectDue(state)
        XCTAssertFalse(state.showsCalendarReconnect, "never over the tour")
        state.closeWelcomeTour(dontShowAgain: false)
        XCTAssertTrue(state.showsCalendarReconnect)
    }

    /// Later or Reconnect answers this revocation: the popup goes, the
    /// tour may open, and a later launch does not ask again.
    func testAnsweringTheReconnectPopupLetsTheTourOpen() async throws {
        let state = try appState()
        await settleWhatsNew(state)
        try await calendarReconnectDue(state)
        let calendar = try XCTUnwrap(state.calendarViewModel)
        calendar.dismissReconnect()
        XCTAssertFalse(calendar.reconnectDue)
        XCTAssertFalse(state.showsCalendarReconnect)
        XCTAssertTrue(state.canOpenWelcomeTour)
        state.evaluateWelcomeTourAutoShow()
        XCTAssertTrue(state.isWelcomeTourShown)
        XCTAssertEqual(
            state.welcomeTourDefaults.string(forKey: "dismissedCalendarAuthAt"),
            calendar.authState?.updatedAt,
            "kept for later launches"
        )
    }

    func testTourDoesNotAutoShowOverCalendarReconnect() async throws {
        let state = try appState()
        await settleWhatsNew(state)
        try await calendarReconnectDue(state)
        XCTAssertTrue(state.showsCalendarReconnect)
        state.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(state.isWelcomeTourShown)
        state.openWelcomeTour()
        XCTAssertFalse(state.isWelcomeTourShown, "Help does not cover it either")
    }

    /// A notes fetch that waits until the test lets it return.
    private final class FetchGate: @unchecked Sendable {
        var continuation: CheckedContinuation<String?, Never>?
    }

    /// A What's New pass that already settled, then a later one held by the
    /// tour: after the tour closes, consent waits through the re-run's fetch
    /// and comes up once the re-run returns with nothing to show.
    func testConsentAfterAHeldRerunThatShowsNothing() async throws {
        let state = try appState(config: nil)
        state.welcomeTourDefaults.set("1.0.0", forKey: "lastLaunchedAppVersion")
        state.updateService.presentUpdateWindow = { true }
        state.updateService.fetchInstalledNotes = { _ in nil } // offline: settles, retried later
        await state.updateService.showWhatsNewIfUpdated(currentVersion: "1.1.0")
        XCTAssertTrue(state.updateService.isWhatsNewSettled)

        state.openWelcomeTour()
        state.updateService.fetchInstalledNotes = { _ in "## New" }
        await state.updateService.showWhatsNewIfUpdated(currentVersion: "1.1.0") // the periodic retry
        XCTAssertEqual(state.updateService.heldWhatsNewVersion, "1.1.0")
        XCTAssertTrue(state.backgroundAIReleaseNotesPending)

        let gate = FetchGate()
        state.updateService.fetchInstalledNotes = { _ in
            await withCheckedContinuation { gate.continuation = $0 }
        }
        state.closeWelcomeTour(dontShowAgain: false)
        XCTAssertFalse(state.isBackgroundAIConsentPresented, "the held notes come first")
        let deadline = Date().addingTimeInterval(60)
        while gate.continuation == nil, Date() < deadline { try await Task.sleep(for: .milliseconds(20)) }
        XCTAssertNotNil(gate.continuation, "the re-run is fetching")
        state.syncBackgroundAIConsentSheet()
        XCTAssertFalse(state.isBackgroundAIConsentPresented, "not during the re-run's fetch")
        XCTAssertTrue(state.backgroundAIReleaseNotesPending)

        gate.continuation?.resume(returning: nil) // offline again: no window
        while state.updateService.heldWhatsNewVersion != nil, Date() < deadline {
            try await Task.sleep(for: .milliseconds(20))
        }
        XCTAssertNil(state.updateService.heldWhatsNewVersion)
        XCTAssertFalse(state.backgroundAIReleaseNotesPending, "the presenter's input changes, so it re-checks")
        state.syncBackgroundAIConsentSheet()
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .upgrade)
    }

    func testHelpMidWorkKeepsSelection() throws {
        let state = try appState()
        state.selectedDestination = .workbench
        state.openWelcomeTour()
        state.closeWelcomeTour(dontShowAgain: false)
        XCTAssertEqual(state.selectedDestination, .workbench)
    }

    /// The two waits never lock each other: What's New pending holds the
    /// tour; once it closes the tour opens; consent falling due meanwhile
    /// waits for the tour, and shows once the tour closes.
    func testLaunchPromptsTakeTurnsWithoutDeadlock() async throws {
        let state = try appState()
        var presented = 0
        releaseNotesDue(state) { presented += 1 }

        state.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(state.isWelcomeTourShown, "What's New pass not returned yet")
        await state.updateService.showWhatsNewIfUpdated(currentVersion: "1.1.0")
        XCTAssertEqual(presented, 1)
        state.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(state.isWelcomeTourShown, "never over the release notes window")

        state.updateService.dismissInstalledRelease()
        state.evaluateWelcomeTourAutoShow()
        XCTAssertTrue(state.isWelcomeTourShown)

        // The answer falls due while the tour is up (written outside the app).
        try ConfigFileLock.withLock(configPath: state.sharedConfig.connectionConfigPath) { token in
            try ConfigFileWriter.writeConfigFile("ai: {model: m}\n", configPath: state.sharedConfig.connectionConfigPath, token: token)
        }
        state.reloadBackgroundAI()
        XCTAssertTrue(state.backgroundAI.prompt)
        state.syncBackgroundAIConsentSheet()
        XCTAssertFalse(state.isBackgroundAIConsentPresented, "consent waits for the tour")
        state.evaluateWelcomeTourAutoShow()
        XCTAssertTrue(state.isWelcomeTourShown, "the shown tour stays")

        state.closeWelcomeTour(dontShowAgain: false)
        XCTAssertEqual(state.backgroundAIConsentSheet.opened, .upgrade)
        state.evaluateWelcomeTourAutoShow()
        XCTAssertFalse(state.isWelcomeTourShown)
    }

    // MARK: - The tour screen's modules

    private static let dataFolder = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .appendingPathComponent("Sources/WelcomeTourWeb/data")

    func testHiddenModulesCarryTheirReasons() throws {
        let state = try appState()
        let modules = try WelcomeTourData.load(from: Self.dataFolder).modules
        state.featureVisibility.disabledFeatureIDs = ["memory"]
        state.featureVisibility.connectedSources = ConnectedSources(slack: true)
        let hidden = Dictionary(uniqueKeysWithValues: state.welcomeTourHiddenModules(modules).map { ($0.id, $0.reason) })
        XCTAssertEqual(hidden["people-memory"], "Turned off in Settings → Features.")
        XCTAssertNil(hidden["meetings"], "Meetings needs no calendar")
        XCTAssertNil(hidden["inbox"])
        XCTAssertNil(hidden["your-day"], "an Inbox nav host shows with the Inbox")
        XCTAssertNil(hidden["iphone"], "no screen of its own: neither hidden nor openable")
        XCTAssertEqual(Set(hidden.keys), ["people-memory"])
    }

    func testNothingHiddenWhenEverythingIsOn() throws {
        let state = try appState()
        let modules = try WelcomeTourData.load(from: Self.dataFolder).modules
        state.featureVisibility.disabledFeatureIDs = []
        state.featureVisibility.connectedSources = .all
        XCTAssertEqual(state.welcomeTourHiddenModules(modules), [])
    }

    func testOpenTourModuleOpensOnlyAVisibleScreen() throws {
        let state = try appState()
        let modules = try WelcomeTourData.load(from: Self.dataFolder).modules
        state.featureVisibility.disabledFeatureIDs = ["memory"]
        state.featureVisibility.connectedSources = ConnectedSources(slack: true)
        state.selectedDestination = .home

        state.openWelcomeTour()
        state.openTourModule("people-memory", in: modules)
        XCTAssertTrue(state.isWelcomeTourShown, "a hidden module's screen does not open")
        state.openTourModule("iphone", in: modules)
        XCTAssertTrue(state.isWelcomeTourShown, "no screen of its own")
        state.openTourModule("no-such-module", in: modules)
        XCTAssertTrue(state.isWelcomeTourShown)
        XCTAssertEqual(state.selectedDestination, .home)

        state.openTourModule("people", in: modules)
        XCTAssertFalse(state.isWelcomeTourShown)
        XCTAssertEqual(state.selectedDestination, .people)
    }

    func testModuleWithoutItsSourceIsHiddenAndDoesNotOpen() throws {
        let state = try appState()
        let modules = try WelcomeTourData.load(from: Self.dataFolder).modules
        state.featureVisibility.disabledFeatureIDs = []
        state.featureVisibility.connectedSources = .none
        state.selectedDestination = .home
        let hidden = Dictionary(uniqueKeysWithValues: state.welcomeTourHiddenModules(modules).map { ($0.id, $0.reason) })
        XCTAssertEqual(hidden["catch-up"], "Shows up once you connect any source.")

        state.openWelcomeTour()
        state.openTourModule("catch-up", in: modules)
        XCTAssertTrue(state.isWelcomeTourShown, "a hidden module's screen does not open")
        XCTAssertEqual(state.selectedDestination, .home)
    }

    func testTourOpensMeetingsWithoutACalendar() throws {
        let state = try appState()
        let modules = try WelcomeTourData.load(from: Self.dataFolder).modules
        state.featureVisibility.connectedSources = .none
        state.selectedDestination = .home
        XCTAssertFalse(state.welcomeTourHiddenModules(modules).map(\.id).contains("meetings"))

        state.openWelcomeTour()
        state.openTourModule("meetings", in: modules)
        XCTAssertFalse(state.isWelcomeTourShown)
        XCTAssertEqual(state.selectedDestination, .calendar)
    }
}
