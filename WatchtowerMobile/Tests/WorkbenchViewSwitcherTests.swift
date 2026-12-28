import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// The workbench title switcher (#3058): the workbench list, then Project Setup…, which opens Project setup for the
/// selected workbench — the gear went with the Watchman segment. A hosted SwiftUI `Menu` never shows its items (its
/// UIKit menu is filled only on a real presentation), so the real `WorkbenchView` draws the same items inline
/// (`inlineSwitcher`), wired to its own selection, open flag and destination, and the test taps them there.
@MainActor
final class WorkbenchViewSwitcherTests: XCTestCase {
    func testProjectSetupItemOpensSetup() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let workbenches = root.env.workbenchReplica.snapshot.orderedWorkbenches.map(\.id)
        XCTAssertTrue(workbenches.contains(DemoSeed.acmeID) && workbenches.contains(DemoSeed.notesID), "two workbenches")
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }

        // The screen as the app draws it: the switcher in the title, no gear, no Watchman segment.
        let screen = HostedStack(NavigationStack {
            WorkbenchView(replica: root.env.workbenchReplica, writer: root.env.boardWriter, workbenchID: DemoSeed.acmeID)
        }, env: root.env, linking: root.linking)
        var labels: [String] = []
        XCTAssertTrue(screen.pump {
            labels = HostedStack.accessibilityLabels(in: screen.window)
            return labels.contains("Switch workbench")
        })
        XCTAssertFalse(labels.contains(ProjectSetupText.title), "no gear in the bar: \(labels)")
        XCTAssertFalse(labels.contains("Watchman"), "no Watchman segment: \(labels)")
        XCTAssertFalse(labels.contains(WorkbenchSwitcherItems.projectSetupItem), "the item sits in the menu only")
        screen.close()

        // The second workbench selected: Project Setup… opens its setup, not the first one's.
        // Over the tab's path, as the tab draws it: Project setup is pushed there (iPhone Duo spec §4).
        let host = HostedStack(WorkbenchPathStack(navigation: root.env.navigation) {
            WorkbenchView(
                replica: root.env.workbenchReplica, writer: root.env.boardWriter, workbenchID: DemoSeed.notesID,
                inlineSwitcher: true)
        }, env: root.env, linking: root.linking)
        defer { host.close() }
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains(WorkbenchSwitcherItems.projectSetupItem)
        }, "the switcher lists Project Setup…: \(labels)")
        XCTAssertNil(root.env.watchmanSettings.models[DemoSeed.notesID], "no setup open yet")
        XCTAssertNil(root.env.watchmanSettings.models[DemoSeed.acmeID])
        XCTAssertTrue(WorkbenchHostedDemo.activate(WorkbenchSwitcherItems.projectSetupItem))
        // The pushed page by its title: its accessibility labels did not surface within the pump turns.
        XCTAssertTrue(host.pump { host.navigationController?.topViewController?.navigationItem.title == ProjectSetupText.title },
                      "Project setup opened: \(host.navigationState)")
        XCTAssertNotNil(root.env.watchmanSettings.models[DemoSeed.notesID], "the page is the selected workbench's")
        XCTAssertNil(root.env.watchmanSettings.models[DemoSeed.acmeID], "not the first workbench's")
        XCTAssertEqual(host.navigationController?.viewControllers.count, 2)
        XCTAssertEqual(root.env.navigation.workbenchPath, [.setup(workbenchID: DemoSeed.notesID)])
    }
}

/// A stack over the Workbench's path with `root` at its bottom and the tab's destinations.
private struct WorkbenchPathStack<Root: View>: View {
    @Bindable var navigation: AppNavigation
    @ViewBuilder let root: Root

    var body: some View {
        NavigationStack(path: WorkbenchPathSlot.binding($navigation.workbenchPath)) {
            root.workbenchDestinations()
        }
    }
}
