import AppKit
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// A module's row over what its tab holds, and removed modules in Settings
/// (module surfaces spec, screens 7–9).
@MainActor
final class ModuleSurfacesTests: XCTestCase {
    private static let removedDigests = "You removed Digests."
    private static let digestsNote = "Try also brings back Digests."

    private var paths: [String] = []
    private var window: NSWindow?

    override func setUp() {
        super.setUp()
        setAssistiveClient(true)
    }

    override func tearDown() {
        setAssistiveClient(false)
        window?.close()
        window = nil
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
        super.tearDown()
    }

    // MARK: - Fixtures

    private struct Install {
        let app: AppState
        let pool: DatabasePool
        @MainActor var context: EmptyStateContext { app.emptyStateContext }
    }

    /// The app with everything read about its modules; every switch in `off` is off.
    private func ready(
        off: Set<String> = Set(FeaturesCLI.order),
        removed: Set<ModuleID> = [],
        policy: [String: Any] = [:],
        content: @escaping @Sendable (Database) throws -> Void = { _ in }
    ) async throws -> Install {
        let app = AppState.isolated(featuresRunner: FeaturesCLI(off: off), managedPolicy: policy)
        app.managedPolicy.refresh()
        app.daemonControlOverride = FakeDaemon()
        app.readinessEnvironmentOverride = FakeReadinessEnvironment()
        app.readinessCenter.tickSleep = { _ in try? await Task.sleep(for: .seconds(3600)) }
        app.wireFeatureVisibility()
        let (manager, path) = try TestDatabase.createDatabaseManager()
        paths.append(path)
        try await manager.dbPool.write { db in
            for id in removed { _ = try ModuleStateQueries.remove(db, id, at: 50) }
        }
        try await manager.dbPool.write(content)
        app.databaseManager = manager
        app.startModules(pool: manager.dbPool)
        addTeardownBlock { @MainActor in
            app.readinessCenter.stop()
            app.modules.stop()
        }
        await app.featureManager.load()
        await app.refreshConnectedSources()
        app.readinessCenter.start(pool: manager.dbPool)
        await untilObserved { app.modules.presence(.meetings) != .unknown }
        return Install(app: app, pool: manager.dbPool)
    }

