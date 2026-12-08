import XCTest

/// What `WatchtowerApp.body` reads: every observable read there (the
/// `MenuBarExtra` label, every scene's content closure and every inline
/// `CommandMenu` content run eagerly in the App body) re-runs the whole App
/// body when it changes, which rebuilds every scene and pushes a root update
/// into every open window. A polled or often-changing value belongs in a
/// leaf view or a `Commands` of its own.
final class AppBodyObservationTests: XCTestCase {
    private static let sources = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("Sources")

    private func source(_ path: String) throws -> String {
        try String(contentsOf: Self.sources.appendingPathComponent(path), encoding: .utf8)
    }

    func testPlanUsageIsNotReadByTheAppBody() throws {
        let app = try source("App/WatchtowerApp.swift")
        XCTAssertFalse(app.contains("planUsageCenter"), "the 30 s poll must not invalidate the App body")
        XCTAssertFalse(app.contains("PlanUsageCenter.menuBarKey"), "the toggle is read by the label")
        XCTAssertTrue(app.contains("TrayStatusLabel(appState: appState)"))
    }

    func testNavigateMenuStateIsNotReadByTheAppBody() throws {
        let app = try source("App/WatchtowerApp.swift")
        for read in ["keyWorkbench", "keyRoot", "canGoBack", "canGoForward", "codeNavigationCenter"] {
            XCTAssertFalse(app.contains(read), "\(read): key-window switches and code jumps must not re-run the App body")
        }
        XCTAssertTrue(app.contains("NavigateCommands(appState: appState)"))
    }

    /// `LogsSettings()` is built on every App body pass, window open or not,
    /// and its body runs on every render: the config file is read only by
    /// `loadLog()` and the on-demand actions, through `logPath(for:)`.
    func testLogsSettingsResolvesTheWorkspaceOnlyOnDemand() throws {
        let logs = try source("Views/Settings/LogsSettings.swift")
        let stored = try NSRegularExpression(pattern: #"(let|var)\s+\w+[^{\n]*=\s*Self\.resolveWorkspaceDir"#)
        XCTAssertNil(stored.firstMatch(in: logs, range: NSRange(logs.startIndex..., in: logs)),
                     "no stored property resolves the workspace at init")
        let body = try XCTUnwrap(Self.section(of: logs, from: "var body: some View", to: "private func loadLog()"))
        XCTAssertFalse(body.contains("logPath(for:"), "the body and its subviews read only @State")
        XCTAssertFalse(body.contains("workspaceDir"))
    }

    private static func section(of text: String, from start: String, to end: String) -> Substring? {
        guard let lower = text.range(of: start)?.lowerBound,
              let upper = text.range(of: end, range: lower..<text.endIndex)?.lowerBound else { return nil }
        return text[lower..<upper]
    }
}
