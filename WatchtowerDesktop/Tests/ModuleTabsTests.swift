import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// One rule for the tabs of modules, for the menu, the links and the way back
/// to Home (module surfaces spec, "When a tab is in the menu").
@MainActor
final class ModuleTabsTests: XCTestCase {
    private var paths: [String] = []

    override func tearDown() {
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        super.tearDown()
    }

    private struct Install {
        let app: AppState
        let cli: FeaturesCLI
        let pool: DatabasePool

        @MainActor
        func isVisible(_ tab: SidebarDestination) -> Bool {
            tab.isVisible(
                disabledFeatures: app.featureVisibility.disabledFeatureIDs,
                connected: app.featureVisibility.connectedSources, modules: app.moduleTabs)
        }

        @MainActor
        func fallback(from tab: SidebarDestination) -> SidebarDestination? {
            SidebarDestination.fallbackDestination(
                current: tab, disabled: app.featureVisibility.disabledFeatureIDs,
                connected: app.featureVisibility.connectedSources, modules: app.moduleTabs)
        }

        /// What the readiness tick reports.
        @MainActor
        func tick() async throws {
            await app.modules.outputsChanged(try await pool.read { try ModuleStateQueries.withOutput($0) })
        }
    }

    /// The app with its database just opened: only the marks are read.
    private func opened(
        off: Set<String> = [],
        removed: Set<ModuleID> = [],
        policy: [String: Any] = [:],
        before: (DatabasePool) throws -> Void = { _ in }
    ) throws -> Install {
        let cli = FeaturesCLI(off: off)
        let app = AppState.isolated(featuresRunner: cli, managedPolicy: policy)
        app.managedPolicy.refresh()
        app.daemonControlOverride = FakeDaemon()
        app.readinessEnvironmentOverride = FakeReadinessEnvironment()
        app.readinessCenter.tickSleep = { _ in try? await Task.sleep(for: .seconds(3600)) }
        app.wireFeatureVisibility()
        let (manager, path) = try TestDatabase.createDatabaseManager()
        paths.append(path)
        try manager.dbPool.write { db in
            for id in removed { _ = try ModuleStateQueries.remove(db, id, at: 50) }
        }
        try before(manager.dbPool)
        app.databaseManager = manager
        app.startModules(pool: manager.dbPool)
        addTeardownBlock { @MainActor in
            app.readinessCenter.stop()
            app.modules.stop()
        }
        return Install(app: app, cli: cli, pool: manager.dbPool)
    }

    /// Everything read; `connected` is what the account tables would say.
    private func ready(
        off: Set<String> = [],
        removed: Set<ModuleID> = [],
        policy: [String: Any] = [:],
        connected: ConnectedSources = .none
    ) async throws -> Install {
        let install = try opened(off: off, removed: removed, policy: policy)
        let app = install.app
        await app.featureManager.load()
        await app.refreshConnectedSources()
        app.featureVisibility.connectedSources = connected
        app.readinessCenter.start(pool: install.pool)
        await untilObserved { app.modules.presence(.meetings) != .unknown }
        return install
    }

    private func addWorkbenches(_ install: Install) async throws -> WorkbenchesViewModel {
        let app = install.app
        app.initWorkbenches(
            dbPool: install.pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier())
        addTeardownBlock { @MainActor in
            app.workbenchesViewModel?.stop()
            app.workbenchNotificationCenter?.stop()
        }
        return try XCTUnwrap(app.workbenchesViewModel)
    }

    // MARK: - Never used (D120)

    func testOffTabIsShownOnlyWhileNeverUsed() async throws {
        let install = try await ready(off: ["memory", "people-cards"])
        XCTAssertTrue(install.isVisible(.memory), "off and never used")
        XCTAssertTrue(install.isVisible(.people))
        XCTAssertTrue(install.isVisible(.statistics), "no source and never used")
        XCTAssertNil(install.fallback(from: .memory))
        XCTAssertNil(install.app.moduleTabs.modes[.targets], "no module: today's rule")
        XCTAssertFalse(
            install.app.homeLinksAllowed.contains(.catchUp), "Home's links lead to content, not to an explanation")

        await install.app.modules.outputsChanged([.memory])
        XCTAssertFalse(install.isVisible(.memory), "used and off")
        XCTAssertEqual(install.fallback(from: .memory), .home)
        XCTAssertTrue(install.isVisible(.people))
    }

