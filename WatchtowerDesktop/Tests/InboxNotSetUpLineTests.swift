import AppKit
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// "Not set up: …" at the end of the Mac's Inbox list (quiet start spec §2.4,
/// D30, C32; design 2026-12-31, C160–C164).
@MainActor
final class InboxNotSetUpLineTests: XCTestCase {
    private static let switches: Set<String> = ["briefing", "day-plan", "ideas", "tracks"]
    private static let all = "Not set up: Morning brief, Idea finder, Track my threads"
    /// The list panel's height in a window of the default size (1200 x 800)
    /// less its title and status bars.
    private static let visibleHeight: CGFloat = 800 - 28 - 25

    private var window: NSWindow?

    override func setUp() {
        super.setUp()
        setAssistiveClient(true)
    }

    override func tearDown() {
        setAssistiveClient(false)
        window?.close()
        window = nil
        super.tearDown()
    }

    // MARK: - Fixtures

    private func ready(
        off: Set<String> = switches, removed: Set<ModuleID> = [], policy: [String: Any] = [:]
    ) async throws -> ModuleInstall {
        try await .ready(off: off, removed: removed, policy: policy, connected: .init(slack: true, mail: true), in: self)
    }

    private static func setup(_ state: String) -> FeedSetup {
        FeedSetup(state: state, freshStart: "none", freshStartAt: 0, freshStartError: "", waiting: 0)
    }

    private func names(_ install: ModuleInstall, _ state: String = "rules") -> [String] {
        InboxNotSetUpLine.modules(store: install.app.modules, setupState: Self.setup(state)).map(\.name)
    }

