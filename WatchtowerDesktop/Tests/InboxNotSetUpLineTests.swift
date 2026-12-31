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
        let folded = line(install)
        XCTAssertNoThrow(try folded.inspect().find(button: "Show").tap())
        XCTAssertEqual(try folded.inspect().findAll(ModuleNotSetUpView.self).count, 0)

        let open = line(install, isUnfolded: true)
        XCTAssertNoThrow(try open.inspect().find(button: "Show less"))
        XCTAssertFalse(try texts(open).contains(Self.all))
        let rows = try open.inspect().findAll(ModuleNotSetUpView.self).map { try $0.actualView() }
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
        let row = try line(install, isUnfolded: true).inspect().findAll(ModuleNotSetUpView.self)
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

    /// C164: the same row without a line limit is not taller.
    func testNoSentenceIsCutAtAnyPanelWidth() async throws {
        let install = try await ready()
        let store = install.app.modules
        for width in stride(from: CGFloat(280), through: 480, by: 10) {
            let size = InboxNotSetUpLine.rowSize(panelWidth: width)
            XCTAssertEqual(size, width < 340 ? .stacked : .compact, "\(width)")
            guard size == .compact else { continue }
            for id in InboxNotSetUpLine.moduleIDs {
                let row = ModuleTable.row(id)
                let buttons = HStack(spacing: Spacing.regular) {
                    Button("Try") {}.buttonStyle(.kitSecondary)
                    Button("Remove") {}.buttonStyle(.kitQuiet)
                }.controlSize(.small)
                let taken = NSHostingView(rootView: buttons).fittingSize.width + 2 * Spacing.regular + 2 * Spacing.medium
                let sentence = Text(row.sentence).font(.caption)
                XCTAssertLessThanOrEqual(
                    height(sentence.fixedSize(horizontal: false, vertical: true), width: width - taken),
                    height(Text("a\nb").font(.caption), width: width) + 1, "\(row.name) at \(width)")
            }
        }
        // Stacked, a sentence has no limit and the buttons stand under it.
        let row = ModuleTable.row(.trackMyThreads)
        XCTAssertGreaterThan(
            height(ModuleNotSetUpView(row: row, store: store, size: .stacked), width: 256),
            height(ModuleNotSetUpView(row: row, store: store, size: .compact), width: 256))
    }

    // MARK: - In the list panel

    private func host(_ vm: ActionStripViewModel, _ install: ModuleInstall, height: CGFloat = 600) -> NSView {
        window?.close()
        let size = NSRect(x: 0, y: 0, width: 340, height: height)
        let panel = InboxListPanel(vm: vm, now: InboxListFeeds.now).environment(install.app)
        let view = NSHostingView(rootView: panel.frame(width: size.width, height: size.height))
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

    /// From the panel's bottom edge to the element's.
    private func bottom(_ text: String, in view: NSView) throws -> CGFloat {
        let element = try XCTUnwrap(first(text, in: view), text)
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

    /// C162: the line is the list's end, so its rows would open out of sight.
    func testShowBringsTheRowsIntoView() async throws {
        let install = try await ready()
        let vm = try await viewModel(try InboxListFeeds.withFolded(rows: 2, total: 2))
        let view = host(vm, install, height: 260)
        await until("the line is there", in: view) { first("Show", in: view) != nil }
        _ = try XCTUnwrap(first("Show", in: view)).accessibilityPerformPress?()
        try await until("the last row is in view", in: view) {
            guard first("Track my threads", in: view) != nil else { return false }
            return try bottom("Track my threads", in: view) >= 0
        }
    }
}
