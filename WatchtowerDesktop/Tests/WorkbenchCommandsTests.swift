import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// ⌥⌘S is one Workbench-menu item whose title and target follow the page in
/// front (Inbox redesign spec §2 "Keys"): the Inbox's list panel, a
/// workbench's sessions panel, and nothing elsewhere.
@MainActor
final class WorkbenchCommandsTests: XCTestCase {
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
        let suite = "WorkbenchCommandsTests.\(UUID().uuidString)"
        suites.append(suite)
        return try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    func testPanelToggleFollowsThePage() throws {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)

        // The Inbox in front: the list panel.
        let inboxDefaults = try defaults()
        let strip = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: inboxDefaults)
        let inbox = InboxMenuContext(vm: strip)
        var item = PanelToggleItem.current(workbench: nil, inbox: inbox)
        XCTAssertEqual(item.title, "Hide List Panel")
        XCTAssertTrue(item.isEnabled)
        item.toggle?()
        XCTAssertTrue(strip.listPanelHidden)
        XCTAssertEqual(inboxDefaults.object(forKey: "inbox.listPanelHidden") as? Bool, true, "remembered per viewer")
        item = PanelToggleItem.current(workbench: nil, inbox: inbox)
        XCTAssertEqual(item.title, "Show List Panel")
        item.toggle?()
        XCTAssertFalse(strip.listPanelHidden)

        // A workbench in front: the sessions panel, as before.
        let workbenches = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: try defaults())
        let workbench = WorkbenchMenuContext(vm: workbenches) {}
        let shownBefore = workbenches.panelVisible
        item = PanelToggleItem.current(workbench: workbench, inbox: nil)
        XCTAssertEqual(item.title, shownBefore ? "Hide Sessions Panel" : "Show Sessions Panel")
        item.toggle?()
        XCTAssertEqual(workbenches.panelVisible, !shownBefore)
        XCTAssertFalse(strip.listPanelHidden, "the Inbox's panel is not touched")

        // The Go to… palette open over a workbench: nothing to toggle.
        let palette = WorkbenchMenuContext(vm: workbenches, paletteOpen: true) {}
        XCTAssertFalse(PanelToggleItem.current(workbench: palette, inbox: nil).isEnabled)

        // Any other page: the item is there, disabled.
        let none = PanelToggleItem.current(workbench: nil, inbox: nil)
        XCTAssertFalse(none.isEnabled)
        XCTAssertNil(none.toggle)
    }
}