    private func line(
        _ install: ModuleInstall, isUnfolded: Bool = false, panelWidth: CGFloat = 340
    ) -> InboxNotSetUpLine {
        InboxNotSetUpLine(store: install.app.modules, setupState: Self.setup("rules"),
                          panelWidth: panelWidth, isUnfolded: isUnfolded)
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).compactMap { try? $0.string() }
    }

    private func height(_ view: some View, width: CGFloat) -> CGFloat {
        NSHostingView(rootView: view.frame(width: width)).fittingSize.height
    }

    private func viewModel(_ feed: Feed) async throws -> ActionStripViewModel {
        let (pool, path) = try TestDatabase.createPool()
        let suite = "InboxNotSetUpLineTests.\(UUID().uuidString)"
        addTeardownBlock {
            TestDatabase.cleanup(path: path)
            UserDefaults.standard.removePersistentDomain(forName: suite)
        }
        let tower = try FeedCaseTransport.serving(feed, pool: pool)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(),
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: suite)),
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        return vm
    }

    // MARK: - Which modules

    func testLineNamesOnlyTheThreeInboxModules() async throws {
        let install = try await ready(off: Set(FeaturesCLI.order))
        XCTAssertGreaterThan(install.app.modules.notSetUp.count, 3, "others are not set up too")
        XCTAssertEqual(names(install), ["Morning brief", "Idea finder", "Track my threads"])
        XCTAssertTrue(try texts(line(install)).contains(Self.all))
    }

    func testNoLineWhileNewOrUnknown() async throws {
        let install = try await ready()
        XCTAssertEqual(names(install, "new"), [])
        XCTAssertEqual(InboxNotSetUpLine.modules(store: install.app.modules, setupState: nil), [], "an older tower")

        let unread = try ModuleInstall.opened(off: Self.switches, in: self)
        XCTAssertEqual(unread.app.modules.presence(.ideaFinder), .unknown)
        XCTAssertEqual(names(unread), [])
    }

    func testLineAfterSkippedToo() async throws {
        let install = try await ready()
        XCTAssertEqual(names(install, "skipped"), names(install, "rules"))
        XCTAssertEqual(names(install, "skipped").count, 3)
    }

    func testLineLeavesOutClosedModules() async throws {
        let noSlack = try await ready(policy: ["AllowedSources": ["imap"]])
        XCTAssertEqual(noSlack.app.modules.presence(.trackMyThreads), .closedByOrganization)
        XCTAssertEqual(names(noSlack), ["Morning brief", "Idea finder"])
    }

    func testNoModulesNoLine() async throws {
        let install = try await ready(removed: [.morningBrief, .ideaFinder, .trackMyThreads])
        XCTAssertEqual(names(install), [])
        XCTAssertEqual(try texts(line(install)), [])
        XCTAssertEqual(try texts(line(install, isUnfolded: true)), [])
    }

    // MARK: - Unfolded

    func testShowUnfoldsCompactRows() async throws {
        let install = try await ready()
        XCTAssertEqual(try line(install).inspect().findAll(ModuleNotSetUpView.self).count, 0)

        let open = line(install, isUnfolded: true)
        XCTAssertNoThrow(try open.inspect().find(button: "Show less"))
        XCTAssertFalse(try texts(open).contains(Self.all))
        let rows = try open.inspect()
            .findAll(ModuleNotSetUpView.self)
            .map { try $0.actualView() }
        XCTAssertEqual(rows.map(\.row.id), [.morningBrief, .ideaFinder, .trackMyThreads])
        XCTAssertEqual(rows.map(\.size), [.compact, .compact, .compact])
        for title in ["Try", "Remove"] {
            XCTAssertEqual(try open.inspect().findAll(ViewType.Button.self) {
                try $0.labelView().text().string() == title
            }.count, 3, title)
        }
    }

    func testRemoveInTheLineRemovesItOnHomeToo() async throws {
        let install = try await ready()
        let modules = install.app.modules
        let row = try line(install, isUnfolded: true).inspect()
            .findAll(ModuleNotSetUpView.self)
            .first { try $0.actualView().row.id == .ideaFinder }
        try XCTUnwrap(row).find(button: "Remove").tap()
        await untilObserved { modules.isRemoved(.ideaFinder) }
        XCTAssertFalse(modules.notSetUp.contains { $0.id == .ideaFinder }, "Home reads the same list")
        XCTAssertEqual(names(install), ["Morning brief", "Track my threads"])
        XCTAssertTrue(modules.removed.contains { $0.id == .ideaFinder }, "Settings offers Bring Back")
    }

    func testTheReasonOfAFailedPressIsInItsRow() async throws {
        let install = try await ready()
        try await install.pool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER stays BEFORE INSERT ON module_state BEGIN SELECT RAISE(ABORT, 'disk is full'); END
                """)
        }
        let result = await install.app.modules.remove(.ideaFinder, withDependents: false)
        XCTAssertNotEqual(result, .removed)
        XCTAssertTrue(try texts(line(install, isUnfolded: true)).contains { $0.contains("disk is full") })
        XCTAssertEqual(names(install).count, 3)
    }

    // MARK: - Room

    /// The folded line with all three names, at every width of the panel.
    func testInboxSuggestionsTakeAtMost15Percent() async throws {
        let install = try await ready()
        for width in stride(from: CGFloat(280), through: 480, by: 20) {
            let height = height(line(install, panelWidth: width), width: width)
            XCTAssertGreaterThan(height, 10, "measured")
            XCTAssertLessThanOrEqual(height, Self.visibleHeight * 0.15, "\(width)")
        }
    }

    /// C164: the names take a second line where one is too short for them.
    func testTheNamesWrap() async throws {
        let install = try await ready()
        XCTAssertGreaterThan(height(line(install), width: 280), height(line(install), width: 700) + 8)
    }

    /// C164: a sentence takes the lines it needs; Try and Remove go under it
    /// in a narrow panel.
    func testNoSentenceIsCutAtAnyPanelWidth() async throws {
        let install = try await ready()
        for (width, size) in [(280, .stacked), (339, .stacked), (340, .compact), (480, .compact)]
            as [(CGFloat, ModuleNotSetUpView.Size)] {
            let rows = try line(install, isUnfolded: true, panelWidth: width).inspect()
                .findAll(ModuleNotSetUpView.self)
                .map { try $0.actualView() }
            XCTAssertEqual(rows.map(\.size), [size, size, size], "\(width)")
            XCTAssertTrue(rows.allSatisfy { $0.sentenceLines == nil }, "\(width)")
        }

        let row = ModuleTable.row(.trackMyThreads)
        func height(_ size: ModuleNotSetUpView.Size, lines: Int?, width: CGFloat) -> CGFloat {
            self.height(ModuleNotSetUpView(row: row, store: install.app.modules, size: size, sentenceLines: lines), width: width)
        }
        XCTAssertGreaterThan(height(.compact, lines: nil, width: 220), height(.compact, lines: 2, width: 220))
        // Four lines or more at 100 pt, against one.
        XCTAssertGreaterThan(height(.stacked, lines: nil, width: 100), height(.stacked, lines: nil, width: 480) + 30)
    }

    /// The Inbox's own needs change nothing on Home.
    func testHomeKeepsItsRows() async throws {
        let install = try await ready()
        let rows = HomeModuleRows(connect: nil, modules: install.app.modules.notSetUp, watchmanWaits: false)
        let card = HomeModulesCard(rows: rows, store: install.app.modules, isUnfolded: true) {}
        let shown = try card.inspect()
            .findAll(ModuleNotSetUpView.self)
            .map { try $0.actualView() }
        XCTAssertFalse(shown.isEmpty)
        XCTAssertTrue(shown.allSatisfy { $0.size == .compact && $0.sentenceLines == 2 })
    }

    // MARK: - In the list panel

    private func host(_ vm: ActionStripViewModel, _ install: ModuleInstall, height: CGFloat = 600) -> NSView {
        host(InboxListPanel(vm: vm, now: InboxListFeeds.now), install, width: 340, height: height)
    }

    private func host(_ content: some View, _ install: ModuleInstall, width: CGFloat, height: CGFloat) -> NSView {
        window?.close()
        let size = NSRect(x: 0, y: 0, width: width, height: height)
        let view = NSHostingView(rootView: content.environment(install.app).frame(width: size.width, height: size.height))
        view.frame = size
        let window = NSWindow(contentRect: size, styleMask: [.titled], backing: .buffered, defer: false)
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

    private func first(_ text: String, in view: NSView) -> AnyObject? {
        elements(view).first { words($0).contains(text) }
    }

    /// From the panel's bottom edge to that of the first element whose words
    /// hold `text`; a button's mark ("▸") may be one of its words.
    private func bottom(_ text: String, in view: NSView) throws -> CGFloat {
        let element = try XCTUnwrap(elements(view).first { words($0).contains { $0.contains(text) } }, text)
        let frame: NSRect = try XCTUnwrap(element.accessibilityFrame?())
        let panel = try XCTUnwrap(view.window).convertToScreen(view.convert(view.bounds, to: nil))
        return frame.minY - panel.minY
    }

    /// Counts turns of the main actor, not time.
    private func until(_ what: String, in view: NSView, _ condition: () throws -> Bool) async rethrows {
        for _ in 0..<3_000 {
            view.layoutSubtreeIfNeeded()
            if try condition() { return }
            await Task.yield()
        }
        XCTFail("never happened: \(what)")
    }

    func testAShortListKeepsTheLineAtThePanelsBottom() async throws {
        let install = try await ready()
        let vm = try await viewModel(try InboxListFeeds.withFolded(rows: 2, total: 2, state: "skipped"))
        let view = host(vm, install, height: 900)
        await until("the line is shown", in: view) { first(Self.all, in: view) != nil }
        let line = try bottom(Self.all, in: view)
        XCTAssertTrue((0...40).contains(line), "\(line)")
        XCTAssertGreaterThan(try bottom("Folded by your rules · 2", in: view), line + 40)
    }

    func testOnlyUnderAllAndAfterSetup() async throws {
        let install = try await ready()
        let vm = try await viewModel(try InboxListFeeds.withFolded(rows: 2, total: 2))
        let view = host(vm, install)
        await until("the line is shown", in: view) { first(Self.all, in: view) != nil }
        vm.setListFilter(.needsApproval)
        await until("not under Needs approval", in: view) { first(Self.all, in: view) == nil }

        let new = try await viewModel(try InboxListFeeds.withFolded(rows: 2, total: 2, state: "new"))
        let newView = host(new, install)
        await until("the list is shown", in: newView) { first("Today", in: newView) != nil || first("TODAY", in: newView) != nil }
        XCTAssertNil(first(Self.all, in: newView))
    }

    /// "The Inbox is not set up yet" and the modules' line are never there
    /// together. Right after a save the setup knows before the feed does:
    /// neither is shown, then the modules' line comes and stays.
    func testNeverBesideTheInboxsOwnLine() async throws {
        let install = try await ready()
        let own = InboxSetupLine.notSetUp
        func lines(_ view: NSView) -> [Bool] {
            [own, Self.all].map { text in elements(view).contains { words($0).contains { $0.contains(text) } } }
        }
        func inbox(_ vm: ActionStripViewModel, _ setup: InboxSetupViewModel) -> NSView {
            var tab = ActionStripActionsView(
                vm: vm, cheatSheetRows: [], feature: .off, isEnabling: false, featureError: nil,
                onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
            tab.now = InboxListFeeds.now
            tab.setup = setup
            return host(tab, install, width: 1_000, height: 700)
        }

        let new = try await viewModel(try InboxListFeeds.withFolded(rows: 2, total: 2, state: "new"))
        let before = inbox(new, try await InboxSetupSample.on(.words).model)
        await until("only the Inbox's own line", in: before) { lines(before) == [true, false] }

        let saved = InboxSetupSample(state: "rules")
        await saved.model.load()
        let after = inbox(new, saved.model)
        await until("the list is shown", in: after) { first("Today", in: after) != nil || first("TODAY", in: after) != nil }
        XCTAssertEqual(lines(after), [false, false])
        new.receiveTowerFeed(try InboxListFeeds.withFolded(rows: 2, total: 2))
        var seen: [[Bool]] = []
        for _ in 0..<300 {
            after.layoutSubtreeIfNeeded()
            let now = lines(after)
            if seen.last != now { seen.append(now) }
            await Task.yield()
        }
        XCTAssertEqual(seen.last, [false, true])
        XCTAssertLessThanOrEqual(seen.count, 2, "it blinks: \(seen)")
    }

    /// C162: the line is the list's end, so its rows would open out of sight.
    func testShowBringsTheRowsIntoView() async throws {
        let install = try await ready()
        let vm = try await viewModel(try InboxListFeeds.withFolded(rows: 2, total: 2))
        let view = host(vm, install, height: 260)
        await until("the line is there", in: view) { first("Show", in: view) != nil }
        // Without the scroll's animation: it stands still while the Mac's display is off.
        let show = try XCTUnwrap(first("Show", in: view))
        var still = Transaction()
        still.disablesAnimations = true
        withTransaction(still) { _ = show.accessibilityPerformPress?() }
        try await until("the last row is in view", in: view) {
            guard first("Track my threads", in: view) != nil else { return false }
            return try bottom("keeps a track of each", in: view) >= 0
        }

        _ = try XCTUnwrap(first("Show less", in: view)).accessibilityPerformPress?()
        await until("the rows are folded", in: view) { first(Self.all, in: view) != nil }
        XCTAssertNil(first("Try", in: view))
    }

    /// The list is laid out in the panel's own height; it still opens on the
    /// selected row.
    func testALongListOpensOnItsSelectedRow() async throws {
        let install = try await ready()
        let vm = try await viewModel(InboxListFeeds.feed(cards: try (1...30).map {
            try InboxListFeeds.approval("a\($0)", title: "Create target “Task \($0)”")
        }))
        await vm.selectListEntry("a30", byOwner: false)
        let view = host(vm, install, height: 300)
        try await until("the selected row is in view", in: view) {
            guard elements(view).contains(where: { words($0).contains { $0.contains("Task 30") } }) else { return false }
            return try (0...300).contains(bottom("Task 30", in: view))
        }
    }
}
