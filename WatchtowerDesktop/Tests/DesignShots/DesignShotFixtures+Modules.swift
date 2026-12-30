import DesignKit
import GRDB
import SwiftUI
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// Modules on Home, in the menu, in Settings and in their tabs, against
/// docs/design/mockups/quiet-start-modules: the shot's number is the
/// mockup's. The real views over a real store and a temporary database.
@MainActor
enum ModulesShotFixtures {
    private static var apps: [AppState] = []
    private static var paths: [String] = []
    private static var suites: [String] = []

    static func cleanUp() {
        for app in apps {
            app.readinessCenter.stop()
            app.modules.stop()
            app.workbenchesViewModel?.stop()
            app.workbenchNotificationCenter?.stop()
        }
        apps = []
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        suites.forEach { UserDefaults().removePersistentDomain(forName: $0) }
        suites = []
    }

    static let shots: [DesignShot] = [
        DesignShot(name: "modules-1-home-nothing-set-up", prepare: { try await freshHome() }, size: window),
        DesignShot(name: "modules-1-home-narrow", prepare: { try await freshHome() }, size: NSSize(width: 880, height: 800)),
        DesignShot(name: "modules-2-home-part-set-up", prepare: { try await partHome() }, size: window),
        DesignShot(name: "modules-3-home-unfolded", prepare: { try await freshHome(isUnfolded: true) }, size: NSSize(width: 1200, height: 1050)),
        DesignShot(name: "modules-4-home-everything-set-up", prepare: { try await fullHome() }, size: window),
        DesignShot(name: "modules-5-home-getting-ready", prepare: { try await gettingReadyHome() }, size: window),
        DesignShot(name: "modules-6-menu-never-used", prepare: { try await menu(removed: [], hidden: []) }, size: menuSize),
        DesignShot(name: "modules-6-menu-hidden-closed", prepare: { try await menu(isHiddenOpen: false) }, size: menuSize),
        DesignShot(name: "modules-6-menu-hidden-open", prepare: { try await menu() }, size: menuSize),
        DesignShot(name: "modules-6-menu-hidden-failed", prepare: { try await menu(failing: .people) }, size: menuSize),
        // A window 600 pt high, less its status bar.
        DesignShot(name: "modules-6-menu-smallest-window", prepare: { try await menu() }, size: NSSize(width: 180, height: 575)),
        DesignShot(name: "modules-6-menu-icons", prepare: { try await menu(folded: true) }, size: NSSize(width: 52, height: 700)),
        DesignShot(name: "modules-7-settings-removed", prepare: { try await settings() }, size: NSSize(width: 620, height: 240)),
        DesignShot(name: "modules-8-workbench-terminal", prepare: { try await workbench() }, size: window),
        DesignShot(name: "modules-9-memory-first-pages", prepare: { try await memory() }, size: window),
        DesignShot(name: "modules-9-people-short-cards", prepare: { try await people() }, size: window),
        DesignShot(name: "modules-9-digests-removed-decisions", prepare: { try await digests(decisions: true) }, size: window),
        DesignShot(name: "modules-9-digests-removed-empty", prepare: { try await digests(decisions: false) }, size: window)
    ]

    /// The main window's default size.
    private static let window = NSSize(width: 1200, height: 800)
    private static let menuSize = NSSize(width: 180, height: 700)
    private static let allSwitches = Set(FeaturesCLI.order)

    // MARK: - The app

    /// Everything about the modules read; `used` ones are set up.
    private static func app(
        off: Set<String> = allSwitches,
        used: Set<ModuleID> = [],
        removed: Set<ModuleID> = [],
        connected: ConnectedSources = .none,
        content: @escaping @Sendable (Database) throws -> Void = { _ in }
    ) async throws -> AppState {
        let app = AppState.isolated(featuresRunner: FeaturesCLI(off: off))
        apps.append(app)
        app.managedPolicy.refresh()
        app.daemonControlOverride = FakeDaemon()
        let environment = FakeReadinessEnvironment()
        environment.connected = connected
        environment.disabledFeatureIDs = off
        app.readinessEnvironmentOverride = environment
        app.readinessCenter.tickSleep = { _ in try? await Task.sleep(for: .seconds(3600)) }
        app.wireFeatureVisibility()
        let (manager, path) = try TestDatabase.createDatabaseManager()
        paths.append(path)
        try await manager.dbPool.write { db in
            for id in removed { _ = try ModuleStateQueries.remove(db, id, at: 50) }
            try content(db)
        }
        app.databaseManager = manager
        app.startModules(pool: manager.dbPool)
        await app.featureManager.load()
        await app.refreshConnectedSources()
        app.featureVisibility.connectedSources = connected
        app.readinessCenter.start(pool: manager.dbPool)
        await untilObserved { app.modules.presence(.meetings) != .unknown }
        await app.modules.outputsChanged(used)
        return app
    }

