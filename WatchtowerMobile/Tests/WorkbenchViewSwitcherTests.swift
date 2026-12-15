import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// The workbench title switcher (#3058): the workbench list, then Project Setup…, which opens the current
/// workbench's Project setup — the gear went with the Watchman segment. A hosted SwiftUI `Menu` draws its items only
/// on a real touch, so the items are hosted inline here, and the screen is checked for the switcher and no gear.
@MainActor
final class WorkbenchViewSwitcherTests: XCTestCase {
    /// The switcher's items with the open-setup flag behind them, pushing the current workbench's Project setup.
    private struct Harness: View {
        let replica: WorkbenchReplicaModel
        @State var selection: Int64
        @State var openSetup = false

        var body: some View {
            List {
                WorkbenchSwitcherItems(
                    workbenches: replica.snapshot.orderedWorkbenches, selection: $selection, openSetup: $openSetup,
                    hasWorkbench: replica.snapshot.workbench(selection) != nil)
            }
            .navigationDestination(isPresented: $openSetup) {
                ProjectSetupScreen(replica: replica, workbenchID: selection)
            }
        }
    }

    func testProjectSetupItemOpensSetup() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }

        // The screen: the switcher in the bar, no gear, no Watchman segment.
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
        screen.close()

        // The menu's items: the workbench list, then Project Setup…, which opens the page.
        let host = HostedStack(NavigationStack {
            Harness(replica: root.env.workbenchReplica, selection: DemoSeed.acmeID)
        }, env: root.env, linking: root.linking)
        defer { host.close() }
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains(WorkbenchSwitcherItems.projectSetupItem)
        }, "the menu lists Project Setup…: \(labels)")
        XCTAssertTrue(WorkbenchHostedDemo.activate(WorkbenchSwitcherItems.projectSetupItem))
        XCTAssertTrue(host.pump { HostedStack.accessibilityLabels(in: host.window).contains(ProjectSetupText.workflow) },
                      "Project setup opened: \(host.navigationState)")
    }
}