    func testAClosedModuleAndOneGettingReadyKeepTheirTabs() async throws {
        let closed = try await ready(policy: ["AllowedSources": ["imap"]])
        XCTAssertEqual(closed.app.modules.presence(.statistics), .closedByOrganization)
        XCTAssertTrue(closed.isVisible(.statistics))

        let slack = try await ready(connected: .init(slack: true))
        XCTAssertEqual(slack.app.modules.presence(.statistics), .gettingReady)
        XCTAssertEqual(slack.app.moduleTabs.modes[.statistics], .shown)
    }

    // MARK: - Removed (C126)

    func testLinksToARemovedTabGoHome() async throws {
        let tabs = ModuleTable.rows.compactMap(\.tab).compactMap(SidebarDestination.init(rawValue:))
        XCTAssertEqual(tabs.count, 7)
        let kept = try await ready(connected: .all)
        XCTAssertTrue(kept.app.homeLinksAllowed.isSuperset(of: [.digests, .catchUp]))
        for tab in tabs { XCTAssertNil(kept.fallback(from: tab), tab.title) }

        let install = try await ready(
            off: ["slack-digests", "stream-digests", "people-cards", "memory"],
            removed: Set(ModuleTable.rows.filter { $0.tab != nil }.map(\.id)), connected: .all)
        for tab in SidebarDestination.allCases {
            XCTAssertEqual(install.fallback(from: tab), tabs.contains(tab) ? .home : nil, tab.title)
        }
        XCTAssertTrue(install.app.homeLinksAllowed.isDisjoint(with: [.digests, .catchUp]))
    }

    func testRemovedAfterRelaunch() throws {
        let install = try opened(removed: [.memory, .catchUp])
        XCTAssertEqual(install.app.modules.presence(.memory), .unknown, "nothing else is read yet")
        XCTAssertTrue(install.app.modules.isRemoved(.memory))
        XCTAssertFalse(install.isVisible(.memory))
        XCTAssertFalse(install.isVisible(.catchUp))
        XCTAssertTrue(install.isVisible(.people))
        XCTAssertNil(install.app.moduleTabs.modes[.people], "not known yet: today's rule")
    }

    func testUnreadMarksKeepTodaysMenu() async throws {
        let install = try opened(removed: [.catchUp]) { pool in
            try pool.write { db in try db.execute(sql: "ALTER TABLE module_state RENAME TO parked") }
        }
        XCTAssertEqual(install.app.moduleTabs, .none)
        XCTAssertTrue(install.isVisible(.catchUp))
        try await install.tick()
        XCTAssertEqual(install.app.moduleTabs, .none, "the next read failed too")

        try await install.pool.write { db in try db.execute(sql: "ALTER TABLE parked RENAME TO module_state") }
        try await install.tick()
        XCTAssertFalse(install.isVisible(.catchUp))
    }

    func testFirstFolderKeepsTheRemovedWorkbenchOpen() async throws {
        let install = try await ready(removed: [.workbench])
        let vm = try await addWorkbenches(install)
        await vm.reload()
        XCTAssertEqual(install.fallback(from: .workbench), .home)

        await install.app.turnOnWatchman()
        XCTAssertEqual(install.app.selectedDestination, .workbench)
        XCTAssertNil(install.fallback(from: .workbench), "Watchman's Try explains the first workbench")

        _ = try await install.pool.write { try TestDatabase.insertWorkbench($0) }
        await vm.reload()
        vm.explanationDisappeared()
        XCTAssertNil(install.fallback(from: .workbench), "the folder is chosen")
        await untilObserved { install.app.modules.presence(.workbench) == .setUp }
        XCTAssertNil(install.fallback(from: .workbench))
    }

    // MARK: - Decisions in a removed Digests (C128)

    func testRemovedDigestsKeepsTheTabForDecisions() async throws {
        for off in [["slack-digests", "stream-digests"], ["slack-digests", "stream-digests", "ideas"]] as [Set<String>] {
            for source in ["mined", "owner"] {
                let install = try await ready(off: off, removed: [.digests], connected: .init(slack: true))
                let why = "\(source), off: \(off)"
                XCTAssertFalse(install.isVisible(.digests), why)

                let id = try await install.pool.write {
                    try TestDatabase.insertIdea($0, kind: "decision", status: "active", source: source)
                }
                try await install.tick()
                XCTAssertTrue(install.app.modules.holdsDecisions, why)
                XCTAssertTrue(install.isVisible(.digests), why)
                XCTAssertFalse(install.app.homeLinksAllowed.contains(.digests), "gone from Home: \(why)")
                XCTAssertTrue(install.app.modules.isRemoved(.digests), why)

                try await install.pool.write { try $0.execute(sql: "DELETE FROM ideas WHERE id = ?", arguments: [id]) }
                try await install.tick()
                XCTAssertFalse(install.isVisible(.digests), why)
            }
        }
    }