    /// The menu column beside a tab, as the main window has them.
    private static func window(
        _ app: AppState, _ tab: SidebarDestination, hidden: [SidebarDestination] = [], insightsOpen: Bool = false, _ content: some View
    ) throws -> AnyView {
        app.selectedDestination = tab
        let menu = try menuColumn(app, tab, hidden: hidden, insightsOpen: insightsOpen)
        return AnyView(
            HStack(spacing: 0) {
                menu.frame(width: 180)
                Divider()
                content.frame(maxWidth: .infinity, maxHeight: .infinity).detailBackground()
            }
            .environment(app))
    }

    private static func menuColumn(
        _ app: AppState,
        _ tab: SidebarDestination,
        hidden: [SidebarDestination],
        insightsOpen: Bool,
        isHiddenOpen: Bool = false,
        folded: Bool = false
    ) throws -> some View {
        let suite = "ModulesShots.\(UUID().uuidString)"
        suites.append(suite)
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defaults.set(!insightsOpen, forKey: SidebarView.storageKey(.analytics))
        defaults.set(!isHiddenOpen, forKey: SidebarView.hiddenListKey)
        defaults.set(hidden.map(\.id), forKey: "sidebar.hiddenItems")
        return VStack(spacing: 0) {
            SidebarTopRow(showMenu: .constant(!folded))
            SidebarView(selection: .constant(tab), compact: folded, defaults: defaults)
        }
        .background(Color(nsColor: .windowBackgroundColor))
    }

    // MARK: - Home (1–5)

    private static func home(
        _ app: AppState,
        zone: GettingReadyZone = .hidden,
        hasWorkbench: Bool,
        showsWatchman: Bool = false,
        isUnfolded: Bool = false,
        isQuiet: Bool = true
    ) throws -> AnyView {
        let store = app.modules
        let rows = HomeModuleRows.make(
            notSetUp: store.notSetUp, nextStep: store.tryModule, gettingReady: zone, asksForAI: false,
            hasWorkbench: hasWorkbench, showsWatchman: showsWatchman, connected: app.featureVisibility.connectedSources,
            policy: .none)
        let modules = HomeShotFixtures.ModulesShot(
            zone: zone, rows: rows, store: store, showsWatchman: showsWatchman, isUnfolded: isUnfolded)
        let page = HomeShotFixtures.home(
            learn: LearnShotFixtures.selection(), inbox: isQuiet ? .empty : .mockup, workbenchHidden: true,
            brief: isQuiet ? .off : .today, dayShot: isQuiet ? .nothing : .week, numbers: isQuiet ? .zero : .sample,
            watchman: showsWatchman ? .quiet : .off, modules: modules)
        return try window(app, .home, page)
    }

    private static func freshHome(isUnfolded: Bool = false) async throws -> AnyView {
        try home(await app(), hasWorkbench: false, isUnfolded: isUnfolded)
    }

    private static func partHome() async throws -> AnyView {
        let used = Set(ModuleID.allCases).subtracting([.watchman, .memory, .tracks, .ideaFinder])
        let app = try await app(off: ["memory", "tracks", "ideas"], used: used, connected: .init(slack: true))
        return try home(app, hasWorkbench: true, isQuiet: false)
    }

    private static func fullHome() async throws -> AnyView {
        let app = try await app(off: [], used: Set(ModuleID.allCases), connected: .all)
        return try home(app, hasWorkbench: true, showsWatchman: true, isQuiet: false)
    }

