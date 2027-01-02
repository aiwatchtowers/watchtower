import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The app over a temporary database, with its modules started.
@MainActor
struct ModuleInstall {
    let app: AppState
    let cli: FeaturesCLI
    let pool: DatabasePool
    private let path: String

    /// The database was just opened: only the removal marks are read. With
    /// `test` it is stopped and deleted when the test ends.
    static func opened(
        off: Set<String> = [],
        removed: Set<ModuleID> = [],
        policy: [String: Any] = [:],
        connected: ConnectedSources = .none,
        in test: XCTestCase? = nil,
        content: (Database) throws -> Void = { _ in }
    ) throws -> Self {
        let cli = FeaturesCLI(off: off)
        let app = AppState.isolated(featuresRunner: cli, managedPolicy: policy)
        app.managedPolicy.refresh()
        app.daemonControlOverride = FakeDaemon()
        let environment = FakeReadinessEnvironment()
        environment.connected = connected
        environment.disabledFeatureIDs = off
        app.readinessEnvironmentOverride = environment
        app.readinessCenter.tickSleep = { _ in try? await Task.sleep(for: .seconds(3600)) }
        app.wireFeatureVisibility()
        let (manager, path) = try TestDatabase.createDatabaseManager()
        let install = Self(app: app, cli: cli, pool: manager.dbPool, path: path)
        test?.addTeardownBlock { @MainActor in install.stop() }
        try manager.dbPool.write { db in
            for id in removed { _ = try ModuleStateQueries.remove(db, id, at: 50) }
            try content(db)
        }
        app.databaseManager = manager
        app.startModules(pool: manager.dbPool)
        return install
    }

    /// Everything read; `connected` is what the account tables would say.
    static func ready(
        off: Set<String> = [],
        removed: Set<ModuleID> = [],
        policy: [String: Any] = [:],
        connected: ConnectedSources = .none,
        in test: XCTestCase? = nil,
        content: (Database) throws -> Void = { _ in }
    ) async throws -> Self {
        let install = try opened(
            off: off, removed: removed, policy: policy, connected: connected, in: test, content: content)
        await install.readEverything(connected: connected)
        return install
    }

    func readEverything(connected: ConnectedSources = .none) async {
        await app.featureManager.load()
        await app.refreshConnectedSources()
        app.featureVisibility.connectedSources = connected
        app.readinessCenter.start(pool: pool)
        await untilObserved { app.modules.presence(.meetings) != .unknown }
    }

    /// What the readiness tick reports.
    func tick() async throws {
        await app.modules.outputsChanged(try await pool.read { try ModuleStateQueries.withOutput($0) })
    }

    /// Without the poll, whose first round reads the tab's lists whenever it
    /// gets its turn: a test reads them itself, so it knows what they hold.
    func addWorkbenches() throws -> WorkbenchesViewModel {
        app.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier())
        app.workbenchNotificationCenter?.stop()
        return try XCTUnwrap(app.workbenchesViewModel)
    }

    func addTerminal() async throws -> TerminalSession {
        try await pool.write {
            try TerminalSessionQueries.create($0, .init(projectID: nil, kind: .shell, title: "zsh", folderPath: "/tmp"))
        }
    }

    func stop() {
        app.homeCenter.endReading()
        app.readinessCenter.stop()
        app.modules.stop()
        app.workbenchesViewModel?.stop()
        app.workbenchNotificationCenter?.stop()
        TestDatabase.cleanup(path: path)
    }

    func isVisible(_ tab: SidebarDestination) -> Bool { fallback(from: tab) == nil }

    /// Where the main window goes when `tab` is the open one; nil: it stays.
    func fallback(from tab: SidebarDestination) -> SidebarDestination? {
        SidebarDestination.fallbackDestination(
            current: tab, disabled: app.featureVisibility.disabledFeatureIDs,
            connected: app.featureVisibility.connectedSources, modules: app.moduleTabs)
    }
}