    /// The tab's list leaves out a decision from a chat that was not
    /// approved, so it does not keep the tab.
    func testAnIdeaOrARejectedChatDecisionDoesNotKeepDigests() async throws {
        let install = try opened(removed: [.digests]) { pool in
            try pool.write { db in
                try TestDatabase.insertIdea(db, kind: "idea")
                try TestDatabase.insertIdea(db, kind: "decision", status: "rejected", source: "owner", chatBorn: true)
            }
        }
        XCTAssertFalse(install.isVisible(.digests))
        let held = try opened(removed: [.digests]) { pool in
            try pool.write { db in try TestDatabase.insertIdea(db, kind: "decision", status: "active") }
        }
        XCTAssertTrue(held.isVisible(.digests), "known when the database opens")
    }

    // MARK: - Terminals (C127)

    func testWorkbenchWithATerminalIsNotRemoved() async throws {
        let install = try await ready()
        let modules = install.app.modules
        func addTerminal() async throws -> Int64 {
            try await install.pool.write {
                try TerminalSessionQueries.create(
                    $0, .init(projectID: nil, kind: .shell, title: "zsh", folderPath: "/tmp")).id
            }
        }
        // The tab was never opened: its list is not read yet.
        _ = try await addWorkbenches(install)
        let words = "Delete the terminals in this tab first. They have no other place."
        let first = try await addTerminal()
        let blocked = await modules.removalDependents(.workbench)
        XCTAssertEqual(blocked, .failed(words))
        XCTAssertEqual(modules.errors[.workbench], words)
        let others = await modules.removalDependents(.catchUp)
        XCTAssertEqual(others, .none)

        try await install.pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [first]) }
        let asked = await modules.removalDependents(.workbench)
        XCTAssertEqual(asked, .none)
        let second = try await addTerminal()
        let late = await modules.remove(.workbench, withDependents: false, asked: asked)
        XCTAssertEqual(late, .notRemoved(words), "opened while Remove was asking")
        XCTAssertFalse(modules.isRemoved(.workbench))

        try await install.pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [second]) }
        let done = await modules.remove(.workbench, withDependents: false, asked: asked)
        XCTAssertEqual(done, .removed)
        XCTAssertFalse(install.isVisible(.workbench))
    }

    // MARK: - The welcome tour

    func testATerminalBroughtBackByUndoKeepsTheRemovedWorkbenchOpen() async throws {
        let install = try await ready()
        let vm = try await addWorkbenches(install)
        let terminal = try await install.pool.write {
            try TerminalSessionQueries.create($0, .init(projectID: nil, kind: .shell, title: "zsh", folderPath: "/tmp"))
        }
        await vm.loadSessions(projectID: nil)
        await vm.delete(terminal)
        let asked = await install.app.modules.removalDependents(.workbench)
        let done = await install.app.modules.remove(.workbench, withDependents: false, asked: asked)
        XCTAssertEqual(done, .removed)
        XCTAssertFalse(install.isVisible(.workbench))

        await vm.undoPendingDeletes()
        XCTAssertTrue(install.isVisible(.workbench))
    }

    func testTourSaysAModuleWasRemoved() async throws {
        let install = try await ready(off: ["memory"], removed: [.catchUp, .memory], connected: .all)
        let data = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .appendingPathComponent("Sources/WelcomeTourWeb/data")
        let modules = try WelcomeTourData.load(from: data).modules
        let hidden = Dictionary(uniqueKeysWithValues: install.app.welcomeTourHiddenModules(modules).map { ($0.id, $0.reason) })
        let words = "You removed it. Bring it back in Settings → Features."
        XCTAssertEqual(hidden, ["catch-up": words, "people-memory": words])

        install.app.selectedDestination = .home
        install.app.openTourModule("catch-up", in: modules)
        XCTAssertEqual(install.app.selectedDestination, .home, "a removed module does not open")
    }

    // MARK: - The app's wiring of C130

    /// The switch in Automations or Settings: the list that follows says "on".
    func testAFeaturesListWithTheSwitchOnBringsTheModuleBack() async throws {
        let install = try await ready(off: ["memory"], removed: [.memory])
        XCTAssertFalse(install.isVisible(.memory))
        let reason = await install.app.setBuiltinEnabled(["memory"], on: true)
        XCTAssertNil(reason)
        await untilObserved { !install.app.modules.isRemoved(.memory) }
        XCTAssertTrue(install.isVisible(.memory))
    }
}