    private static func gettingReadyHome() async throws -> AnyView {
        let zone = GettingReadyZone.shown(cards: [], sourceRows: [
            GettingReadySourceRow(source: .slack, features: [.slackSync, .digests]),
            GettingReadySourceRow(source: .calendar, features: [.calendar])
        ])
        return try home(await app(off: allSwitches.subtracting(["slack-digests"])), zone: zone, hasWorkbench: false)
    }

    // MARK: - The menu (6)

    private static func menu(
        removed: Set<ModuleID> = [.workbench, .people],
        hidden: [SidebarDestination] = [.statistics],
        isHiddenOpen: Bool = true,
        failing: ModuleID? = nil,
        folded: Bool = false
    ) async throws -> AnyView {
        let app = try await app(removed: removed)
        if let failing { try await failBringBack(failing, app) }
        return AnyView(
            try menuColumn(app, .home, hidden: hidden, insightsOpen: true, isHiddenOpen: isHiddenOpen, folded: folded)
                .environment(app))
    }

    /// Bring Back pressed while the database refuses the write.
    private static func failBringBack(_ id: ModuleID, _ app: AppState) async throws {
        let pool = try XCTUnwrap(app.databaseManager).dbPool
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER stays BEFORE UPDATE ON module_state BEGIN SELECT RAISE(ABORT, 'database is locked'); END
                """)
        }
        let reason = await app.modules.bringBack(id)
        XCTAssertNotNil(reason)
    }

    // MARK: - Settings (7)

    private static func settings() async throws -> AnyView {
        let app = try await app(removed: [.watchman, .ideaFinder])
        try await failBringBack(.ideaFinder, app)
        return AnyView(Form { RemovedModulesSection(modules: app.modules) }.formStyle(.grouped).environment(app))
    }

    // MARK: - The tabs (8, 9)

    private static func workbench() async throws -> AnyView {
        let app = try await app()
        let pool = try XCTUnwrap(app.databaseManager).dbPool
        _ = try await pool.write {
            try TerminalSessionQueries.create($0, .init(projectID: nil, kind: .shell, title: "zsh", folderPath: "/tmp"))
        }
        app.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier())
        let vm = try XCTUnwrap(app.workbenchesViewModel)
        await vm.reload()
        await vm.loadSessions(projectID: nil)
        _ = await app.modules.removalDependents(.workbench)
        return try window(app, .workbench, WorkbenchesView(vm: vm))
    }

    private static func memory() async throws -> AnyView {
        let app = try await app { db in
            for (id, title) in [("e1", "Colleague A"), ("e2", "#release"), ("e3", "#design")] {
                try TestDatabase.insertMemoryNode(db, id: id, title: title)
            }
        }
        let vm = MemoryViewModel(dbPool: try XCTUnwrap(app.databaseManager).dbPool)
        try FileManager.default.createDirectory(at: vm.vaultURL, withIntermediateDirectories: true)
        await vm.refresh()
        return try window(app, .memory, insightsOpen: true, MemoryView(vm: vm, emptyState: app.emptyStateContext))
    }

    private static func people() async throws -> AnyView {
        let app = try await app { db in
            for (id, name) in [("U1", "Colleague A"), ("U2", "Colleague B")] {
                try TestDatabase.insertUser(db, id: id, name: name, displayName: name, realName: name)
                try TestDatabase.insertPeopleCard(
                    db, userID: id, messageCount: 4, summary: "Too few messages for a card.", communicationStyle: "",
                    decisionRole: "", status: "insufficient_data")
            }
        }
        return try window(app, .people, insightsOpen: true, PeopleListView())
    }

    private static func digests(decisions: Bool) async throws -> AnyView {
        let app = try await app(removed: [.digests]) { db in
            guard decisions else { return }
            for title in ["Ship the release on Thursday", "Keep one design file per feature"] {
                _ = try TestDatabase.insertIdea(db, kind: "decision", title: title, status: "active")
            }
        }
        // With no decision left the tab closes: what its feed says until then.
        let tab = decisions ? AnyView(DigestListView()) : AnyView(DigestListView.emptyFeed(.noData, context: app.emptyStateContext))
        return try window(app, .digests, insightsOpen: true, tab)
    }
}
