import GRDB
import SwiftUI
import WatchtowerChatText
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// One rule for the tabs of modules, for the menu, the links and the way back
/// to Home (module surfaces spec, "When a tab is in the menu").
@MainActor
final class ModuleTabsTests: XCTestCase {
    private func opened(
        removed: Set<ModuleID>, content: (Database) throws -> Void = { _ in }
    ) throws -> ModuleInstall {
        try .opened(removed: removed, in: self, content: content)
    }

    private func ready(
        off: Set<String> = [],
        removed: Set<ModuleID> = [],
        policy: [String: Any] = [:],
        connected: ConnectedSources = .none
    ) async throws -> ModuleInstall {
        try await .ready(off: off, removed: removed, policy: policy, connected: connected, in: self)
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

        let app = install.app
        let window = mainWindow(app)
        let ways: [(String, () -> Void)] = [
            ("a person", { app.navigateToPerson("U1") }),
            ("a digest", { app.navigateToDigest(1) }),
            ("a Home link", { app.openHomeLink(.catchUp) }),
            ("a workbench's route", { app.openHomeLink(.workbench(WorkbenchRoute(projectID: 1, pane: .board))) }),
            ("a chat link", { app.openNavLink(NavLink.url("statistics")) })
        ]
        for (way, open) in ways {
            app.selectedDestination = .targets
            await settle(window)
            XCTAssertEqual(app.selectedDestination, .targets, way)
            open()
            XCTAssertNotEqual(app.selectedDestination, .targets, "\(way) leads somewhere")
            await settle(window)
            XCTAssertEqual(app.selectedDestination, .home, way)
        }
    }

    /// The last decision of a removed Digests goes while its tab is open:
    /// neither the features, the sources nor the selection changed.
    func testOpenTabGoesHomeWhenOnlyTheModulesChange() async throws {
        let install = try await ready(off: ["slack-digests", "stream-digests"], removed: [.digests])
        try await install.pool.write { _ = try TestDatabase.insertIdea($0, kind: "decision", status: "active") }
        try await install.tick()
        let window = mainWindow(install.app)
        install.app.selectedDestination = .digests
        await settle(window)
        XCTAssertEqual(install.app.selectedDestination, .digests)

        try await install.pool.write { try $0.execute(sql: "DELETE FROM ideas") }
        try await install.tick()
        await settle(window)
        XCTAssertEqual(install.app.selectedDestination, .home)
    }

