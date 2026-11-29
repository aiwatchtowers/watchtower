import AppKit
import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// "Inbox ⌄ <filter>" and its menu (Inbox redesign Task 9, mockup §3): the
/// filters, the folders with their counts, New Folder…, Learned Rules,
/// Assistant Profile and Show Hidden Folders; the header's filter name and
/// "+"; the filter as `inbox.folder` keeps it (N3), every old value mapped;
/// and the feed request, which never names a folder (the list filters on
/// the client).
@MainActor
final class InboxListSwitcherTests: XCTestCase {
    private var paths: [String] = []
    private var suites: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        suites.forEach { UserDefaults.standard.removePersistentDomain(forName: $0) }
        paths = []
        suites = []
        super.tearDown()
    }

    private func defaults() throws -> UserDefaults {
        let suite = "InboxListSwitcherTests.\(UUID().uuidString)"
        suites.append(suite)
        return try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    private func follow(
        _ feed: Feed, defaults: UserDefaults? = nil
    ) async throws -> (vm: ActionStripViewModel, tower: FeedCaseTransport) {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let tower = try FeedCaseTransport.serving(feed, pool: pool)
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: try defaults ?? self.defaults(),
                                      clock: { InboxListFeeds.now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        return (vm, tower)
    }

    /// The mockup's menu: Release acme 2.0 with 2 waiting, Team with 4 cards
    /// none waiting, Digests empty.
    private func menuFeed() throws -> Feed {
        let folders = [
            InboxListFeeds.root,
            InboxListFeeds.folder(2, kind: .approvals, title: "Needs approval", count: 4, waiting: 4),
            InboxListFeeds.folder(10, title: "Release acme 2.0", position: 1, count: 2, waiting: 2),
            InboxListFeeds.folder(11, title: "Team", position: 2, count: 4),
            InboxListFeeds.folder(12, title: "Digests", position: 3)
        ]
        var mockup = try InboxListFeeds.mockup()
        mockup.folders = folders
        // Waiting for me's card is filed in Release acme 2.0: All lists it (P1).
        let threads = try XCTUnwrap(mockup.cards.firstIndex { $0.id == "o7" })
        mockup.cards[threads].folderID = 10
        return mockup
    }

    func testMenuItems() async throws {
        let (vm, _) = try await follow(try menuFeed())
        let filters = InboxSwitcherFilters.entries(vm)
        XCTAssertEqual(filters.map(\.title), ["All", "Needs approval", "Waiting for me"])
        XCTAssertEqual(filters.map(\.count), [6, 4, 2], "All is the badge; Waiting for me its waiting rows")
        XCTAssertTrue(filters.allSatisfy(\.countIsWaiting))

        let rows = vm.folderMenu.content.rows.filter { $0.kind == .owner }
        XCTAssertEqual(rows.map(\.title), ["Release acme 2.0", "Team", "Digests"])
        XCTAssertEqual(rows.map(\.waiting), [2, 0, 0])
        XCTAssertEqual(rows.map(\.count), [2, 4, 0])

        let sut = InboxListSwitcherMenu(vm: vm)
        for title in ["All", "Needs approval", "Waiting for me", "Release acme 2.0", "Team", "Digests",
                      "New Folder…", "Learned Rules", "Assistant Profile", "Show Hidden Folders"] {
            XCTAssertNoThrow(try sut.inspect().find(text: title), title)
        }
        XCTAssertThrowsError(try sut.inspect().find(text: "Inbox"), "the root is All, not a folder row")
    }

    /// Learned Rules (INBOX-05) and Assistant Profile open from the menu in
    /// the card pane.
    func testMenuOpensLearnedRulesAndProfile() async throws {
        let (vm, _) = try await follow(try menuFeed())
        var opened: [InboxAuxPane] = []
        let sut = InboxListSwitcherMenu(vm: vm) { opened.append($0) }
        try sut.inspect().find(button: "Learned Rules").tap()
        try sut.inspect().find(button: "Assistant Profile").tap()
        XCTAssertEqual(opened, [.learnedRules, .profile])
    }

    func testPickingAFolderSetsTheHeaderFilterName() async throws {
        let (vm, _) = try await follow(try menuFeed())
        XCTAssertNoThrow(try InboxListPanel(vm: vm, now: InboxListFeeds.now).inspect().find(text: "All"))

        let sut = InboxListSwitcherMenu(vm: vm)
        try sut.inspect().find(InboxFolderMenu.self).actualView().onAction(.select(10))
        XCTAssertEqual(vm.listFilter, .folder(10))
        XCTAssertNoThrow(try InboxListPanel(vm: vm, now: InboxListFeeds.now).inspect().find(text: "Release acme 2.0"))

        try InboxListSwitcherMenu(vm: vm).inspect().find(button: "Needs approval").tap()
        XCTAssertEqual(vm.listFilter, .needsApproval)
        XCTAssertNoThrow(try InboxListPanel(vm: vm, now: InboxListFeeds.now).inspect().find(text: "Needs approval"))
    }

    func testPlusOpensNewAutomation() async throws {
        let (vm, _) = try await follow(try menuFeed())
        var opened = 0
        // Labeled: the panel's last closure is onSelect, not "+".
        // swiftlint:disable:next trailing_closure
        let sut = InboxListPanel(vm: vm, now: InboxListFeeds.now, onNewAutomation: { opened += 1 })
        try sut.inspect().find(viewWithAccessibilityLabel: "New Automation").button().tap()
        XCTAssertEqual(opened, 1)
    }

    // MARK: - N3: the filter in `inbox.folder`

    func testStoredFilterMapsEveryOldValue() async throws {
        let tree = InboxFolderTree(revision: 1, folders: [
            InboxFolder(id: 1, kind: .root, parentID: nil, slug: "inbox", title: "Inbox"),
            InboxFolder(id: 2, kind: .approvals, parentID: 1, slug: "needs-approval", title: "Needs approval"),
            InboxFolder(id: 10, kind: .owner, parentID: 1, slug: "release", title: "Release")
        ])
        typealias Model = ActionStripViewModel
        XCTAssertEqual(Model.storedFilter(nil, tree: tree), .all, "nothing stored")
        XCTAssertEqual(Model.storedFilter(NSNumber(value: Int64(2)), tree: tree), .needsApproval, "the old Needs approval")
        XCTAssertEqual(Model.storedFilter(NSNumber(value: Int64(10)), tree: tree), .folder(10), "an old owner folder")
        XCTAssertEqual(Model.storedFilter(NSNumber(value: Int64(99)), tree: tree), .all, "a folder gone since")
        XCTAssertEqual(Model.storedFilter(NSNumber(value: Int64(1)), tree: tree), .all, "the old root is All")
        XCTAssertEqual(Model.storedFilter("waiting-for-me", tree: tree), .waitingForMe)
        XCTAssertEqual(Model.storedFilter("needs-approval", tree: tree), .needsApproval)
        XCTAssertEqual(Model.storedFilter("all", tree: tree), .all)
        XCTAssertEqual(Model.storedFilter("something newer", tree: tree), .all)
        for filter in [InboxListFilter.all, .needsApproval, .waitingForMe, .folder(10)] {
            XCTAssertEqual(Model.storedFilter(Model.storedValue(filter), tree: tree), filter, "\(filter) round-trips")
        }
        XCTAssertTrue(Model.storedValue(.folder(10)) is NSNumber, "an old build still reads a folder as its id")
    }

    func testStoredValueOfTheOldBuildOpensItsFolder() async throws {
        let defaults = try defaults()
        // What the old build wrote on picking folder 10.
        defaults.set(Int64(10), forKey: ActionStripViewModel.folderKey)
        let (vm, _) = try await follow(try menuFeed(), defaults: defaults)
        XCTAssertEqual(vm.listFilter, .folder(10))

        vm.setListFilter(.waitingForMe)
        XCTAssertEqual(defaults.object(forKey: ActionStripViewModel.folderKey) as? String, "waiting-for-me")
        vm.setListFilter(.all)
        XCTAssertEqual(defaults.object(forKey: ActionStripViewModel.folderKey) as? String, "all")
    }

    func testOldNeedsApprovalValueAndAGoneFolder() async throws {
        let needs = try defaults()
        needs.set(Int64(2), forKey: ActionStripViewModel.folderKey)
        let needsVM = try await follow(try menuFeed(), defaults: needs).vm
        XCTAssertEqual(needsVM.listFilter, .needsApproval)

        let gone = try defaults()
        gone.set(Int64(42), forKey: ActionStripViewModel.folderKey)
        let goneVM = try await follow(try menuFeed(), defaults: gone).vm
        XCTAssertEqual(goneVM.listFilter, .all)

        let fresh = try await follow(try menuFeed()).vm
        XCTAssertEqual(fresh.listFilter, .all, "the default")
    }

    // MARK: - The feed request

    func testFeedRequestNamesNoFolderAndCarriesTheZone() async throws {
        let (vm, tower) = try await follow(try menuFeed())
        let sent = try XCTUnwrap(tower.feedRequests.last)
        XCTAssertNil(sent.folder)
        XCTAssertEqual(sent.tz, TimeZone.current.identifier)
        for filter in [InboxListFilter.all, .waitingForMe, .needsApproval, .folder(10)] {
            vm.setListFilter(filter)
            XCTAssertNil(vm.feedRequest().folder, "\(filter) filters on the client")
            XCTAssertEqual(vm.feedRequest().tz, TimeZone.current.identifier)
        }
    }

    // MARK: - Drawn at the edges (was InboxFolderViewsTests)

    func testEveryNoteStateRenders() throws {
        let states: [NeedsApprovalNoteContent] = [
            .init(state: .off), .init(state: .stopped), .init(state: .lastRunFailed),
            .init(state: .off, failure: "Feature changes are being applied in Settings — try again"),
            .init(state: .stopped, failure: "watchtower exited with error: database is locked")
        ]
        for content in states {
            try assertRenders(NeedsApprovalNote(content: content), width: 640)
        }
    }

    // MARK: - The folder menu

    func testMenuRendersWithNoRowsOneDeepRowAndAHundredRows() throws {
        try assertRenders(InboxFolderMenu(content: InboxFolderMenuContent(rows: [])), width: 220)
        let deep = InboxFolderRow(id: 9, kind: .owner, title: "A folder three levels down with a long title",
                                  icon: "bolt", depth: 3, count: 12)
        try assertRenders(InboxFolderMenu(content: InboxFolderMenuContent(rows: tree + [deep], selection: 9)),
                          width: 220)
        let many = (0..<100).map { index in
            InboxFolderRow(id: Int64(100 + index), kind: .owner, title: "Folder \(index)", icon: "",
                           depth: 1 + index % 3, count: index)
        }
        let hundred = InboxFolderMenu(content: InboxFolderMenuContent(rows: [tree[0], tree[1]] + many))
        // In a column 400 pt tall the tree scrolls: the menu fits the
        // column (a plain VStack of a hundred rows would ask for ~3 000 pt),
        // so New Folder and the note stay on screen.
        let column = CGSize(width: 220, height: 400)
        let fitted = NSHostingController(rootView: hundred).sizeThatFits(in: column)
        XCTAssertTrue(fitted.height.isFinite)
        XCTAssertLessThanOrEqual(fitted.height, column.height, "the rows must scroll, not grow the column")
        try assertRenders(hundred, size: column)
    }

    // MARK: - Helpers

    private let tree = [
        InboxFolderRow(id: 1, kind: .root, title: "Inbox", icon: "", depth: 0, count: 9),
        InboxFolderRow(id: 2, kind: .approvals, title: "Needs approval", icon: "", depth: 1, count: 3),
        InboxFolderRow(id: 3, kind: .owner, title: "Release", icon: "flag", depth: 1, count: 2),
        InboxFolderRow(id: 4, kind: .owner, title: "Blockers", icon: "shippingbox", depth: 2, count: 1)
    ]

    /// Lays the view out at `width` and its own height and draws it: not
    /// blank, not zero-sized.
    private func assertRenders(
        _ view: some View, width: CGFloat, file: StaticString = #filePath, line: UInt = #line
    ) throws {
        let height = ViewRenderProbe.fittingHeight(view, width: width)
        XCTAssertGreaterThan(height, 0, file: file, line: line)
        try assertRenders(view, size: CGSize(width: width, height: height), file: file, line: line)
    }

    /// Draws the view at `size`: not blank.
    private func assertRenders(
        _ view: some View, size: CGSize, file: StaticString = #filePath, line: UInt = #line
    ) throws {
        let bitmap = try ViewRenderProbe(size: NSSize(width: size.width, height: max(size.height, 1)))
            .render(view, try XCTUnwrap(NSAppearance(named: .aqua)))
        XCTAssertGreaterThan(Self.distinctColours(bitmap, limit: 2), 1, "the view drew nothing", file: file,
                             line: line)
    }

    /// Distinct raw RGBA values in `bitmap`, counting up to `limit` only
    /// (`DesignShotsTests`' blank check).
    private static func distinctColours(_ bitmap: NSBitmapImageRep, limit: Int) -> Int {
        guard let data = bitmap.bitmapData else { return 0 }
        let bytesPerPixel = bitmap.bitsPerPixel / 8
        var seen = Set<UInt32>()
        for y in 0..<bitmap.pixelsHigh {
            let row = data + y * bitmap.bytesPerRow
            for x in 0..<bitmap.pixelsWide {
                let pixel = row + x * bytesPerPixel
                seen.insert(UInt32(pixel[0]) << 24 | UInt32(pixel[1]) << 16 | UInt32(pixel[2]) << 8 | UInt32(pixel[3]))
                if seen.count >= limit { return seen.count }
            }
        }
        return seen.count
    }
}
