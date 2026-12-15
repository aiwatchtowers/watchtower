import Foundation
import SwiftUI
import UIKit
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Project setup from the workbench switcher: the Watchman settings and the goal edit here, the workflow only reads.
@MainActor
final class ProjectSetupPageTests: XCTestCase {
    func testHoldsWatchmanSettings() throws {
        let model = WatchmanSetupFixture(value: "off", source: "project", goal: "Small PRs").model()
        XCTAssertTrue(model.canEdit, "who merges and the goal are editable here")
        XCTAssertEqual(WatchmanTowerText.readOnly(.mac, policyOff: false), "Change it on the Mac or ask the Watchman in the chat")
        XCTAssertEqual(WatchmanTowerText.readOnly(.mac, policyOff: true), "Change it on the Mac")
        XCTAssertEqual(WatchmanTowerText.readOnly(.server(device: "d1"), policyOff: true), "Change it on your tower")
        XCTAssertFalse(WatchmanTowerText.truncated(.server(device: "d1")).contains("Mac"))
        let long = (1...12).map { "Step \($0): run the checks for part \($0) of the build." }.joined(separator: "\n")

        let setup = try XCTUnwrap(OrchestratorSetup.decode(Data("""
        {"workbench_id":7,"instructions":"Run the tests first.","procedure":"\(long.replacingOccurrences(of: "\n", with: "\\n"))",
        "columns":[{"id":1,"title":"To Do","status":"todo"}],"limits_truncated":true}
        """.utf8)))
        XCTAssertEqual(setup.columns.map(\.title), ["To Do"])
        XCTAssertTrue(setup.limitsTruncated)

        // The page draws them: the read-only parts, the line, the editable section.
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ProjectSetupPage(setup: setup, settings: model, policyOff: false) }
                .environment(AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults())))
        window.makeKeyAndVisible()
        defer { window.isHidden = true }
        var labels: [String] = []
        for _ in 0..<HostedStack.maxTurns where !labels.contains("Run the tests first.") {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
            labels = HostedStack.accessibilityLabels(in: window)
        }
        XCTAssertTrue(labels.contains("Run the tests first."), "the page drew: \(labels)")
        XCTAssertTrue(labels.contains(long), "the whole procedure, no line limit")
        XCTAssertTrue(labels.contains(WatchmanTowerText.readOnly(.mac, policyOff: false)))
        XCTAssertTrue(labels.contains(WatchmanTowerText.truncated(.mac)))
        XCTAssertTrue(labels.contains(ProjectSetupText.footer))
    }

    /// A long procedure is drawn whole: twelve lines stand taller than six (no line limit cuts them).
    func testFieldDrawsTheWholeText() {
        func height(_ lines: Int) -> CGFloat {
            let text = (1...lines).map { "Step \($0)" }.joined(separator: "\n")
            return UIHostingController(rootView: ProjectSetupField(title: ProjectSetupText.procedure, text: text))
                .sizeThatFits(in: CGSize(width: 320, height: 10_000)).height
        }
        XCTAssertGreaterThan(height(12), height(6) + 50)
    }

    /// A setup record that does not decode keeps the page's last one; a deleted one clears it.
    func testGarbledSetupKeepsTheLast() {
        let reading = ScriptedSetupReading()
        let source = ProjectSetupSource(reading: reading, workbenchID: 7)
        reading.send(Data(#"{"workbench_id":7,"instructions":"A"}"#.utf8))
        XCTAssertEqual(source.setup?.instructions, "A")
        reading.send(Data("garbage".utf8))
        XCTAssertEqual(source.setup?.instructions, "A")
        reading.send(nil)
        XCTAssertNil(source.setup)
    }
}

@MainActor
private final class ScriptedSetupReading: WatchmanSetupReading {
    private var onChange: (@MainActor (Data?) -> Void)?

    func observeSetup(workbenchID: Int64, onChange: @escaping @MainActor (Data?) -> Void) -> AnyObject {
        self.onChange = onChange
        return self
    }

    func send(_ payload: Data?) { onChange?(payload) }
}
