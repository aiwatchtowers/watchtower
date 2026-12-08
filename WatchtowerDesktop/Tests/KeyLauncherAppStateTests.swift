import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// A start form that stays up until `dismiss()` (no window); records what
/// the launcher asks of it.
@MainActor
private final class HoldingPresenter: StartFormPresenting {
    private(set) var model: StartFormModel?
    private(set) var bringForwards = 0
    private var closing: CheckedContinuation<Void, Never>?
    private var opened: CheckedContinuation<Void, Never>?

    func present(_ model: StartFormModel, submit: @escaping @MainActor ([String: StartFormValue]) async -> String?) async {
        self.model = model
        opened?.resume()
        opened = nil
        await withCheckedContinuation { closing = $0 }
    }

    /// Returns once a form is up.
    func waitUntilPresented() async {
        guard model == nil else { return }
        await withCheckedContinuation { opened = $0 }
    }

    func bringForward() {
        bringForwards += 1
    }

    func dismiss() {
        closing?.resume()
        closing = nil
    }
}

/// The key launcher as `AppState` wires it: the real start-form gate (D15)
/// and the re-read before a completed sequence runs.
@MainActor
final class KeyLauncherAppStateTests: XCTestCase {
    /// An onboarded app state over a test database, with `registrar` as its
    /// hotkey center, so the leader controller exists (no window).
    private func withAppState(
        _ registrar: FakeRegistrar,
        _ body: (AppState, DatabaseManager, LeaderHotKeyController) async throws -> Void
    ) async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "KeyLauncherAppStateTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        AppState.hotKeyRegistrar = registrar
        defer { AppState.hotKeyRegistrar = nil }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        let keys = try XCTUnwrap(appState.automationKeys)
        defer {
            keys.stop()
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }
        try await body(appState, manager, keys)
    }

    private static let form = StartFormSubject(
        id: 5, name: "ACME report", lead: "",
        inputs: [StartFormField(key: "project", label: "Project", type: .text)], mode: .run
    )

    /// Puts a start form up through the view model's run launcher; `dismiss` ends it.
    private func openForm(_ appState: AppState) async throws -> (HoldingPresenter, Task<Void, Never>) {
        let presenter = HoldingPresenter()
        let vm = try XCTUnwrap(appState.automationsViewModel)
        vm.launcher = AutomationRunLauncher(cli: AutomationsCLI(runner: FakeCLIRunner(stdout: Data())),
                                            presenter: presenter)
        let launcher = vm.launcher
        let run = Task { _ = try? await launcher.run(Self.form) }
        await presenter.waitUntilPresented()
        return (presenter, run)
    }

    /// D15 through the App's wiring: a leader press while a start form is
    /// up shows no launcher; the form comes forward with "Finish this form first".
    func testLeaderWhileFormOpenBringsTheFormForward() async throws {
        let registrar = FakeRegistrar()
        try await withAppState(registrar) { appState, _, keys in
            let launcher = FakeLauncher()
            keys.launcher = launcher
            let (presenter, run) = try await openForm(appState)

            registrar.press(.defaultLeader)

            XCTAssertTrue(launcher.shown.isEmpty, "no launcher over the form")
            XCTAssertEqual(presenter.bringForwards, 1)
            XCTAssertEqual(presenter.model?.notice, StartFormModel.finishFirstNotice)
            presenter.dismiss()
            await run.value
        }
    }

    /// The leader while both the launcher and a form are up closes the
    /// launcher; the form gate is not consulted.
    func testLeaderClosesLauncherWithoutTheGate() async throws {
        let registrar = FakeRegistrar()
        try await withAppState(registrar) { appState, _, keys in
            let launcher = FakeLauncher()
            launcher.isShown = true
            keys.launcher = launcher
            let (presenter, run) = try await openForm(appState)

            registrar.press(.defaultLeader)

            XCTAssertEqual(launcher.closes, 1)
            XCTAssertEqual(presenter.bringForwards, 0)
            XCTAssertNil(presenter.model?.notice)
            presenter.dismiss()
            await run.value
        }
    }

    /// A sequence completed after a run started (the launcher's rows are
    /// older) opens that run; nothing is started.
    func testCompletedSequenceReadsTheRowAgain() async throws {
        let registrar = FakeRegistrar()
        try await withAppState(registrar) { appState, manager, _ in
            let id = try await manager.dbPool.write { db in
                try TestDatabase.insertAutomation(db, slug: "report", name: "ACME report", triggerKind: "button",
                                                  triggerSpec: #"{"button":{"label":"Report"}}"#)
            }
            let runner = FakeCLIRunner(stdout: Data())
            let vm = try XCTUnwrap(appState.automationsViewModel)
            vm.launcher = AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: nil)
            appState.quickRunCenter?.reload()
            XCTAssertEqual(appState.quickRunCenter?.rows.first { $0.id == id }?.state, .runnable)
            _ = try await manager.dbPool.write { db in
                try TestDatabase.insertAutomationRun(db, automationID: id, status: "running", startedAt: "2026-12-08T09:00:00Z")
            }
            let alerts = TrayAutomationAlerts(confirmRun: { _ in false }, showRefusal: { _ in })

            await appState.runAutomationFromTray(id, origin: .keys, alerts: alerts)

            XCTAssertEqual(runner.invocations, [], "nothing started")
            XCTAssertEqual(vm.selectedID, id, "the running run is opened")
        }
    }
}