    private func breakBringBack(_ pool: DatabasePool) async throws {
        try await pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER stays BEFORE UPDATE ON module_state BEGIN SELECT RAISE(ABORT, 'disk is full'); END
                """)
        }
    }

    // MARK: - A tab on screen

    private func host(_ tab: some View, _ install: Install) -> NSView {
        window?.close()
        let view = NSHostingView(rootView: tab.environment(install.app).frame(width: 900, height: 600))
        view.frame = NSRect(x: 0, y: 0, width: 900, height: 600)
        let window = NSWindow(contentRect: view.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        self.window = window
        return view
    }

    /// SwiftUI builds its accessibility tree only for an assistive client.
    private func setAssistiveClient(_ isOn: Bool) {
        (NSApplication.shared as AnyObject).accessibilitySetValue?(
            isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
    }

    private func elements(_ root: AnyObject) -> [AnyObject] {
        (root.accessibilityChildren?() ?? []).flatMap { [$0 as AnyObject] + elements($0 as AnyObject) }
    }

    private func words(_ element: AnyObject) -> [String] {
        let value = NSSelectorFromString("accessibilityValue")
        let read = element.responds(to: value) ? element.perform(value)?.takeUnretainedValue() as? String : nil
        let label: String? = element.accessibilityLabel?()
        return [label, read].compactMap { $0 }
    }

    private func count(_ text: String, in view: NSView) -> Int {
        elements(view).filter { words($0).contains { $0.contains(text) } }.count
    }

    private func buttons(_ title: String, in view: NSView) -> [AnyObject] {
        elements(view).filter { $0.accessibilityRole?() == .button && words($0).contains(title) }
    }

    /// Counts turns of the main actor, not time.
    private func until(
        _ what: String, in view: NSView, file: StaticString = #filePath, line: UInt = #line, _ condition: () -> Bool
    ) async {
        for _ in 0..<3_000 {
            view.layoutSubtreeIfNeeded()
            if condition() { return }
            await Task.yield()
        }
        XCTFail("never happened: \(what)", file: file, line: line)
    }

    /// The tab shows `kept` with one Try and one Remove, and not the whole-tab explanation.
    private func assertRow(
        over kept: String, in view: NSView, file: StaticString = #filePath, line: UInt = #line
    ) async {
        await until("\(kept) is shown", in: view, file: file, line: line) { count(kept, in: view) > 0 }
        XCTAssertEqual(buttons("Try", in: view).count, 1, "Try", file: file, line: line)
        XCTAssertEqual(buttons("Remove", in: view).count, 1, "Remove", file: file, line: line)
    }

    // MARK: - Leftovers (C131)

    func testTabWithLeftoversShowsTheRow() async throws {
        let people = try await ready {
            try TestDatabase.insertPeopleCard($0, summary: "Too few messages", status: "insufficient_data")
        }
        XCTAssertEqual(people.app.modules.presence(.people), .notSetUp)
        await assertRow(over: "Too few messages", in: host(PeopleListView(), people))

        let memory = try await ready { try TestDatabase.insertMemoryNode($0, id: "e1", title: "Colleague A") }
        let memoryVM = MemoryViewModel(dbPool: memory.pool)
        try FileManager.default.createDirectory(at: memoryVM.vaultURL, withIntermediateDirectories: true)
        await assertRow(over: "Entities 1", in: host(MemoryView(vm: memoryVM, emptyState: memory.context), memory))

        // The feed opens on Unread and a recording is always read.
        let recording = try await ready {
            try TestDatabase.insertMeetingTranscript($0, id: 1, title: "Acme sync", summaryJSON: #"{"summary":"x"}"#)
        }
        await assertRow(over: "No matches", in: host(DigestListView(), recording))

        let decision = try await ready {
            try TestDatabase.insertIdea($0, kind: "decision", title: "Ship on Thursday", status: "active", source: "owner")
        }
        decision.app.pendingDecisionID = 1
        await assertRow(over: "Ship on Thursday", in: host(DigestListView(), decision))
    }

    func testEmptyTabsHaveTheWholeExplanationOnly() async throws {
        let install = try await ready()
        let memoryVM = MemoryViewModel(dbPool: install.pool)
        for (name, tab) in [
            ("People", AnyView(PeopleListView())), ("Digests", AnyView(DigestListView())),
            ("Memory", AnyView(MemoryView(vm: memoryVM, emptyState: install.context)))
        ] {
            let view = host(tab, install)
            await until("\(name) explains itself", in: view) { !buttons("Try", in: view).isEmpty }
            XCTAssertEqual(buttons("Try", in: view).count, 1, name)
            XCTAssertEqual(buttons("Remove", in: view).count, 1, name)
        }
    }

    func testDigestsHasTheRowOrTheExplanationNeverBoth() {
        func row(
            _ tab: DigestListView.DigestTab, feed: Bool, decisions: Bool, failed: Bool = false, removed: Bool = false
        ) -> Bool {
            DigestListView.showsModuleRow(
                tab: tab, feedIsEmpty: !feed, hasNoDecisions: !decisions, hasError: failed, isRemoved: removed)
        }
        XCTAssertFalse(row(.digests, feed: false, decisions: false), "the feed explains the module")
        XCTAssertFalse(row(.decisions, feed: false, decisions: false), "an empty tab has no row")
        XCTAssertTrue(row(.digests, feed: true, decisions: false))
        XCTAssertTrue(row(.decisions, feed: true, decisions: false))
        XCTAssertFalse(row(.digests, feed: false, decisions: true), "the feed explains the module")
        XCTAssertTrue(row(.decisions, feed: false, decisions: true))
        XCTAssertTrue(row(.digests, feed: true, decisions: true))
        XCTAssertTrue(row(.digests, feed: false, decisions: true, failed: true), "the error stands in the feed's place")
        XCTAssertFalse(row(.digests, feed: false, decisions: false, failed: true))
        XCTAssertTrue(row(.decisions, feed: false, decisions: false, removed: true))
        XCTAssertFalse(row(.digests, feed: false, decisions: false, removed: true), "the feed says so itself")
    }

    func testNoRowWhileUnknownOrOnceInUse() async throws {
        let world = ModuleWorld(FeaturesCLI(off: ["memory"]))
        await world.manager.load()
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let store = world.store(pool)
        let row = TabModuleRow(tab: .memory, modules: store)
        XCTAssertEqual(store.presence(.memory), .unknown)
        XCTAssertThrowsError(try row.inspect().find(ViewType.Button.self))
        await store.outputsChanged([])
        XCTAssertNoThrow(try row.inspect().find(button: "Try"))
        await store.outputsChanged([.memory])
        XCTAssertThrowsError(try row.inspect().find(ViewType.Button.self))
        XCTAssertThrowsError(try TabModuleRow(tab: .targets, modules: store).inspect().find(ViewType.Button.self))
    }

    func testUsedModuleHasNoRemove() async throws {
        let install = try await ready { db in
            try TestDatabase.insertPeopleCard(db, summary: "Active contributor")
        }
        XCTAssertEqual(install.app.modules.presence(.people), .setUp)
        let view = host(PeopleListView(), install)
        await until("the card is shown", in: view) { count("Active contributor", in: view) > 0 }
        XCTAssertTrue(buttons("Remove", in: view).isEmpty)
        XCTAssertTrue(buttons("Try", in: view).isEmpty)

        // Used and empty by now: the empty state of a used feature.
        let empty = TabEmptyState(.people, context: install.context)
        XCTAssertThrowsError(try empty.inspect().find(button: "Remove"))
    }

    // MARK: - A removed Digests (C128)

    func testRemovedDigestsOffersBringBackInItsTab() async throws {
        let install = try await ready(removed: [.digests]) {
            try TestDatabase.insertIdea($0, kind: "decision", title: "Ship on Thursday", status: "active")
        }
        let modules = install.app.modules
        let view = host(DigestListView(), install)
        await until("it opens on the decisions", in: view) { count("Ship on Thursday", in: view) > 0 }
        XCTAssertEqual(count(Self.removedDigests, in: view), 1)
        XCTAssertTrue(buttons("Try", in: view).isEmpty)
        XCTAssertTrue(buttons("Remove", in: view).isEmpty)

        try await breakBringBack(install.pool)
        _ = try XCTUnwrap(buttons("Bring Back", in: view).first).accessibilityPerformPress?()
        await until("the reason is shown", in: view) { count("disk is full", in: view) == 1 }
        XCTAssertTrue(modules.isRemoved(.digests))

        try await install.pool.write { try $0.execute(sql: "DROP TRIGGER stays") }
        _ = try XCTUnwrap(buttons("Bring Back", in: view).first).accessibilityPerformPress?()
        await until("it is back, with Try", in: view) { !buttons("Try", in: view).isEmpty }
        XCTAssertEqual(count(Self.removedDigests, in: view), 0)
        XCTAssertGreaterThan(count("Ship on Thursday", in: view), 0)
    }

    /// Until the next readiness tick closes the tab.
    func testRemovedDigestsWithoutItsLastDecisionKeepsBringBack() async throws {
        let install = try await ready(removed: [.digests])
        let view = host(DigestListView(), install)
        await until("the decisions are empty", in: view) { count("No decisions yet", in: view) > 0 }
        XCTAssertEqual(count(Self.removedDigests, in: view), 1)
        XCTAssertEqual(buttons("Bring Back", in: view).count, 1)
    }

    /// The Digests list of a removed Digests: no Turn on beside Bring Back.
    func testRemovedDigestsWithAnEmptyFeedSaysOnlyThat() async throws {
        let install = try await ready(removed: [.digests])
        let feed = try DigestListView.emptyFeed(.noData, context: install.context).inspect()
        XCTAssertNoThrow(try feed.find(text: Self.removedDigests))
        XCTAssertEqual(feed.findAll(ViewType.Button.self).count, 1)
        XCTAssertNoThrow(try feed.find(button: "Bring Back"))
    }

    // MARK: - What Try does besides (C130)

    func testTheRowSaysTryBringsDigestsBack() async throws {
        let install = try await ready(removed: [.digests])
        await install.app.featureManager.enableNow(["people-cards"]) {}
        install.app.featureVisibility.connectedSources = .init(slack: true)
        let modules = install.app.modules
        XCTAssertEqual(modules.tryModule(.people), .turnOn(["slack-digests"]))
        for size in [ModuleNotSetUpView.Size.compact, .full] {
            let row = ModuleNotSetUpView(row: ModuleTable.row(.people), store: modules, size: size)
            XCTAssertNoThrow(try row.inspect().find(text: Self.digestsNote))
            let other = ModuleNotSetUpView(row: ModuleTable.row(.memory), store: modules, size: size)
            XCTAssertThrowsError(try other.inspect().find(text: Self.digestsNote))
        }
    }

    // MARK: - Closed by the organization

    func testClosedModuleIsNotOnHomeAndItsTabSaysWhy() async throws {
        let install = try await ready(policy: ["AllowedSources": ["imap"]]) {
            try TestDatabase.insertPeopleCard($0, summary: "Too few messages", status: "insufficient_data")
        }
        let modules = install.app.modules
        XCTAssertEqual(modules.presence(.people), .closedByOrganization)
        XCTAssertFalse(modules.notSetUp.contains { $0.id == .people })
        XCTAssertFalse(modules.notSetUp.isEmpty)

        for view in [AnyView(TabEmptyState(.people, context: install.context)),
                     AnyView(TabModuleRow(tab: .people, modules: modules))] {
            XCTAssertNoThrow(try view.inspect().find(text: ModuleNotSetUpView.closedLine))
            XCTAssertThrowsError(try view.inspect().find(button: "Try"))
            XCTAssertNoThrow(try view.inspect().find(button: "Remove"))
        }
    }

    // MARK: - Settings (screen 7)

    func testRemovedModulesInSettings() async throws {
        let none = try await ready()
        XCTAssertThrowsError(
            try RemovedModulesSection(modules: none.app.modules).inspect().find(text: RemovedModulesSection.title))

        let all = try await ready(removed: Set(ModuleID.allCases))
        let modules = all.app.modules
        let section = RemovedModulesSection(modules: modules)
        XCTAssertNoThrow(try section.inspect().find(text: RemovedModulesSection.title))
        for row in ModuleTable.rows {
            XCTAssertNoThrow(try section.inspect().find(text: row.name), row.name)
            XCTAssertNoThrow(try section.inspect().find(text: row.sentence), row.name)
        }
        XCTAssertEqual(try section.inspect().findAll(ViewType.Button.self).count, 12)

        let tab = all.app.selectedDestination
        try section.inspect().find(button: "Bring Back").tap()
        await untilObserved { !modules.isRemoved(.workbench) }
        XCTAssertThrowsError(try section.inspect().find(text: "Workbench"))
        XCTAssertEqual(try section.inspect().findAll(ViewType.Button.self).count, 11)
        XCTAssertEqual(all.app.selectedDestination, tab, "Settings opens no tab")
    }

    func testFailedBringBackSaysWhy() async throws {
        let install = try await ready(removed: [.watchman, .ideaFinder])
        let modules = install.app.modules
        try await breakBringBack(install.pool)
        let section = RemovedModulesSection(modules: modules)
        try section.inspect().find(button: "Bring Back").tap()
        await untilObserved { modules.errors[.watchman] != nil }
        let reason = try XCTUnwrap(modules.errors[.watchman])
        XCTAssertEqual(reason, "disk is full", "no SQL in it")
        XCTAssertEqual(try section.inspect().findAll(ViewType.Text.self).filter { try $0.string() == reason }.count, 1)
        XCTAssertTrue(modules.isRemoved(.watchman))
    }

    // MARK: - Every surface at once

    /// One module on every surface that names it.
    private struct Places: Equatable {
        var isInMenu = false
        var isInHidden = false
        var isInRail = false
        var isOnHome = false
        var isLinkedFromHome = false
        var isRemovedInSettings = false
        var opens = false
        var tourSaysRemoved = false
    }

    /// The menu with every section and Hidden open.
    private func menu(_ app: AppState, folded: Bool = false) throws -> InspectableView<ViewType.ClassifiedView> {
        let name = "ModuleSurfacesTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: name))
        addTeardownBlock { defaults.removePersistentDomain(forName: name) }
        for section in SidebarSection.ordered { defaults.set(false, forKey: SidebarView.storageKey(section)) }
        defaults.set(false, forKey: SidebarView.hiddenListKey)
        @Bindable var state = app
        return try SidebarView(selection: $state.selectedDestination, compact: folded, defaults: defaults)
            .environment(app).inspect()
    }

    private func texts(_ view: InspectableView<some Any>) throws -> [String] {
        try view.findAll(ViewType.Text.self).map { try $0.string() }
    }

    private func places(_ app: AppState) throws -> [ModuleID: Places] {
        // The first of the menu's two layouts: the other is the same tabs in a scroll view.
        let labels = try texts(menu(app).find(ViewType.ViewThatFits.self).vStack(0))
        let shown = labels.prefix { !$0.hasPrefix("HIDDEN") }
        let icons = try menu(app, folded: true).findAll(ViewType.Image.self).map { try $0.actualImage().name() }
        let settings = try? texts(RemovedModulesSection(modules: app.modules).inspect())
        let links: [ModuleID: HomeLinkKind] = [.digests: .digests, .catchUp: .catchUp]
        let tour = try tourModules()
        let said = Set(app.welcomeTourHiddenModules(tour).filter { $0.reason == SidebarHiddenReason.removed.text }.map(\.id))
        return Dictionary(uniqueKeysWithValues: ModuleTable.rows.map { row in
            let tab = row.tab.flatMap(SidebarDestination.init(rawValue:))
            return (row.id, Places(
                isInMenu: tab.map { shown.contains($0.title) } ?? false,
                isInHidden: tab.map { labels.dropFirst(shown.count).contains($0.title) } ?? false,
                isInRail: tab.map { icons.contains($0.icon) } ?? false,
                isOnHome: app.homeModuleRows?.modules.contains(row) ?? false,
                isLinkedFromHome: links[row.id].map(app.homeLinksAllowed.contains) ?? false,
                isRemovedInSettings: settings?.contains(row.name) ?? false,
                opens: tab.map { fallback(app, from: $0) == nil } ?? false,
                tourSaysRemoved: row.tab != nil && tour.contains { $0.opens == row.tab && said.contains($0.id) }))
        })
    }

    private func tourModules() throws -> [WelcomeTourModule] {
        let data = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .appendingPathComponent("Sources/WelcomeTourWeb/data")
        return try WelcomeTourData.load(from: data).modules
    }

    private func fallback(_ app: AppState, from tab: SidebarDestination) -> SidebarDestination? {
        SidebarDestination.fallbackDestination(
            current: tab, disabled: app.featureVisibility.disabledFeatureIDs,
            connected: app.featureVisibility.connectedSources, modules: app.moduleTabs)
    }

    /// Nothing set up; Digests is on and waits for a source, so Home links to it.
    private func fresh() async throws -> Install {
        try await ready(off: Set(FeaturesCLI.order).subtracting(["slack-digests", "stream-digests"]))
    }

    private func remove(_ id: ModuleID, _ app: AppState, file: StaticString = #filePath, line: UInt = #line) async {
        let asked = await app.modules.removalDependents(id)
        let result = await app.modules.remove(id, withDependents: false, asked: asked)
        XCTAssertEqual(result, .removed, "\(id)", file: file, line: line)
    }

    private func gone(_ row: ModuleRow) throws -> Places {
        Places(
            isInHidden: row.tab != nil, isRemovedInSettings: true,
            tourSaysRemoved: try row.tab != nil && tourModules().contains { $0.opens == row.tab })
    }

    func testRemovedModuleIsGoneEverywhere() async throws {
        for row in ModuleTable.rows {
            let app = try await fresh().app
            var expected = try places(app)
            let isTab = row.tab != nil
            XCTAssertEqual(
                expected[row.id],
                Places(isInMenu: isTab, isInRail: isTab, isOnHome: true, isLinkedFromHome: row.id == .digests, opens: isTab),
                row.name)

            await remove(row.id, app)
            expected[row.id] = try gone(row)
            XCTAssertEqual(try places(app), expected, "\(row.name) is gone, every other module stays")
        }
    }

    func testBringBackShowsItEverywhere() async throws {
        let app = try await fresh().app
        let before = try places(app)
        for row in ModuleTable.rows { await remove(row.id, app) }
        XCTAssertEqual(try places(app), Dictionary(uniqueKeysWithValues: try ModuleTable.rows.map { ($0.id, try gone($0)) }))
        XCTAssertNil(app.homeModuleRows, "no card, no Connect row either")

        for row in ModuleTable.rows {
            let reason = await app.modules.bringBack(row.id)
            XCTAssertNil(reason, row.name)
        }
        var expected = before
        expected[.digests]?.isLinkedFromHome = false
        XCTAssertEqual(try places(app), expected, "Digests came back off, and Home links to content only")
        await app.modules.runTry(.digests)
        XCTAssertEqual(app.modules.errors, [:])
        XCTAssertTrue(app.homeLinksAllowed.contains(.digests))

        // Pressed in two windows at once: whichever was last, all agree.
        async let removed = app.modules.remove(.catchUp, withDependents: false)
        async let back = app.modules.bringBack(.catchUp)
        _ = await (removed, back)
        let row = ModuleTable.row(.catchUp)
        XCTAssertEqual(
            try places(app)[.catchUp], app.modules.isRemoved(.catchUp) ? try gone(row) : before[.catchUp])
    }

    func testOpenTabOfARemovedModuleGoesHome() async throws {
        for row in ModuleTable.rows {
            guard let tab = row.tab.flatMap(SidebarDestination.init(rawValue:)) else { continue }
            let app = try await fresh().app
            let other: ModuleID = row.id == .statistics ? .catchUp : .statistics
            app.selectedDestination = tab
            await remove(other, app)
            XCTAssertEqual(app.selectedDestination, tab, "\(tab.title) is another module's tab")

            await remove(row.id, app)
            XCTAssertEqual(app.selectedDestination, .home, tab.title)
            await app.modules.bringBack(row.id)
            XCTAssertEqual(app.selectedDestination, .home, "\(tab.title) is back and stays closed")
        }
    }
}
