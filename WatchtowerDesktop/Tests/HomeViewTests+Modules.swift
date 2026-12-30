import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Home's "Not set up" card (module surfaces spec, screens 1–5).
@MainActor
extension HomeViewTests {
    /// Home beside the full menu (180 pt and its divider) in a window of the
    /// default size, 1200 x 800, less the page's margins.
    private static let defaultWidth: CGFloat = 1_200 - 181 - 2 * Spacing.hero
    /// The same window less its status bar.
    private static let visibleHeight: CGFloat = 800 - 25

    /// Nothing set up; `liveOnly`: Slack is Live only, so every Slack module
    /// has the workspace app's note.
    private func freshStore(liveOnly: Bool = false) async throws -> (ModuleStateStore, ModuleWorld) {
        let world = ModuleWorld(FeaturesCLI(off: ["tracks", "people-cards", "memory", "briefing", "day-plan", "ideas"]))
        await world.manager.load()
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let store = ModuleStateStore(manager: world.manager, environment: ModuleStateStore.Environment(
            featuresRead: { true }, sourcesRead: { true },
            inputs: {
                var inputs = world.inputs
                inputs?.slackLiveOnly = liveOnly
                return inputs
            },
            policy: { .none }, turnOn: { _ in nil }, restart: {}, open: { _, _ in },
            removalBlocker: { _ in world.blocker }))
        store.start(pool: pool)
        await store.outputsChanged([])
        return (store, world)
    }

    private func moduleRows(_ store: ModuleStateStore) throws -> HomeModuleRows {
        try XCTUnwrap(HomeModuleRows.make(
            notSetUp: store.notSetUp, nextStep: store.tryModule, gettingReady: .hidden, asksForAI: false,
            hasWorkbench: false, showsWatchman: false, connected: .none, policy: .none))
    }

    private func page(
        rows: HomeModuleRows?,
        store: ModuleStateStore,
        showsWatchman: Bool = false,
        onLink: @escaping (HomeLink) -> Void = { _ in }
    ) -> HomeContent {
        let snapshot = HomeSnapshot(
            gettingReady: .hidden, firstSync: nil,
            feed: HomeFeedBuilder.feed(HomeFeedData(), now: Date(), calendar: .current), numbers: HomeNumbers(),
            watchmanOff: true)
        return HomeContent(
            snapshot: snapshot, today: Date(), onLink: onLink, onHideGettingReady: {},
            modules: rows, moduleStore: store, showsWatchman: showsWatchman)
    }

    func testHomeShowsTwoRowsThenMore() async throws {
        let (store, _) = try await freshStore()
        let rows = try moduleRows(store)
        var links: [HomeLink] = []
        let home = page(rows: rows, store: store) { links.append($0) }
        let folded = try texts(home)
        XCTAssertTrue(folded.contains("Not set up"))
        XCTAssertTrue(folded.contains("Connect your sources"))
        XCTAssertTrue(folded.contains("11 more"))
        XCTAssertEqual(try home.inspect().findAll(ModuleNotSetUpView.self).map { try $0.actualView().row.id }, [.workbench])
        try home.inspect().find(button: "Connect").tap()
        XCTAssertEqual(links, [.connect(.anySource)])
        XCTAssertNoThrow(try home.inspect().find(button: "11 more").tap())

        let card = HomeModulesCard(rows: rows, store: store, isUnfolded: true) {}
        XCTAssertNoThrow(try card.inspect().find(button: "Show less"))
        XCTAssertEqual(try card.inspect().findAll(ModuleNotSetUpView.self).count, ModuleTable.rows.count)
        XCTAssertEqual(try card.inspect().findAll(ViewType.Button.self) {
            try $0.labelView().text().string() == "Remove"
        }.count, ModuleTable.rows.count, "Connect has no Remove")
        XCTAssertTrue(try texts(page(rows: rows, store: store)).contains("11 more"), "Home opened again is folded")

        let few = HomeModuleRows(connect: nil, modules: Array(ModuleTable.rows.prefix(2)), watchmanWaits: false)
        XCTAssertThrowsError(try HomeModulesCard(rows: few, store: store) {}.inspect().find(button: "0 more"))
        XCTAssertFalse(try texts(page(rows: nil, store: store)).contains("Not set up"))
    }

    func testWatchmanBlockGoesWithItsFlag() async throws {
        let (store, _) = try await freshStore()
        XCTAssertThrowsError(try page(rows: nil, store: store).inspect().find(WatchmanHomeRow.self))
        let shown = page(rows: nil, store: store, showsWatchman: true)
        XCTAssertNoThrow(try shown.inspect().find(WatchmanHomeRow.self).find(button: "Turn On"))
    }

