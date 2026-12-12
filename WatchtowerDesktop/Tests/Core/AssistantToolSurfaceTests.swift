import XCTest
@testable import WatchtowerCore

final class AssistantToolSurfaceTests: XCTestCase {
    func testEveryRegistrySurfaceHasAHumanLabel() {
        XCTAssertEqual(AssistantToolSurface.label(for: "main"), "Chat")
        XCTAssertEqual(AssistantToolSurface.label(for: "target"), "Target chat")
        XCTAssertEqual(AssistantToolSurface.label(for: "reaction"), "Slack reactions")
        XCTAssertEqual(AssistantToolSurface.label(for: "project"), "Workbench")
    }

    /// `tools.AutomationSurface` is a trust place since Automations P2: Settings
    /// shows its switch as "Automations".
    func testAutomationLabel() {
        XCTAssertEqual(AssistantToolSurface.label(for: "automation"), "Automations")
    }

    /// `tools.AutomationEditorSurface` (Automations P3): save_automation's
    /// places on Settings → Assistant tools include the editor chat.
    func testAutomationEditorLabel() {
        XCTAssertEqual(AssistantToolSurface.label(for: "automation_editor"), "Automation editor")
    }

    /// A surface added on the Go side before its label still shows, as its id.
    func testAnUnknownSurfaceShowsItsID() {
        XCTAssertEqual(AssistantToolSurface.label(for: "brand_new"), "brand_new")
    }

    /// The order Go's `TestChatSurfaces_PinnedOrder` pins: the four surfaces
    /// that share the full tool set, then `tools.SurfaceWatchman`, which mounts
    /// three tools only (AGENT-04, ask #2332), then `tools.SurfaceOrchestrator`,
    /// the project console's closed set (#2731); the retired Analytics tuning
    /// chat (#1135) is gone from the list.
    func testChatSurfacesMatchGo() {
        XCTAssertEqual(AssistantToolSurface.chatSurfaces,
                       ["main", "target", "automation_editor", "inbox_tuning", "watchman", "orchestrator"])
        XCTAssertEqual(AssistantToolSurface.label(for: "inbox_tuning"), "Inbox Tune")
        XCTAssertEqual(AssistantToolSurface.label(for: "watchman"), "Watchman")
        XCTAssertEqual(AssistantToolSurface.label(for: "orchestrator"), "Project console")
    }

    /// Dual path: Go's `tools.ChatSurfaces()` is pinned to the same fixture.
    func testChatSurfacesMatchTheGoFixture() throws {
        let path = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()              // …/Tests/Core
            .deletingLastPathComponent()              // …/Tests
            .deletingLastPathComponent()              // …/WatchtowerDesktop
            .deletingLastPathComponent()              // repo root
            .appendingPathComponent("internal/tools/testdata/chat_surfaces.txt")
        let raw = try String(contentsOf: path, encoding: .utf8)
        let lines = raw.split(separator: "\n").map(String.init)
        XCTAssertEqual(lines, AssistantToolSurface.chatSurfaces)
    }
}
