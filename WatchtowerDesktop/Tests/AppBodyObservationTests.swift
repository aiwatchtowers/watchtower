import XCTest

/// What `WatchtowerApp.body` reads: every observable read there (the
/// `MenuBarExtra` label and every scene's content closure run eagerly in the
/// App body) re-runs the whole App body when it changes, which rebuilds every
/// scene and pushes a root update into every open window. A polled value
/// belongs in a leaf view.
final class AppBodyObservationTests: XCTestCase {
    private static let sources = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("Sources")

    private func source(_ path: String) throws -> String {
        try String(contentsOf: Self.sources.appendingPathComponent(path), encoding: .utf8)
    }

    func testPlanUsageIsReadByTheTrayLabelNotTheAppBody() throws {
        let app = try source("App/WatchtowerApp.swift")
        XCTAssertFalse(app.contains("planUsageCenter"), "the 30 s poll must not invalidate the App body")
        XCTAssertFalse(app.contains("PlanUsageCenter.menuBarKey"), "the toggle is read by the label")
        XCTAssertTrue(app.contains("TrayStatusLabel(appState: appState)"))
        let label = try source("App/TrayStatusLabel.swift")
        XCTAssertTrue(label.contains("appState.planUsageCenter?.menuBarLabel(showText: showPlanUsageInMenuBar)"))
    }

    func testLogsWindowContentDoesNoFileIOAtInit() throws {
        // `LogsSettings()` is built on every App body pass, window open or not.
        let logs = try source("Views/Settings/LogsSettings.swift")
        XCTAssertFalse(logs.contains("private let workspaceDir = Self.resolveWorkspaceDir()"))
    }
}