    /// The folded card in the default window with every pair of rows, with
    /// and without the workspace app's note, then with a long reason under
    /// both: at most 15% of Home.
    func testHomeSuggestionsTakeAtMost15Percent() async throws {
        for liveOnly in [false, true] {
            let (store, world) = try await freshStore(liveOnly: liveOnly)
            for failed in [false, true] {
                if failed {
                    world.blocker = String(repeating: "The database is busy. Try again. ", count: 6)
                    for row in ModuleTable.rows { _ = await store.removalDependents(row.id) }
                    XCTAssertEqual(store.errors.count, ModuleTable.rows.count)
                }
                let sentence = try XCTUnwrap(try moduleRows(store).connect)
                var tallest: (CGFloat, String) = (0, "")
                for first in ModuleTable.rows {
                    let pairs = ModuleTable.rows.filter { $0.id != first.id }.map { [first, $0] }
                    let cards = pairs.map { HomeModuleRows(connect: nil, modules: $0 + ModuleTable.rows, watchmanWaits: false) }
                        + [HomeModuleRows(connect: sentence, modules: [first] + ModuleTable.rows, watchmanWaits: false)]
                    for rows in cards {
                        let height = height(rows, store, width: Self.defaultWidth)
                        if height > tallest.0 { tallest = (height, rows.shown(isUnfolded: false).map(\.name).joined(separator: " + ")) }
                    }
                }
                XCTAssertGreaterThan(tallest.0, 60, "measured")
                XCTAssertLessThanOrEqual(tallest.0, Self.visibleHeight * 0.15, "\(tallest.1), live: \(liveOnly), failed: \(failed)")
            }
        }
    }

    /// The folded card has room for one of the two.
    func testTheReasonTakesTheNotesPlaceInTheFoldedCard() async throws {
        let (store, world) = try await freshStore(liveOnly: true)
        let note = FeatureReadiness.line(.needsFullSlack)
        XCTAssertEqual(store.tryModule(.statistics), .connectFullSlack)
        let rows = HomeModuleRows(connect: nil, modules: [ModuleTable.row(.statistics)], watchmanWaits: false)
        XCTAssertTrue(try texts(HomeModulesCard(rows: rows, store: store) {}).contains(note))

        world.blocker = "The database is busy."
        _ = await store.removalDependents(.statistics)
        let folded = try texts(HomeModulesCard(rows: rows, store: store) {})
        XCTAssertTrue(folded.contains("The database is busy."))
        XCTAssertFalse(folded.contains(note))
        let unfolded = try texts(HomeModulesCard(rows: rows, store: store, isUnfolded: true) {})
        XCTAssertTrue(unfolded.contains(note) && unfolded.contains("The database is busy."))
    }

    /// Below the breakpoint the two places stack: the whole card is two rows high.
    func testModulesCardStacksInOneColumn() async throws {
        let (store, _) = try await freshStore()
        let rows = try moduleRows(store)
        let wide = height(rows, store, width: HomeContent.twoColumnWidth)
        let narrow = height(rows, store, width: HomeContent.twoColumnWidth - 1)
        XCTAssertGreaterThan(narrow, wide + Spacing.medium)
    }

    private func height(_ rows: HomeModuleRows, _ store: ModuleStateStore, width: CGFloat) -> CGFloat {
        let card = HomeModulesCard(rows: rows, store: store) {}.frame(width: width)
        return NSHostingView(rootView: card).fittingSize.height
    }

    func testModuleRowsStandInPairsAndStackWhenNarrow() {
        let layout = HomeModulesLayout(columnSpacing: 20, rowSpacing: 12)
        let heights: [CGFloat] = [40, 50, 30]
        let wide = layout.frames(width: 920, count: 3) { index, _ in heights[index] }
        XCTAssertEqual(wide, [
            CGRect(x: 0, y: 0, width: 450, height: 40), CGRect(x: 470, y: 0, width: 450, height: 50),
            CGRect(x: 0, y: 62, width: 450, height: 30)
        ])
        let narrow = layout.frames(width: 700, count: 3) { index, _ in heights[index] }
        XCTAssertEqual(narrow.map(\.minY), [0, 52, 114])
        XCTAssertTrue(narrow.allSatisfy { $0.width == 700 && $0.minX == 0 })
    }
}
