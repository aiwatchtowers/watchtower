import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The Inbox card pane (Inbox redesign Tasks 9 and 10). Task 9: the
/// automatic selection shows a card without marking it read; only the
/// owner's click writes the read mark (global constraint, STRIP-02).
@MainActor
final class InboxCardPaneTests: XCTestCase {
    private var paths: [String] = []
    private var suites: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        suites.forEach { UserDefaults.standard.removePersistentDomain(forName: $0) }
        paths = []
        suites = []
        super.tearDown()
    }

    func testAutoSelectionDoesNotMarkRead() async throws {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        // Go's case: artifact o1, unread, waits on one of its idea rows.
        let tower = try FeedCaseTransport.seeded("desktop_rows_idea_refs", pool: pool)
        let suite = "InboxCardPaneTests.\(UUID().uuidString)"
        suites.append(suite)
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(),
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: suite)))
        await vm.followWriting(tower)
        let first = try XCTUnwrap(vm.listModel?.groups.first { $0.group == .waiting }?.entries.first)
        XCTAssertEqual(first.cardID, "o1")
        XCTAssertEqual(vm.feedCard("o1")?.unread, true)

        // Entering the Inbox selects the first waiting row and shows its card.
        vm.autoSelect()
        XCTAssertEqual(vm.selectedEntryID, first.id)
        XCTAssertEqual(vm.selection, .output(1), "the card is in the pane")
        await vm.refresh()
        XCTAssertFalse(tower.acts.contains { $0.verb == .read }, "the automatic selection writes nothing")

        // The owner's click on it sends one read mark.
        await vm.selectListEntry(first.id, byOwner: true)
        XCTAssertEqual(tower.acts.filter { $0.verb == .read }.map(\.target), ["o1"])
    }
}