    /// The main window's rule for its open tab, on screen without its tabs.
    private func mainWindow(_ app: AppState) -> NSWindow {
        let view = NSHostingView(rootView: Color.clear.modifier(HiddenTabFallback(appState: app)))
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 100, height: 100), styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        addTeardownBlock { @MainActor in window.close() }
        return window
    }

    /// Turns of the main actor, not time.
    private func settle(_ window: NSWindow) async {
        for _ in 0..<50 {
            window.contentView?.layoutSubtreeIfNeeded()
            await Task.yield()
        }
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
        let install = try opened(removed: [.catchUp]) {
            try $0.execute(sql: "ALTER TABLE module_state RENAME TO parked")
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
        let vm = try install.addWorkbenches()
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
        let install = try opened(removed: [.digests]) { db in
            try TestDatabase.insertIdea(db, kind: "idea")
            try TestDatabase.insertIdea(db, kind: "decision", status: "rejected", source: "owner", chatBorn: true)
        }
        XCTAssertFalse(install.isVisible(.digests))
        let held = try opened(removed: [.digests]) {
            _ = try TestDatabase.insertIdea($0, kind: "decision", status: "active")
        }
        XCTAssertTrue(held.isVisible(.digests), "known when the database opens")
    }

    // MARK: - Terminals (C127)

    func testWorkbenchWithATerminalIsNotRemoved() async throws {
        let install = try await ready()
        let modules = install.app.modules
        // The tab was never opened: its list is not read yet.
        let vm = try install.addWorkbenches()
        let words = "Delete the terminals in this tab first. They have no other place."
        let first = try await install.addTerminal().id
        let blocked = await modules.removalDependents(.workbench)
        XCTAssertEqual(blocked, .failed(words))
        XCTAssertEqual(modules.errors[.workbench], words)
        let others = await modules.removalDependents(.catchUp)
        XCTAssertEqual(others, .none)

        try await install.pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [first]) }
        let asked = await modules.removalDependents(.workbench)
        XCTAssertEqual(asked, .none)
        let second = try await install.addTerminal().id
        let late = await modules.remove(.workbench, withDependents: false, asked: asked)
        XCTAssertEqual(late, .notRemoved(words), "opened while Remove was asking")
        XCTAssertFalse(modules.isRemoved(.workbench))

        try await install.pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [second]) }
        let done = await modules.remove(.workbench, withDependents: false, asked: asked)
        XCTAssertEqual(done, .removed)
        XCTAssertFalse(install.isVisible(.workbench))
        XCTAssertFalse(vm.listWasRead, "nothing but the database was asked")
    }

    /// The tab's list still holds a terminal that another process deleted:
    /// after the list's next read, which the poll brings, the tab is not in
    /// the menu.
    func testRemovedWorkbenchLeavesTheMenuOnceItsListDropsATerminalDeletedElsewhere() async throws {
        let install = try await ready()
        let vm = try install.addWorkbenches()
        let terminal = try await install.addTerminal().id
        await vm.reload()
        XCTAssertEqual(vm.standaloneSessions.map(\.id), [terminal], "the tab lists it")

        try await install.pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions WHERE id = ?", arguments: [terminal]) }
        let asked = await install.app.modules.removalDependents(.workbench)
        let done = await install.app.modules.remove(.workbench, withDependents: false, asked: asked)
        XCTAssertEqual(done, .removed, "Remove asks the database")

        let read = await vm.reload()
        XCTAssertTrue(read)
        XCTAssertFalse(install.isVisible(.workbench))
    }

    func testATerminalBroughtBackByUndoKeepsTheRemovedWorkbenchOpen() async throws {
        let install = try await ready()
        let vm = try install.addWorkbenches()
        let terminal = try await install.addTerminal()
        await vm.loadSessions(projectID: nil)
        await vm.delete(terminal)
        let asked = await install.app.modules.removalDependents(.workbench)
        let done = await install.app.modules.remove(.workbench, withDependents: false, asked: asked)
        XCTAssertEqual(done, .removed)
        XCTAssertFalse(install.isVisible(.workbench))

        await vm.undoPendingDeletes()
        XCTAssertTrue(install.isVisible(.workbench))
    }

    /// Deleted in the app: the reason goes at once, in the Undo window too;
    /// while another terminal is left it stays.
    func testTheReasonGoesWithTheLastTerminal() async throws {
        let install = try await ready()
        let modules = install.app.modules
        let vm = try install.addWorkbenches()
        let (first, second) = (try await install.addTerminal(), try await install.addTerminal())
        await vm.loadSessions(projectID: nil)
        _ = await modules.removalDependents(.workbench)
        let words = try XCTUnwrap(modules.errors[.workbench])

        await vm.delete(first)
        XCTAssertEqual(modules.errors[.workbench], words, "one is left")
        await vm.delete(second)
        XCTAssertNil(modules.errors[.workbench], "both wait for Undo")
        await vm.undoPendingDeletes()
        XCTAssertNil(modules.errors[.workbench], "nothing was pressed since")
    }

    /// Deleted by another process: the next tick finds it.
    func testTheReasonGoesOnATickWhenTheTerminalWasDeletedElsewhere() async throws {
        let install = try await ready()
        _ = try install.addWorkbenches()
        _ = try await install.addTerminal()
        _ = await install.app.modules.removalDependents(.workbench)
        try await install.tick()
        XCTAssertNotNil(install.app.modules.errors[.workbench])
        try await install.pool.write { try $0.execute(sql: "DELETE FROM terminal_sessions") }
        try await install.tick()
        XCTAssertNil(install.app.modules.errors[.workbench])
    }

    func testUnreadTerminalsSayWhyWorkbenchWasNotRemoved() async throws {
        let install = try await ready()
        _ = try install.addWorkbenches()
        try await install.pool.write { try $0.execute(sql: "ALTER TABLE terminal_sessions RENAME TO parked") }
        let preview = await install.app.modules.removalDependents(.workbench)
        XCTAssertEqual(preview, .failed(
            "Could not check for open terminals, so Workbench was not removed: no such table: terminal_sessions"))
        XCTAssertFalse(install.app.modules.isRemoved(.workbench))
    }

    // MARK: - The welcome tour

    func testTourSaysAModuleWasRemoved() async throws {
        let install = try await ready(off: ["memory"], removed: [.catchUp, .memory], connected: .all)
        let modules = try tourModules()
        let hidden = Dictionary(uniqueKeysWithValues: install.app.welcomeTourHiddenModules(modules).map { ($0.id, $0.reason) })
        let words = "You removed it. Bring it back in Settings → Features."
        XCTAssertEqual(hidden, ["catch-up": words, "people-memory": words])

        install.app.selectedDestination = .home
        install.app.openTourModule("catch-up", in: modules)
        XCTAssertEqual(install.app.selectedDestination, .home, "a removed module does not open")
    }

    /// Off and never used: its tab explains itself, so the tour opens it.
    func testTourDimsNoNeverUsedModuleThatIsOff() async throws {
        let install = try await ready(off: ["memory", "people-cards"], connected: .all)
        XCTAssertEqual(install.app.welcomeTourHiddenModules(try tourModules()), [])
    }

    private func tourModules() throws -> [WelcomeTourModule] {
        let data = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .appendingPathComponent("Sources/WelcomeTourWeb/data")
        return try WelcomeTourData.load(from: data).modules
    }

    // MARK: - Links in a chat (C126)

    func testAChatLinkOpensATabThatIsOffAndGoesHomeForARemovedOne() async throws {
        let install = try await ready(
            off: ["memory", "people-cards"], removed: [.people], connected: .all)
        let app = install.app
        XCTAssertTrue(app.visibleHelpScreenIDs.contains("memory"), "off and never used: it explains itself")
        XCTAssertFalse(app.visibleHelpScreenIDs.contains("people"), "plain text in an answer drawn now")

        let window = mainWindow(app)
        app.selectedDestination = .targets
        app.openNavLink(NavLink.url("memory"))
        await settle(window)
        XCTAssertEqual(app.selectedDestination, .memory)
        // Drawn before Remove, pressed after it.
        app.openNavLink(NavLink.url("people"))
        await settle(window)
        XCTAssertEqual(app.selectedDestination, .home)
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
