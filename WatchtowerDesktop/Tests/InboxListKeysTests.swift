import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The list panel's ↑/↓ over the Older fold (Home switches §8 "Keys"): the
/// rows of a closed fold are skipped, as a folded Earlier's are, and the
/// fold line is never a row.
@MainActor
final class InboxListKeysTests: XCTestCase {
    private var paths: [String] = []
    private var suites: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        suites.forEach { UserDefaults.standard.removePersistentDomain(forName: $0) }
        paths = []
        suites = []
        super.tearDown()
    }

    private func following(_ feed: Feed) async throws -> ActionStripViewModel {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let suite = "InboxListKeysTests.\(UUID().uuidString)"
        suites.append(suite)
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

    /// Rows a1, a2 (New) and a fold of a3, a4, a5.
    func testArrowsSkipClosedOlderFold() async throws {
        let vm = try await following(try InboxListFeeds.olderFold())
        XCTAssertEqual(vm.shownListEntries.map(\.id), ["a1", "a2"], "a closed fold's rows are not drawn")
        await vm.selectListEntry("a2", byOwner: true)
        XCTAssertNil(vm.adjacentListEntryID(1), "↓ stops at the last New row")
        XCTAssertNil(vm.selectAdjacentListEntry(1), "nothing moved")
        XCTAssertEqual(vm.selectedEntryID, "a2")
        XCTAssertFalse(vm.olderOpen)

        vm.toggleOlderFold()
        XCTAssertEqual(vm.shownListEntries.map(\.id), ["a1", "a2", "a3", "a4", "a5"], "the fold line is not a row")
        XCTAssertEqual(vm.adjacentListEntryID(1), "a3")
        await vm.selectAdjacentListEntry(1)?.value
        XCTAssertEqual(vm.selectedEntryID, "a3")
        XCTAssertEqual(vm.adjacentListEntryID(-1), "a2")
        XCTAssertEqual(vm.adjacentListEntryID(2), "a5")
        XCTAssertNil(vm.adjacentListEntryID(3))
    }
}
